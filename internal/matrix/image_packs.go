// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package matrix

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"hash/maphash"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/tidwall/gjson"

	"crychic/internal/hicli/database"
	"crychic/internal/matrix/lru"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"crychic/internal/state"
)

const watchedImagePackBatchSize = 100

// imagePackCacheSize bounds the parsed packs kept: one per pack content and
// usage, a few dozen for an account with many subscriptions.
const imagePackCacheSize = 256

type imagePackCacheKey struct {
	usage string
	sum   uint64
}

type imagePackCacheEntry struct {
	raw     jsontext.Value
	content *imagePackContent
}

// imagePackCache keeps parsed packs by their content. Every state change
// makes the emoji picker ask for all packs again, and parsing each pack's
// JSON every time made it the largest allocator while open. A key of the
// content itself needs no invalidation.
type imagePackCache struct {
	mu    sync.Mutex
	seed  maphash.Seed
	cache *lru.Cache[imagePackCacheKey, imagePackCacheEntry]
}

func (c *imagePackCache) parse(raw jsontext.Value, usage string) *imagePackContent {
	if len(raw) == 0 {
		return nil
	}
	c.mu.Lock()
	if c.cache == nil {
		c.seed = maphash.MakeSeed()
		c.cache = lru.New[imagePackCacheKey, imagePackCacheEntry](imagePackCacheSize)
	}
	key := imagePackCacheKey{usage, maphash.Bytes(c.seed, raw)}
	entry, ok := c.cache.Get(key)
	c.mu.Unlock()
	if ok && bytes.Equal(entry.raw, raw) {
		return entry.content
	}
	content := parseImagePackContent(raw, usage)
	c.mu.Lock()
	c.cache.Put(key, imagePackCacheEntry{raw: raw, content: content}, 0)
	c.mu.Unlock()
	return content
}

func (c *imagePackCache) clear() {
	c.mu.Lock()
	if c.cache != nil {
		c.cache.Clear()
	}
	c.mu.Unlock()
}

type roomImagePackKey struct {
	roomID   id.RoomID
	stateKey string
}

// roomImagePackEvents picks the current event before any filtering by usage.
// A stable empty or redacted event still supersedes its legacy counterpart.
func roomImagePackEvents(events []*database.Event) map[roomImagePackKey]*database.Event {
	packs := make(map[roomImagePackKey]*database.Event)
	for _, evt := range events {
		if evt == nil || evt.StateKey == nil || (evt.Type != stateImagePack.Type && evt.Type != stateRoomEmotes.Type) {
			continue
		}
		key := roomImagePackKey{evt.RoomID, *evt.StateKey}
		if packs[key] == nil || evt.Type == stateImagePack.Type {
			packs[key] = evt
		}
	}
	return packs
}

func (s *Service) cachedImagePackAccountData(ctx context.Context, current, legacy event.Type) jsontext.Value {
	if s.client.Account == nil {
		return nil
	}
	if current == accountDataImagePackRooms {
		if confirmed := s.imagePackWatchConfirmed.Load(); confirmed != nil && *confirmed != nil {
			return *confirmed
		}
	}
	for _, typ := range []event.Type{current, legacy} {
		if data, err := s.client.DB.AccountData.GetGlobal(ctx, s.client.Account.UserID, typ); err == nil && data != nil && len(data.Content) > 0 {
			return data.Content
		}
	}
	return nil
}

// GetCustomEmojiPacks returns the image packs available for inline emoticons.
func (s *Service) GetCustomEmojiPacks(ctx context.Context, roomID id.RoomID) []state.CustomEmojiPack {
	return s.getImagePacksForUsage(ctx, roomID, "emoticon")
}

// GetStickerPacks returns the image packs available for standalone stickers.
func (s *Service) GetStickerPacks(ctx context.Context, roomID id.RoomID) []state.CustomEmojiPack {
	return s.getImagePacksForUsage(ctx, roomID, "sticker")
}

func (s *Service) getImagePacksForUsage(ctx context.Context, roomID id.RoomID, usage string) []state.CustomEmojiPack {
	if s == nil || s.client == nil || s.client.DB == nil || s.client.Account == nil {
		return nil
	}
	var packs []state.CustomEmojiPack
	seen := make(map[roomImagePackKey]struct{})
	appendPack := func(key roomImagePackKey, evt *database.Event) {
		if evt == nil || evt.RedactedBy != "" {
			return
		}
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		name, avatar := s.imagePackRoomDisplay(key.roomID)
		pack := s.imagePacks.parse(evt.Content, usage).pack("room:"+string(key.roomID)+"\x00"+key.stateKey, name, avatar, usage)
		if pack != nil {
			pack.RoomID, pack.StateKey, pack.RoomName = key.roomID, key.stateKey, name
			packs = append(packs, *pack)
		}
	}

	// Globally enabled packs are first, independent of the room in which they are used.
	for _, item := range s.subscribedImagePackEvents(ctx) {
		appendPack(item.key, item.event)
	}
	if raw := s.cachedImagePackAccountData(ctx, accountDataUserEmotes, accountDataLegacyPack); len(raw) != 0 {
		if personal := s.imagePacks.parse(raw, usage).pack("user", "Personal", "", usage); personal != nil {
			packs = append(packs, *personal)
		}
	}
	if roomID != "" {
		// The room's own packs come before those of its canonical spaces.
		for _, rid := range append([]id.RoomID{roomID}, s.canonicalSpaces(ctx, roomID)...) {
			byKey := s.roomStateImagePacks(ctx, rid)
			for _, key := range sortedRoomImagePackKeys(byKey) {
				appendPack(key, byKey[key])
			}
		}
	}

	return packs
}

