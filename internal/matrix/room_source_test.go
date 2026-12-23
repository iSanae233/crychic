// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json/jsontext"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"crychic/internal/hicli/database"
	"crychic/internal/state"

	"go.mau.fi/util/jsontime"
	"maunium.net/go/mautrix/id"
)

func TestRoomSourceFrom(t *testing.T) {
	t.Parallel()
	state := func(typ, stateKey, content string) *database.Event {
		return &database.Event{ID: id.EventID("$" + typ + stateKey), Type: typ, StateKey: &stateKey, Content: jsontext.Value(content)}
	}
	src := roomSourceFrom([]*database.Event{
		state("m.room.member", "@a:big.org", `{"membership":"join"}`),
		state("m.room.member", "@b:big.org", `{"membership":"join"}`),
		state("m.room.member", "@c:small.org", `{"membership":"join"}`),
		state("m.room.member", "@d:gone.org", `{"membership":"leave"}`),
		state("m.room.canonical_alias", "", `{"alias":"#room:small.org","alt_aliases":["#room:alias.org"]}`),
		state("m.room.name", "", `{"name":"Room"}`),
		state("m.room.create", "", `{}`),
		{ID: "$message", Type: "m.room.message", Content: jsontext.Value(`{}`)},
	})
	want := &RoomSource{
		Servers: []RoomServer{
			{Name: "big.org", Joined: 2},
			{Name: "small.org", Joined: 1, Alias: true},
			{Name: "alias.org", Alias: true},
		},
		State: []RoomStateEntry{
			{Type: "m.room.canonical_alias", EventID: "$m.room.canonical_alias"},
			{Type: "m.room.create", EventID: "$m.room.create"},
			{Type: "m.room.name", EventID: "$m.room.name"},
		},
		Members: 4,
	}
	if !reflect.DeepEqual(src, want) {
		t.Fatalf("room source = %+v, want %+v", src, want)
	}
}

func TestMessageSourceShowsStateKey(t *testing.T) {
	t.Parallel()
	s := &Service{roomState: testRoomState(nil), store: state.NewStore()}
	stateKey := ""
	cacheTestEvent(s, 1, &database.Event{
		RowID: 1, ID: "$name", RoomID: "!room:x.org", Sender: "@alice:x.org", Type: "m.room.name",
		StateKey: &stateKey, Content: jsontext.Value(`{"name":"Room"}`),
	})
	src := s.GetMessageSource(context.Background(), "!room:x.org", "$name")
	if src == nil || !strings.Contains(src.OriginalJSON, `"state_key": ""`) {
		t.Fatalf("source = %+v, want the state key", src)
	}
}

func TestMessageSourceShowsStickyDuration(t *testing.T) {
	t.Parallel()
	s := &Service{roomState: testRoomState(nil), store: state.NewStore()}
	cacheTestEvent(s, 1, &database.Event{
		RowID: 1, ID: "$member", RoomID: "!room:x.org", Sender: "@alice:x.org", Type: "m.room.encrypted",
		DecryptedType: "m.rtc.member", Content: jsontext.Value(`{"algorithm":"m.megolm.v1.aes-sha2"}`),
		Decrypted: jsontext.Value(`{"sticky_key":"LAPTOP"}`), StickyDuration: jsontime.MS(10 * time.Minute),
	})
	cacheTestEvent(s, 2, &database.Event{
		RowID: 2, ID: "$plain", RoomID: "!room:x.org", Sender: "@alice:x.org", Type: "m.room.message",
		Content: jsontext.Value(`{"body":"hi"}`),
	})
	const want = `"msc4354_sticky": {
    "duration_ms": 600000
  }`
	src := s.GetMessageSource(context.Background(), "!room:x.org", "$member")
	if src == nil || !strings.Contains(src.OriginalJSON, want) || !strings.Contains(src.DecryptedJSON, want) {
		t.Fatalf("source = %+v, want the sticky duration in both envelopes", src)
	}
	cacheTestEvent(s, 3, &database.Event{
		RowID: 3, ID: "$stable", RoomID: "!room:x.org", Sender: "@alice:x.org", Type: "m.rtc.member", Content: jsontext.Value(`{}`),
		Unsigned: jsontext.Value(`{"sticky_duration_remaining_ms":1000}`), StickyDuration: jsontime.MS(10 * time.Minute),
	})
	src = s.GetMessageSource(context.Background(), "!room:x.org", "$stable")
	if src == nil || !strings.Contains(src.OriginalJSON, `"sticky": {`) || strings.Contains(src.OriginalJSON, "msc4354_sticky") {
		t.Fatalf("source = %+v, want the stable sticky object", src)
	}
	src = s.GetMessageSource(context.Background(), "!room:x.org", "$plain")
	if src == nil || strings.Contains(src.OriginalJSON, "msc4354_sticky") {
		t.Fatalf("source = %+v, want no sticky object on a plain event", src)
	}
}

