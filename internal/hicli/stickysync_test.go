// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package hicli

import (
	"fmt"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func TestSyncStoresStickyEvents(t *testing.T) {
	for _, tc := range []struct{ name, section, object, remaining string }{
		{"stable", "sticky", "sticky", "sticky_duration_remaining_ms"},
		{"unstable", "msc4354_sticky", "msc4354_sticky", "msc4354_sticky_duration_ttl_ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, ctx, _ := leftClient(t)
			evt := func(id string) string {
				return fmt.Sprintf(`{"event_id":%q,"sender":"@bob:example.org","type":"m.rtc.member","origin_server_ts":%d,
					"content":{},%q:{"duration_ms":600000},"unsigned":{%q:500000}}`, id, time.Now().UnixMilli(), tc.object, tc.remaining)
			}
			syncJoined(t, h, ctx, fmt.Sprintf(`{"timeline":{"events":[%s]},%q:{"events":[%s]}}`, evt("$timeline"), tc.section, evt("$section")))
			got, err := h.DB.Event.GetActiveSticky(ctx, sendTestRoom)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 {
				t.Fatalf("stored %d sticky events, want the timeline's and the section's", len(got))
			}
			for _, evt := range got {
				if evt.StickyDuration.Duration != 10*time.Minute || gjson.GetBytes(evt.Unsigned, tc.remaining).Int() != 500000 {
					t.Errorf("%s: duration %s, unsigned %s", evt.ID, evt.StickyDuration, evt.Unsigned)
				}
			}
		})
	}
}

func TestSyncSurvivesMalformedSticky(t *testing.T) {
	h, ctx, _ := leftClient(t)
	syncJoined(t, h, ctx, `{"timeline":{"events":[{"event_id":"$bad","sender":"@bob:example.org","type":"m.room.message",
		"origin_server_ts":1,"content":{"msgtype":"m.text","body":"hi"},"sticky":5}]}}`)
	evt, err := h.DB.Event.GetByID(ctx, sendTestRoom, "$bad")
	if err != nil || evt == nil || evt.StickyDuration.Duration != 0 {
		t.Fatalf("event = %+v, %v, want it stored as not sticky", evt, err)
	}
}
