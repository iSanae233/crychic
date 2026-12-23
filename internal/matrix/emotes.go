// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"crychic/internal/hicli/jsoncmd"
	"crychic/internal/matrix/mxerr"
	"crychic/internal/msc"
	"crychic/internal/state"
)

var (
	accountDataUserEmotes     = event.Type{Type: msc.UserImagePack.Unstable, Class: event.AccountDataEventType}
	accountDataLegacyPack     = event.Type{Type: msc.LegacyUserImagePack.Unstable, Class: event.AccountDataEventType}
	accountDataImagePackRooms = event.Type{Type: msc.ImagePackRooms.Stable, Class: event.AccountDataEventType}
	accountDataEmoteRooms     = event.Type{Type: msc.ImagePackRooms.Unstable, Class: event.AccountDataEventType}

	stateImagePack  = event.Type{Type: msc.RoomImagePack.Stable, Class: event.StateEventType}
	stateRoomEmotes = event.Type{Type: msc.RoomImagePack.Unstable, Class: event.StateEventType}
)

// findCustomEmojiSourcePack searches locally known room packs for mxc and
// returns an MSC4459 reference if found.
func (s *Service) findCustomEmojiSourcePack(ctx context.Context, roomID id.RoomID, mxc id.ContentURIString) *ImageSourcePackRef {
	if s == nil || !strings.HasPrefix(string(mxc), "mxc://") {
		return nil
	}
	packs := s.GetCustomEmojiPacks(ctx, roomID)
	for _, p := range packs {
		if p.RoomID == "" {
			continue
		}
		for _, em := range p.Emojis {
			if em.URL == mxc {
				return &ImageSourcePackRef{
					RoomID:    p.RoomID,
					StateKey:  p.StateKey,
					Shortcode: em.Shortcode,
				}
			}
		}
	}
	return nil
}

// SubscribeToRoomPack joins ref.RoomID if needed and adds (ref.RoomID, ref.StateKey)
// to the user's globally enabled image pack rooms account data.
func (s *Service) SubscribeToRoomPack(ctx context.Context, ref ImageSourcePackRef) error {
	if s == nil || s.client == nil || s.client.Client == nil || s.client.DB == nil || s.client.Account == nil {
		return mxerr.ErrClientUnavailable
	}
	if ref.RoomID == "" {
		return fmt.Errorf("missing pack room ID")
	}

	// Join the pack room first if not already joined.
	var joined bool
	s.store.WithRLock(func(st *state.Store) {
		_, joined = st.Rooms[ref.RoomID]
	})
	if !joined {
		req := &jsoncmd.JoinRoomParams{RoomIDOrAlias: string(ref.RoomID), Via: ref.Via}
		if _, err := s.client.API.JoinRoom(ctx, req); err != nil {
			return fmt.Errorf("join pack room: %w", err)
		}
	}

	return s.updateWatchedImagePacks(ctx, ref.RoomID, ref.StateKey, true, false)
}

// RoomEmotePackStatus describes an MSC2545 pack published in a room and whether
// it is currently watched globally by the user.
type RoomEmotePackStatus struct {
	StateKey  string
	Name      string
	AvatarMXC id.ContentURIString
	Count     int
	Watched   bool
}

// GetRoomEmotePacks returns the MSC2545 image packs published in roomID along
// with whether each pack is currently watched globally.
func (s *Service) GetRoomEmotePacks(ctx context.Context, roomID id.RoomID) []RoomEmotePackStatus {
	if s == nil || s.client == nil || s.client.DB == nil || roomID == "" || s.client.Account == nil {
		return nil
	}
	watched := ParseImagePackRooms(s.cachedImagePackAccountData(ctx, accountDataImagePackRooms, accountDataEmoteRooms))[roomID]
	evts, err := s.client.DB.CurrentState.GetAllExceptMembers(ctx, roomID)
	if err != nil {
		return nil
	}
	name, avatar := s.imagePackRoomDisplay(roomID)
	byKey := roomImagePackEvents(evts)
	var out []RoomEmotePackStatus
	for _, key := range sortedRoomImagePackKeys(byKey) {
		evt := byKey[key]
		if evt == nil || evt.RedactedBy != "" {
			continue
		}
		var raw rawImagePack
		if json.Unmarshal(evt.Content, &raw) != nil || len(raw.Images) == 0 {
			continue
		}
		displayName := strings.TrimSpace(raw.Pack.DisplayName)
		if displayName == "" {
			displayName = name
		}
		packAvatar := raw.Pack.AvatarURL
		if !validPackMXC(packAvatar) {
			packAvatar = avatar
		}
		out = append(out, RoomEmotePackStatus{StateKey: key.stateKey, Name: displayName, AvatarMXC: packAvatar, Count: len(raw.Images), Watched: slices.Contains(watched, key.stateKey)})
	}

	return out
}

