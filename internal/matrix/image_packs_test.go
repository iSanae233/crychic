// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package matrix

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"crychic/internal/hicli/database"
	"crychic/internal/hicli/jsoncmd"
	"go.mau.fi/util/jsontime"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"crychic/internal/state"
)

func TestImagePackSources(t *testing.T) {
	t.Parallel()
	svc := newHicliTestService(t, http.NotFoundHandler())
	ctx := t.Context()
	current, parent, root, unseen, enabled := id.RoomID("!chat:example.org"), id.RoomID("!parent:example.org"), id.RoomID("!root:example.org"), id.RoomID("!notjoined:example.org"), id.RoomID("!enabled:example.org")
	for _, rid := range []id.RoomID{current, parent, root, unseen, enabled} {
		if err := svc.client.DB.Room.Exec(ctx, "INSERT INTO room (room_id) VALUES ($1)", rid); err != nil {
			t.Fatal(err)
		}
		if rid != unseen {
			svc.store.WithLock(func(st *state.Store) {
				st.Rooms[rid] = &state.Room{ID: rid, IsSpace: rid == parent || rid == root, AvatarMXC: "mxc://example.org/avatar"}
			})
		}
	}
	var next int
	setState := func(rid id.RoomID, typ event.Type, key, content string) database.EventRowID {
		t.Helper()
		next++
		row, err := svc.client.DB.Event.Upsert(ctx, &database.Event{RoomID: rid, ID: id.EventID(fmt.Sprintf("$event%d", next)), Sender: inviteSelf, Type: typ.Type, StateKey: &key, Timestamp: jsontime.UnixMilliNow(), Content: jsontext.Value(content), Unsigned: jsontext.Value("{}")})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.client.DB.CurrentState.Set(ctx, rid, typ, key, row, ""); err != nil {
			t.Fatal(err)
		}
		return row
	}
	parentLink := func(child, space id.RoomID) {
		t.Helper()
		setState(child, event.StateSpaceParent, string(space), `{"canonical":true,"via":["example.org"]}`)
		row := setState(space, event.StateSpaceChild, string(child), `{"via":["example.org"]}`)
		if err := svc.client.DB.SpaceEdge.SetChildren(ctx, space, []database.SpaceChildEntry{{ChildID: child, EventRowID: row}}, nil, false); err != nil {
			t.Fatal(err)
		}
	}
	parentLink(current, unseen)
	parentLink(current, parent)
	parentLink(parent, root)
	parentLink(root, parent)
	pack := func(media string) string {
		return fmt.Sprintf(`{"images":{"wave":{"url":"mxc://example.org/%s"}}}`, media)
	}
	setState(current, stateRoomEmotes, "both", pack("shadowed"))
	setState(current, stateImagePack, "both", `{"images":{},"pack":{"display_name":"Empty stable pack"}}`)
	setState(current, stateRoomEmotes, "local", pack("local"))
	setState(parent, stateImagePack, "parent", pack("parent"))
	setState(root, stateImagePack, "root", pack("root"))
	setState(unseen, stateImagePack, "unseen", pack("unseen"))
	setState(enabled, stateImagePack, "watched", pack("watched"))
	if _, err := svc.client.DB.AccountData.Put(ctx, inviteSelf, accountDataImagePackRooms, jsontext.Value(`{"rooms":{"!enabled:example.org":{"watched":{}},"!parent:example.org":{"parent":{}},"!missing:example.org":{"gone":{}}}}`)); err != nil {
		t.Fatal(err)
	}
	packs := svc.GetStickerPacks(ctx, current)
	var urls []id.ContentURIString
	for _, p := range packs {
		urls = append(urls, p.Emojis[0].URL)
	}
	// The lowest canonical parent of current is a space the user is not in,
	// so no space packs follow its own.
	if want := []id.ContentURIString{"mxc://example.org/watched", "mxc://example.org/parent", "mxc://example.org/local"}; !slices.Equal(urls, want) {
		t.Fatalf("URLs: %v, want %v", urls, want)
	}
	// parent's canonical space is root, whose own canonical space is parent again.
	urls = nil
	for _, p := range svc.GetStickerPacks(ctx, parent) {
		urls = append(urls, p.Emojis[0].URL)
	}
	if want := []id.ContentURIString{"mxc://example.org/watched", "mxc://example.org/parent", "mxc://example.org/root"}; !slices.Equal(urls, want) {
		t.Fatalf("space URLs: %v, want %v", urls, want)
	}
	if packs[0].AvatarMXC != "mxc://example.org/avatar" {
		t.Fatalf("room avatar fallback: %q", packs[0].AvatarMXC)
	}
	subscriptions := svc.ImagePackSubscriptions(ctx)
	if len(subscriptions) != 3 || subscriptions[1].Available || subscriptions[1].StateKey != "gone" || subscriptions[0].Count != 1 {
		t.Fatalf("subscriptions: %+v", subscriptions)
	}
	discovered := svc.DiscoverImagePacks(ctx)
	if len(discovered) != 4 {
		t.Fatalf("discovered packs: %+v", discovered)
	}
	for _, pack := range discovered {
		switch pack.StateKey {
		case "local", "root":
			if pack.Watched {
				t.Fatalf("unexpected subscription: %+v", pack)
			}
		case "parent", "watched":
			if !pack.Watched {
				t.Fatalf("missing subscription: %+v", pack)
			}
		default:
			t.Fatalf("unexpected discovered pack: %+v", pack)
		}
		if !pack.Available || pack.Count != 1 {
			t.Fatalf("invalid discovered pack: %+v", pack)
		}
	}
	if err := svc.SubscribeToDiscoveredPack(ctx, unseen, "unseen"); !errors.Is(err, ErrImagePackMissing) {
		t.Fatal("discovery must not subscribe to an unjoined room")
	}

	if items := svc.GetRoomImagePackItems(ctx, enabled, "watched"); len(items) != 1 || items[0].URL != "mxc://example.org/watched" {
		t.Fatalf("room pack items: %+v", items)
	}
	status := svc.GetRoomEmotePacks(ctx, current)
	if len(status) != 1 || status[0].StateKey != "local" || status[0].Count != 1 {
		t.Fatalf("manager pack list: %+v", status)
	}
}