func TestMessageSourceRedactedStripsContentAndDecryptedPayload(t *testing.T) {
	t.Parallel()
	s := &Service{roomState: testRoomState(nil), store: state.NewStore()}
	ts := jsontime.UM(time.UnixMilli(1700000000000))
	redTs := jsontime.UM(time.UnixMilli(1700000005000))
	stateKey := "@bob:x.org"

	cacheTestEvent(s, 1, &database.Event{
		RowID:           1,
		ID:              "$enc",
		RoomID:          "!room:x.org",
		Sender:          "@alice:x.org",
		Type:            "m.room.encrypted",
		Timestamp:       ts,
		Content:         jsontext.Value(`{"algorithm":"m.megolm.v1.aes-sha2","ciphertext":"SECRET_CIPHER","session_id":"sess1"}`),
		DecryptedType:   "m.room.message",
		Decrypted:       jsontext.Value(`{"msgtype":"m.text","body":"TOP SECRET"}`),
		MegolmSessionID: "sess1",
		StickyDuration:  jsontime.MS(5 * time.Minute),
		Unsigned:        jsontext.Value(`{"m.relations":{"m.replace":{"event_id":"$edit"}},"redacted_because":{"event_id":"$red1","sender":"@alice:x.org"}}`),
		RedactedBy:      "$red1",
	})
	src := s.GetMessageSource(context.Background(), "!room:x.org", "$enc")
	if src == nil {
		t.Fatal("GetMessageSource($enc) = nil")
	}
	if src.EventType != "m.room.encrypted" || src.SessionID != "" || src.DecryptedJSON != "" {
		t.Fatalf("redacted encrypted metadata = %+v, want EventType=m.room.encrypted, empty SessionID and DecryptedJSON", src)
	}
	for _, leaked := range []string{"SECRET_CIPHER", "TOP SECRET", "sess1", "msc4354_sticky", "m.relations", "$edit"} {
		if strings.Contains(src.OriginalJSON, leaked) {
			t.Fatalf("OriginalJSON leaked %q:\n%s", leaked, src.OriginalJSON)
		}
	}
	if !strings.Contains(src.OriginalJSON, `"content": {}`) || !strings.Contains(src.OriginalJSON, `"redacted_because"`) {
		t.Fatalf("OriginalJSON missing stripped content or redacted_because:\n%s", src.OriginalJSON)
	}

	// Live-redacted event whose Unsigned lacks redacted_because resolves it from the redaction event.
	cacheTestEvent(s, 2, &database.Event{
		RowID:     2,
		ID:        "$plain",
		RoomID:    "!room:x.org",
		Sender:    "@alice:x.org",
		Type:      "m.room.message",
		Timestamp: ts,
		Content:   jsontext.Value(`{"msgtype":"m.text","body":"deleted text"}`),
		Unsigned:  jsontext.Value(`{"prev_content":{"body":"old"}}`),
	})
	cacheTestEvent(s, 3, &database.Event{
		RowID:     3,
		ID:        "$red2",
		RoomID:    "!room:x.org",
		Sender:    "@mod:x.org",
		Type:      "m.room.redaction",
		Timestamp: redTs,
		Content:   jsontext.Value(`{"redacts":"$plain","reason":"spam"}`),
	})
	s.timeline.markRedacted("$plain", "$red2")
	src = s.GetMessageSource(context.Background(), "!room:x.org", "$plain")
	if src == nil {
		t.Fatal("GetMessageSource($plain) = nil")
	}
	for _, leaked := range []string{"deleted text", "prev_content"} {
		if strings.Contains(src.OriginalJSON, leaked) {
			t.Fatalf("OriginalJSON leaked %q:\n%s", leaked, src.OriginalJSON)
		}
	}
	if !strings.Contains(src.OriginalJSON, `"content": {}`) || !strings.Contains(src.OriginalJSON, `"event_id": "$red2"`) {
		t.Fatalf("OriginalJSON missing stripped content or synthesized redacted_because:\n%s", src.OriginalJSON)
	}

	// Redacted m.room.member keeps only protected keys per Matrix room v11 spec.
	cacheTestEvent(s, 4, &database.Event{
		RowID:      4,
		ID:         "$mem",
		RoomID:     "!room:x.org",
		Sender:     "@bob:x.org",
		Type:       "m.room.member",
		StateKey:   &stateKey,
		Timestamp:  ts,
		Content:    jsontext.Value(`{"membership":"join","displayname":"Bad Name","avatar_url":"mxc://x.org/a","join_authorised_via_users_server":"@admin:x.org","third_party_invite":{"display_name":"Hidden","signed":{"mxid":"@bob:x.org"}}}`),
		RedactedBy: "$red3",
	})
	src = s.GetMessageSource(context.Background(), "!room:x.org", "$mem")
	if src == nil {
		t.Fatal("GetMessageSource($mem) = nil")
	}
	for _, leaked := range []string{"Bad Name", "avatar_url", "Hidden"} {
		if strings.Contains(src.OriginalJSON, leaked) {
			t.Fatalf("redacted member OriginalJSON leaked %q:\n%s", leaked, src.OriginalJSON)
		}
	}
	for _, kept := range []string{`"membership": "join"`, `"join_authorised_via_users_server": "@admin:x.org"`, `"signed"`} {
		if !strings.Contains(src.OriginalJSON, kept) {
			t.Fatalf("redacted member OriginalJSON missing protected key %s:\n%s", kept, src.OriginalJSON)
		}
	}
}

