// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package matrix

import (
	"encoding/json/jsontext"
	"net/http"
	"testing"
	"time"

	"go.mau.fi/util/jsontime"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"crychic/internal/hicli/database"
	"crychic/internal/hicli/jsoncmd"
	"crychic/internal/state"
)

// One sync that clears the state and brings everything its messages depend on:
// what is saved locally survives the clearing, and the ignored users, the
// members and the edits apply to messages of the same sync.
func TestSyncAppliesInDependencyOrder(t *testing.T) {
	t.Parallel()
	svc := newHicliTestService(t, http.NotFoundHandler())
	const (
		alice = id.UserID("@alice:example.org")
		bob   = id.UserID("@bob:example.org")
		space = id.RoomID("!space:example.org")
	)
	now := time.UnixMilli(1700000000000)
	saved := state.ReadPosition{EventID: "$saved", Timestamp: now.Add(-time.Hour)}
	if err := svc.SaveReadPosition(t.Context(), paginateRoom, saved); err != nil {
		t.Fatal(err)
	}
	svc.store.WithLock(func(st *state.Store) {
		st.Account.UserID = inviteSelf
		st.Rooms["!stale:example.org"] = &state.Room{ID: "!stale:example.org"}
		st.Presence[alice] = state.PresenceOnline
	})
	cacheTestEvent(svc, 99, &database.Event{RowID: 99, ID: "$stale", RoomID: paginateRoom})

	key := string(alice)
	evt := func(row database.EventRowID, evtID id.EventID, sender id.UserID, content string) *database.Event {
		return &database.Event{
			RowID: row, ID: evtID, RoomID: paginateRoom, Sender: sender, Type: event.EventMessage.Type,
			Timestamp: jsontime.UM(now.Add(time.Duration(row) * time.Second)), Content: jsontext.Value(content), Unsigned: jsontext.Value("{}"),
		}
	}
	member := evt(1, "$member", alice, `{"membership":"join","displayname":"Alice"}`)
	member.Type, member.StateKey = event.StateMember.Type, &key
	edit := evt(4, "$edit", alice, `{"msgtype":"m.text","body":"* new","m.new_content":{"msgtype":"m.text","body":"new"},"m.relates_to":{"rel_type":"m.replace","event_id":"$msg"}}`)
	edit.RelationType, edit.RelatesTo = event.RelReplace, "$msg"
	spaceType := event.RoomTypeSpace
	svc.handleEvent(&jsoncmd.SyncComplete{
		ClearState: true,
		AccountData: map[event.Type]*database.AccountData{
			event.AccountDataIgnoredUserList: {Content: jsontext.Value(`{"ignored_users":{"@bob:example.org":{}}}`)},
		},
		SpaceEdges: map[id.RoomID][]*database.SpaceEdge{space: {{SpaceID: space, ChildID: paginateRoom}}},
		Rooms: map[id.RoomID]*jsoncmd.SyncRoom{
			space: {Meta: &database.Room{ID: space, CreationContent: &event.CreateEventContent{Type: spaceType}}},
			paginateRoom: {
				Meta:   &database.Room{ID: paginateRoom},
				State:  map[event.Type]map[string]database.EventRowID{event.StateMember: {key: 1}},
				Events: []*database.Event{member, evt(2, "$ignored", bob, `{"msgtype":"m.text","body":"spam"}`), evt(3, "$msg", alice, `{"msgtype":"m.text","body":"old"}`), edit},
				Timeline: []database.TimelineRowTuple{
					{Timeline: 1, Event: 2}, {Timeline: 2, Event: 3}, {Timeline: 3, Event: 4},
				},
			},
		},
	})

	if svc.timeline.eventByID("$stale") != nil || svc.timeline.eventByID("$msg") == nil {
		t.Error("the caches were not cleared before the sync's events came in")
	}
	svc.store.WithRLock(func(st *state.Store) {
		if _, stale := st.Rooms["!stale:example.org"]; stale || st.Presence[alice] != state.PresenceOnline {
			t.Errorf("after clearing: stale room %v, presence %v", stale, st.Presence[alice])
		}
		if got := st.ReadPositions[paginateRoom].EventID; got != saved.EventID {
			t.Errorf("read position = %q, want the saved one", got)
		}
		for _, m := range st.Timelines[paginateRoom] {
			switch m.EventID {
			case "$ignored":
				if !m.IsIgnored {
					t.Errorf("message of a user ignored in the same sync shown: %+v", m)
				}
			case "$msg":
				if m.SenderName != "Alice" || m.Body != "new" || !m.IsEdited {
					t.Errorf("message = %q by %q, edited %v; want the edited text by Alice", m.Body, m.SenderName, m.IsEdited)
				}
			}
		}
		if i := st.MessageIndexLocked(paginateRoom, "$msg"); i < 0 {
			t.Error("message missing")
		}
		if r := st.Rooms[paginateRoom]; r == nil || r.Preview.Text != "new" {
			t.Errorf("room preview = %+v, want the edited text", r)
		}
		found := false
		for _, sp := range st.Spaces {
			found = found || sp.ID == space
		}
		if !found {
			t.Errorf("spaces = %+v, want the new space listed", st.Spaces)
		}
	})
}

func TestImagePackDiscoveryRevision(t *testing.T) {
	t.Parallel()
	svc := newHicliTestService(t, http.NotFoundHandler())
	roomID := id.RoomID("!discovery:example.org")
	name := "Stickers"
	apply := func(batch *jsoncmd.SyncComplete, changed bool) {
		t.Helper()
		before := svc.ImagePackDiscoveryRevision()
		svc.applySyncComplete(batch)
		if (svc.ImagePackDiscoveryRevision() != before) != changed {
			t.Fatalf("unexpected discovery invalidation for %+v", batch)
		}
	}
	apply(&jsoncmd.SyncComplete{Rooms: map[id.RoomID]*jsoncmd.SyncRoom{
		roomID: {Meta: &database.Room{ID: roomID, Name: &name}},
	}}, true)
	apply(&jsoncmd.SyncComplete{Rooms: map[id.RoomID]*jsoncmd.SyncRoom{
		roomID: {Meta: &database.Room{ID: roomID, Name: &name}},
	}}, false)
	apply(&jsoncmd.SyncComplete{Rooms: map[id.RoomID]*jsoncmd.SyncRoom{
		roomID: {State: map[event.Type]map[string]database.EventRowID{stateImagePack: {"pack": 1}}},
	}}, true)
	apply(&jsoncmd.SyncComplete{Rooms: map[id.RoomID]*jsoncmd.SyncRoom{
		roomID: {Events: []*database.Event{{Type: event.EventRedaction.Type}}},
	}}, false)
	apply(&jsoncmd.SyncComplete{Rooms: map[id.RoomID]*jsoncmd.SyncRoom{
		roomID: {Events: []*database.Event{{Type: stateImagePack.Type, RedactedBy: "$redaction"}}},
	}}, true)
	apply(&jsoncmd.SyncComplete{AccountData: map[event.Type]*database.AccountData{
		accountDataImagePackRooms: {Content: jsontext.Value(`{"rooms":{}}`)},
	}}, true)
	apply(&jsoncmd.SyncComplete{LeftRooms: []id.RoomID{roomID}}, true)
}