func TestImagePackParsesFollowSourceChanges(t *testing.T) {
	t.Parallel()
	svc := newHicliTestService(t, http.NotFoundHandler())
	ctx := t.Context()
	room := id.RoomID("!chat:example.org")
	if err := svc.client.DB.Room.Exec(ctx, "INSERT INTO room (room_id) VALUES ($1)", room); err != nil {
		t.Fatal(err)
	}
	rename := func(name string) {
		svc.store.WithLock(func(st *state.Store) { st.Rooms[room] = &state.Room{ID: room, Name: name} })
	}
	var next int
	setPack := func(media string) {
		t.Helper()
		next++
		key := "pack"
		row, err := svc.client.DB.Event.Upsert(ctx, &database.Event{RoomID: room, ID: id.EventID(fmt.Sprintf("$pack%d", next)), Sender: inviteSelf, Type: stateImagePack.Type, StateKey: &key, Timestamp: jsontime.UnixMilliNow(), Content: jsontext.Value(fmt.Sprintf(`{"images":{"wave":{"url":"mxc://example.org/%s"}}}`, media)), Unsigned: jsontext.Value("{}")})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.client.DB.CurrentState.Set(ctx, room, stateImagePack, key, row, ""); err != nil {
			t.Fatal(err)
		}
	}
	only := func() state.CustomEmojiPack {
		t.Helper()
		packs := svc.GetStickerPacks(ctx, room)
		if len(packs) != 1 {
			t.Fatalf("packs: %+v", packs)
		}
		return packs[0]
	}

	rename("Before")
	setPack("first")
	if p := only(); p.Name != "Before" || p.Emojis[0].URL != "mxc://example.org/first" {
		t.Fatalf("initial pack: %+v", p)
	}
	rename("After")
	if p := only(); p.Name != "After" {
		t.Fatalf("a parsed pack kept the old room name: %q", p.Name)
	}
	setPack("second")
	if p := only(); p.Emojis[0].URL != "mxc://example.org/second" {
		t.Fatalf("a replaced pack kept its old images: %+v", p.Emojis)
	}
}