// SetRoomPackWatched changes the user's global reference to a room pack.
func (s *Service) SetRoomPackWatched(ctx context.Context, roomID id.RoomID, stateKey string, watched bool) error {
	if watched {
		return s.SubscribeToRoomPack(ctx, ImageSourcePackRef{RoomID: roomID, StateKey: stateKey})
	}
	return s.updateWatchedImagePacks(ctx, roomID, stateKey, false, false)
}

// SubscribeToDiscoveredPack adds a reference only to a pack in an already joined room.
func (s *Service) SubscribeToDiscoveredPack(ctx context.Context, roomID id.RoomID, stateKey string) error {
	if s == nil || s.client == nil || s.client.Client == nil || s.client.DB == nil || s.client.Account == nil {
		return mxerr.ErrClientUnavailable
	}
	if !s.joinedRoom(roomID) || len(s.GetRoomImagePackItems(ctx, roomID, stateKey)) == 0 {
		return ErrImagePackMissing
	}
	return s.updateWatchedImagePacks(ctx, roomID, stateKey, true, true)
}

func (s *Service) updateWatchedImagePacks(ctx context.Context, roomID id.RoomID, stateKey string, watched, requireJoinedPack bool) error {
	if s == nil || s.client == nil || s.client.Client == nil || s.client.Account == nil {
		return mxerr.ErrClientUnavailable
	}
	s.imagePackWatchMu.Lock()
	defer s.imagePackWatchMu.Unlock()
	generation := s.imagePackWatchConfirmed.Load()
	var confirmed jsontext.Value
	err := s.updateAccountData(ctx, accountDataImagePackRooms.Type, func(raw jsontext.Value) (any, bool, error) {
		if len(raw) == 0 {
			err := s.client.Client.GetAccountData(ctx, accountDataEmoteRooms.Type, &raw)
			if err != nil && !errors.Is(err, mautrix.MNotFound) {
				return nil, false, err
			}
		}
		if requireJoinedPack && (!s.joinedRoom(roomID) || len(s.GetRoomImagePackItems(ctx, roomID, stateKey)) == 0) {
			return nil, false, ErrImagePackMissing
		}
		content, write, err := changeImagePackReference(raw, roomID, stateKey, watched)
		if err == nil {
			confirmed = raw
			if write {
				confirmed, err = json.Marshal(content)
				// A sync during the read predates this write.
				generation = s.imagePackWatchConfirmed.Load()
			}
		}
		return content, write, err
	})
	if err == nil {
		if confirmed == nil {
			confirmed = jsontext.Value("{}")
		}
		// Do not replace account data synchronized while this request was in flight.
		if s.imagePackWatchConfirmed.CompareAndSwap(generation, &confirmed) {
			s.imagePackDiscoveryRevision.Add(1)
			s.notify()
		}
	}
	return err
}

func changeImagePackReference(raw jsontext.Value, roomID id.RoomID, stateKey string, watched bool) (any, bool, error) {
	doc := make(map[string]jsontext.Value)
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, false, err
		}
		if doc == nil {
			return nil, false, errors.New("invalid image pack account data")
		}
	}
	var refs rawImagePackRooms
	if rawRooms := doc["rooms"]; len(rawRooms) != 0 {
		if err := json.Unmarshal(rawRooms, &refs.Rooms); err != nil {
			return nil, false, err
		}
	}
	if refs.Rooms == nil {
		refs.Rooms = make(map[id.RoomID]map[string]jsontext.Value)
	}
	roomRefs := refs.Rooms[roomID]
	_, exists := roomRefs[stateKey]
	if exists == watched {
		return nil, false, nil
	}
	if watched {
		if roomRefs == nil {
			roomRefs = make(map[string]jsontext.Value)
			refs.Rooms[roomID] = roomRefs
		}
		roomRefs[stateKey] = jsontext.Value("{}")
	} else {
		delete(roomRefs, stateKey)
		if len(roomRefs) == 0 {
			delete(refs.Rooms, roomID)
		}
	}
	rooms, err := json.Marshal(refs.Rooms)
	if err != nil {
		return nil, false, err
	}
	doc["rooms"] = rooms
	return doc, true, nil
}