// roomStateImagePacks returns the packs in roomID's state, by state key.
func (s *Service) roomStateImagePacks(ctx context.Context, roomID id.RoomID) map[roomImagePackKey]*database.Event {
	stable, err := s.client.DB.CurrentState.GetByType(ctx, roomID, stateImagePack)
	if err != nil {
		return nil
	}
	legacy, err := s.client.DB.CurrentState.GetByType(ctx, roomID, stateRoomEmotes)
	if err != nil {
		return nil
	}
	return roomImagePackEvents(append(stable, legacy...))
}

// spaceImagePackDepth bounds how far up the canonical space chain image
// packs are looked for.
const spaceImagePackDepth = 8

// canonicalSpaces lists roomID's canonical space, then that space's own, and
// so on, while the user is joined to each, stopping at a cycle or after
// spaceImagePackDepth spaces.
func (s *Service) canonicalSpaces(ctx context.Context, roomID id.RoomID) []id.RoomID {
	seen := map[id.RoomID]bool{roomID: true}
	var out []id.RoomID
	for len(out) < spaceImagePackDepth {
		parent := s.canonicalSpace(ctx, roomID)
		if parent == "" || seen[parent] || !s.joinedRoom(parent) {
			break
		}
		seen[parent] = true
		out = append(out, parent)
		roomID = parent
	}
	return out
}

// canonicalSpace is the parent space roomID marks canonical, the lowest room
// ID when it marks several, or "" for none.
func (s *Service) canonicalSpace(ctx context.Context, roomID id.RoomID) id.RoomID {
	evts, err := s.client.DB.CurrentState.GetByType(ctx, roomID, event.StateSpaceParent)
	if err != nil {
		return ""
	}
	var best id.RoomID
	for _, evt := range evts {
		if evt == nil || evt.StateKey == nil || !gjson.GetBytes(evt.Content, "canonical").Bool() || len(gjson.GetBytes(evt.Content, "via").Array()) == 0 {
			continue
		}
		if parent := id.RoomID(*evt.StateKey); best == "" || parent < best {
			best = parent
		}
	}
	return best
}

func (s *Service) joinedRoom(roomID id.RoomID) bool {
	var joined bool
	s.store.WithRLock(func(st *state.Store) { _, joined = st.Rooms[roomID] })
	return joined
}

func sortedRoomImagePackKeys(packs map[roomImagePackKey]*database.Event) []roomImagePackKey {
	keys := slices.Collect(maps.Keys(packs))
	slices.SortFunc(keys, func(left, right roomImagePackKey) int {
		if order := cmp.Compare(left.roomID, right.roomID); order != 0 {
			return order
		}
		return cmp.Compare(left.stateKey, right.stateKey)
	})
	return keys
}

func (s *Service) imagePackRoomDisplay(roomID id.RoomID) (string, id.ContentURIString) {
	var name string
	var avatar id.ContentURIString
	s.store.WithRLock(func(store *state.Store) {
		if room := store.Rooms[roomID]; room != nil {
			name, avatar = room.Name, room.AvatarMXC
		}
	})
	if name == "" {
		name = string(roomID)
	}
	return name, avatar
}

type subscribedImagePackEvent struct {
	key   roomImagePackKey
	event *database.Event
}

func (s *Service) subscribedImagePackEvents(ctx context.Context) []subscribedImagePackEvent {
	watched := ParseImagePackRooms(s.cachedImagePackAccountData(ctx, accountDataImagePackRooms, accountDataEmoteRooms))
	var result []subscribedImagePackEvent
	var ordered []roomImagePackKey
	for _, rid := range slices.Sorted(maps.Keys(watched)) {
		for _, key := range watched[rid] {
			ordered = append(ordered, roomImagePackKey{rid, key})
		}
	}
	for keys := range slices.Chunk(ordered, watchedImagePackBatchSize) {
		queries := make([]database.RoomStateGUID, 0, len(keys)*2)
		for _, key := range keys {
			queries = append(queries, database.RoomStateGUID{RoomID: key.roomID, Type: stateImagePack, StateKey: key.stateKey}, database.RoomStateGUID{RoomID: key.roomID, Type: stateRoomEmotes, StateKey: key.stateKey})
		}
		events, err := s.client.DB.CurrentState.GetMany(ctx, queries)
		var byKey map[roomImagePackKey]*database.Event
		if err == nil {
			byKey = roomImagePackEvents(events)
		}
		for _, key := range keys {
			result = append(result, subscribedImagePackEvent{key, byKey[key]})
		}
	}
	return result
}