func TestImagePackWatchMigratesServerReferences(t *testing.T) {
	t.Parallel()
	var written []byte
	var onRead, onWrite func()
	svc := newHicliTestService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/"+accountDataImagePackRooms.Type):
			if onRead != nil {
				onRead()
			}
			if written != nil {
				w.Write(written)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"errcode":"M_NOT_FOUND"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/"+accountDataEmoteRooms.Type):
			io.WriteString(w, `{"rooms":{"!existing:example.org":{"old":{"keep":1}},"!room:example.org":{"gone":{}}},"extension":42}`)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/"+accountDataImagePackRooms.Type):
			var err error
			written, err = io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			if onWrite != nil {
				onWrite()
			}
			io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	if err := svc.SetRoomPackWatched(t.Context(), "!room:example.org", "gone", false); err != nil {
		t.Fatal(err)
	}
	svc.store.WithLock(func(st *state.Store) { st.Rooms["!room:example.org"] = &state.Room{ID: "!room:example.org"} })
	roomID := id.RoomID("!room:example.org")
	if err := svc.client.DB.Room.Exec(t.Context(), "INSERT INTO room (room_id) VALUES ($1)", roomID); err != nil {
		t.Fatal(err)
	}
	if err := svc.SubscribeToDiscoveredPack(t.Context(), roomID, "new"); !errors.Is(err, ErrImagePackMissing) {
		t.Fatal("missing pack must not be subscribed")
	}
	key := "new"
	row, err := svc.client.DB.Event.Upsert(t.Context(), &database.Event{
		RoomID: roomID, ID: "$new-pack", Sender: inviteSelf, Type: stateImagePack.Type,
		StateKey: &key, Timestamp: jsontime.UnixMilliNow(),
		Content: jsontext.Value(`{"images":{"wave":{"url":"mxc://example.org/wave"}}}`), Unsigned: jsontext.Value("{}"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.client.DB.CurrentState.Set(t.Context(), roomID, stateImagePack, key, row, ""); err != nil {
		t.Fatal(err)
	}
	onRead = func() {
		svc.store.WithLock(func(st *state.Store) { delete(st.Rooms, roomID) })
	}
	if err := svc.SubscribeToDiscoveredPack(t.Context(), roomID, key); !errors.Is(err, ErrImagePackMissing) {
		t.Fatalf("pack must remain joined when writing account data: %v", err)
	}
	onRead = nil
	svc.store.WithLock(func(st *state.Store) { st.Rooms[roomID] = &state.Room{ID: roomID} })
	if err := svc.SubscribeToDiscoveredPack(t.Context(), roomID, key); err != nil {
		t.Fatal(err)
	}
	if !svc.IsImagePackWatched(t.Context(), roomID, key) {
		t.Fatal("confirmed pack must be watched before sync")
	}
	svc.applySyncComplete(&jsoncmd.SyncComplete{AccountData: map[event.Type]*database.AccountData{accountDataImagePackRooms: {Content: jsontext.Value(`{"rooms":{}}`)}}})
	if svc.IsImagePackWatched(t.Context(), roomID, key) {
		t.Fatal("subsequent account-data sync must replace confirmed state")
	}
	var result struct {
		Rooms     map[id.RoomID]map[string]jsontext.Value `json:"rooms"`
		Extension int                                     `json:"extension"`
	}
	if err := json.Unmarshal(written, &result); err != nil {
		t.Fatal(err)
	}
	if result.Extension != 42 || string(result.Rooms["!existing:example.org"]["old"]) != `{"keep":1}` || string(result.Rooms["!room:example.org"]["new"]) != "{}" || result.Rooms["!room:example.org"]["gone"] != nil {
		t.Fatalf("account data: %s", written)
	}
	if err := svc.SetRoomPackWatched(t.Context(), roomID, key, false); err != nil {
		t.Fatal(err)
	}
	syncEmpty := func() {
		svc.applySyncComplete(&jsoncmd.SyncComplete{AccountData: map[event.Type]*database.AccountData{accountDataImagePackRooms: {Content: jsontext.Value(`{"rooms":{}}`)}}})
	}
	onRead = syncEmpty
	if err := svc.SubscribeToDiscoveredPack(t.Context(), roomID, key); err != nil {
		t.Fatal(err)
	}
	if !svc.IsImagePackWatched(t.Context(), roomID, key) {
		t.Fatal("sync during GET must not discard the confirmation of a subsequent write")
	}
	onRead = nil
	if err := svc.SetRoomPackWatched(t.Context(), roomID, key, false); err != nil {
		t.Fatal(err)
	}
	onWrite = syncEmpty
	if err := svc.SubscribeToDiscoveredPack(t.Context(), roomID, key); err != nil {
		t.Fatal(err)
	}
	if svc.IsImagePackWatched(t.Context(), roomID, key) {
		t.Fatal("late confirmation must not replace newer sync state")
	}
}

func TestImagePackSendMetadataAndShortcodeDisambiguation(t *testing.T) {
	t.Parallel()
	pack := ParseImagePackForUsage(jsontext.Value(`{"images":{"wave":{"url":"mxc://example.org/cat","body":"Waving cat","info":{"w":24,"mimetype":"image/gif","is_animated":true,"nested":{"value":1}}},"alias":{"url":"mxc://example.org/cat"}}}`), "cats", "Cats", "sticker")
	if pack == nil || len(pack.Emojis) != 2 {
		t.Fatalf("aliases lost: %+v", pack)
	}
	check := func(em state.CustomEmoji, want string) {
		t.Helper()
		got, err := json.Marshal(imagePackStickerContent(em), json.Deterministic(true))
		if err != nil || string(got) != want {
			t.Fatalf("payload=%s (%v), want %s", got, err, want)
		}
	}
	check(pack.Emojis[1], `{"body":"Waving cat","info":{"is_animated":true,"mimetype":"image/gif","nested":{"value":1},"w":24},"url":"mxc://example.org/cat"}`)
	check(pack.Emojis[0], `{"body":"alias","info":{},"url":"mxc://example.org/cat"}`)
	pack.RoomID = "!first:example.org"
	other := state.CustomEmojiPack{RoomID: "!second:example.org", Name: "Dogs", Emojis: []state.CustomEmoji{{Shortcode: "wave", URL: "mxc://example.org/dog"}}}
	packs := []state.CustomEmojiPack{*pack, other}
	body := BuildTextContentFull(":wave: :wave/cats: :Dogs_wave:", true, packs, nil)
	if !strings.Contains(body.FormattedBody, `src="mxc://example.org/cat"`) || !strings.Contains(body.FormattedBody, `src="mxc://example.org/dog"`) {
		t.Fatalf("shortcode resolution failed: %s", body.FormattedBody)
	}
	// Both packs have :wave:, so it names no image on its own.
	if strings.Count(body.FormattedBody, "data-mx-emoticon") != 2 || !strings.HasPrefix(body.FormattedBody, ":wave: <img") {
		t.Fatalf("ambiguous :wave: was resolved: %s", body.FormattedBody)
	}
	if body.Body != ":wave: :wave: :wave:" {
		t.Fatalf("body = %q, want each image's own shortcode", body.Body)
	}
}