func TestMessageSourceShowsLatestEdit(t *testing.T) {
	t.Parallel()
	s := &Service{roomState: testRoomState(nil), store: state.NewStore()}
	cacheTestEvent(s, 1, &database.Event{
		RowID: 1, ID: "$plain", RoomID: "!room:x.org", Sender: "@alice:x.org", Type: "m.room.message",
		Content:       jsontext.Value(`{"msgtype":"m.text","body":"OLD","m.relates_to":{"m.in_reply_to":{"event_id":"$parent"}}}`),
		LastEditRowID: 2,
	})
	cacheTestEvent(s, 2, &database.Event{
		RowID: 2, ID: "$edit", RoomID: "!room:x.org", Sender: "@alice:x.org", Type: "m.room.message",
		Content: jsontext.Value(`{"body":"* NEW","m.new_content":{"msgtype":"m.text","body":"NEW"},"m.relates_to":{"rel_type":"m.replace","event_id":"$plain"}}`),
	})
	cacheTestEvent(s, 3, &database.Event{
		RowID: 3, ID: "$enc", RoomID: "!room:x.org", Sender: "@alice:x.org", Type: "m.room.encrypted",
		Content:       jsontext.Value(`{"algorithm":"m.megolm.v1.aes-sha2","ciphertext":"CIPHER"}`),
		DecryptedType: "m.room.message", Decrypted: jsontext.Value(`{"msgtype":"m.text","body":"OLD"}`),
		LastEditRowID: 4,
	})
	cacheTestEvent(s, 4, &database.Event{
		RowID: 4, ID: "$encedit", RoomID: "!room:x.org", Sender: "@alice:x.org", Type: "m.room.encrypted",
		DecryptedType: "m.room.message",
		Decrypted:     jsontext.Value(`{"body":"* NEW","m.new_content":{"msgtype":"m.text","body":"NEW"},"m.relates_to":{"rel_type":"m.replace","event_id":"$enc"}}`),
	})

	src := s.GetMessageSource(context.Background(), "!room:x.org", "$plain")
	if src == nil || strings.Contains(src.OriginalJSON, "OLD") || !strings.Contains(src.OriginalJSON, `"body": "NEW"`) || !strings.Contains(src.OriginalJSON, "$parent") {
		t.Fatalf("plain source = %+v, want the edited body with the original relation", src)
	}
	src = s.GetMessageSource(context.Background(), "!room:x.org", "$enc")
	if src == nil || strings.Contains(src.DecryptedJSON, "OLD") || !strings.Contains(src.DecryptedJSON, `"body": "NEW"`) {
		t.Fatalf("encrypted source = %+v, want the edited decrypted body", src)
	}

	s.timeline.markRedacted("$encedit", "$red")
	src = s.GetMessageSource(context.Background(), "!room:x.org", "$enc")
	if src == nil || !strings.Contains(src.DecryptedJSON, `"body": "OLD"`) {
		t.Fatalf("source = %+v, want the original body once the edit is redacted", src)
	}
}

func TestRoomSourceListsStickyEvents(t *testing.T) {
	t.Parallel()
	const stickyRoom = id.RoomID("!sticky:example.org")
	svc := newHicliTestService(t, http.NotFoundHandler())
	ctx := context.Background()
	if err := svc.client.DB.Room.CreateRow(ctx, stickyRoom); err != nil {
		t.Fatal(err)
	}
	// With the member list already loaded, the room source reads only the
	// database and asks the homeserver for nothing.
	if err := svc.client.DB.Room.Update(ctx, &database.Room{ID: stickyRoom, HasMemberList: true}); err != nil {
		t.Fatal(err)
	}
	evt := &database.Event{
		ID: "$sticky", RoomID: stickyRoom, Sender: "@alice:example.org", Type: "m.rtc.member",
		Timestamp: jsontime.UM(time.Now().Add(-time.Minute)), Content: jsontext.Value(`{}`), Unsigned: jsontext.Value(`{"msc4354_sticky_duration_ttl_ms":600000}`),
		StickyDuration: jsontime.MS(10 * time.Minute),
	}
	if _, err := svc.client.DB.Event.Insert(ctx, evt); err != nil {
		t.Fatal(err)
	}
	src, err := svc.GetRoomSource(ctx, stickyRoom)
	if err != nil {
		t.Fatal(err)
	}
	if len(src.Sticky) != 1 || src.Sticky[0].EventID != "$sticky" {
		t.Fatalf("room source sticky events = %+v, want [$sticky]", src.Sticky)
	}
}