type ImagePackSubscription struct {
	RoomID                   id.RoomID
	StateKey, Name, RoomName string
	AvatarMXC                id.ContentURIString
	Count                    int
	Available                bool
}

// ImagePackSubscriptions retains references even when their room state is unavailable.
func (s *Service) ImagePackSubscriptions(ctx context.Context) []ImagePackSubscription {
	if s == nil || s.client == nil || s.client.DB == nil || s.client.Account == nil {
		return nil
	}
	var list []ImagePackSubscription
	for _, item := range s.subscribedImagePackEvents(ctx) {
		key := item.key
		name, avatar := s.imagePackRoomDisplay(key.roomID)
		sub := ImagePackSubscription{RoomID: key.roomID, StateKey: key.stateKey, RoomName: name, AvatarMXC: avatar}
		if evt := item.event; evt != nil && evt.RedactedBy == "" {
			if parsed := s.imagePacks.parse(evt.Content, "").pack("", name, avatar, ""); parsed != nil {
				sub.Available = true
				sub.Name = parsed.Name
				sub.AvatarMXC = parsed.AvatarMXC
				sub.Count = len(parsed.Emojis)
			}
		}
		if sub.Name == "" {
			sub.Name = name
		}
		list = append(list, sub)
	}
	return list
}

// DiscoverableImagePack is a valid image pack in a joined room or space.
type DiscoverableImagePack struct {
	ImagePackSubscription
	Watched bool
}

// ImagePackDiscoveryRevision changes when cached pack sources or subscriptions change.
func (s *Service) ImagePackDiscoveryRevision() uint64 {
	if s == nil {
		return 0
	}
	return s.imagePackDiscoveryRevision.Load()
}

// IsImagePackWatched checks a single account-data reference without loading room packs.
func (s *Service) IsImagePackWatched(ctx context.Context, roomID id.RoomID, stateKey string) bool {
	if s == nil || s.client == nil || s.client.DB == nil || s.client.Account == nil {
		return false
	}
	return slices.Contains(ParseImagePackRooms(s.cachedImagePackAccountData(ctx, accountDataImagePackRooms, accountDataEmoteRooms))[roomID], stateKey)
}

// DiscoverImagePacks discovers cached room packs without joining rooms or making network requests.
func (s *Service) DiscoverImagePacks(ctx context.Context) []DiscoverableImagePack {
	if s == nil || s.client == nil || s.client.DB == nil || s.client.Account == nil {
		return nil
	}
	var rooms []id.RoomID
	s.store.WithRLock(func(st *state.Store) { rooms = slices.Collect(maps.Keys(st.Rooms)) })
	if len(rooms) == 0 {
		return nil
	}
	events, err := s.client.DB.CurrentState.GetByTypes(ctx, rooms, stateImagePack, stateRoomEmotes)
	if err != nil {
		return nil
	}
	watched := ParseImagePackRooms(s.cachedImagePackAccountData(ctx, accountDataImagePackRooms, accountDataEmoteRooms))
	var packs []DiscoverableImagePack
	for key, evt := range roomImagePackEvents(events) {
		if evt.RedactedBy != "" || !s.joinedRoom(key.roomID) {
			continue
		}
		name, avatar := s.imagePackRoomDisplay(key.roomID)
		parsed := s.imagePacks.parse(evt.Content, "").pack("", name, avatar, "")
		if parsed == nil {
			continue
		}
		packs = append(packs, DiscoverableImagePack{
			ImagePackSubscription: ImagePackSubscription{
				RoomID: key.roomID, StateKey: key.stateKey, Name: parsed.Name,
				RoomName: name, AvatarMXC: parsed.AvatarMXC, Count: len(parsed.Emojis), Available: true,
			},
			Watched: slices.Contains(watched[key.roomID], key.stateKey),
		})
	}
	slices.SortFunc(packs, func(a, b DiscoverableImagePack) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			cmp.Compare(strings.ToLower(a.RoomName), strings.ToLower(b.RoomName)),
			cmp.Compare(a.RoomID, b.RoomID), cmp.Compare(a.StateKey, b.StateKey))
	})
	return packs
}

// GetRoomImagePackItems returns all images (stickers and emoticons) in a cached room pack.
func (s *Service) GetRoomImagePackItems(ctx context.Context, roomID id.RoomID, stateKey string) []state.CustomEmoji {
	if s == nil || s.client == nil || s.client.DB == nil || roomID == "" {
		return nil
	}
	events, err := s.client.DB.CurrentState.GetMany(ctx, []database.RoomStateGUID{
		{RoomID: roomID, Type: stateImagePack, StateKey: stateKey},
		{RoomID: roomID, Type: stateRoomEmotes, StateKey: stateKey},
	})
	if err != nil {
		return nil
	}
	evt := roomImagePackEvents(events)[roomImagePackKey{roomID, stateKey}]
	if evt == nil || evt.RedactedBy != "" {
		return nil
	}
	name, avatar := s.imagePackRoomDisplay(roomID)
	parsed := s.imagePacks.parse(evt.Content, "").pack("", name, avatar, "")
	if parsed == nil {
		return nil
	}
	return parsed.Emojis
}
