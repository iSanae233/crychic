// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package delayed

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

type request struct {
	method string
	path   string
	query  string
	body   map[string]any
}

// newTestClient serves every request with respond and records
// what was asked.
func newTestClient(t *testing.T, respond func(w http.ResponseWriter, r request)) (*mautrix.Client, *[]request) {
	t.Helper()
	var reqs []request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req := request{method: r.Method, path: r.URL.EscapedPath(), query: r.URL.RawQuery}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req.body); err != nil {
				t.Errorf("request body is not a JSON object: %s", raw)
			}
		}
		reqs = append(reqs, req)
		w.Header().Set("Content-Type", "application/json")
		respond(w, req)
	}))
	t.Cleanup(srv.Close)
	cli, err := mautrix.NewClient(srv.URL, "@me:example.org", "token")
	if err != nil {
		t.Fatal(err)
	}
	return cli, &reqs
}

func writeMatrixError(w http.ResponseWriter, status int, code, msg string) {
	w.WriteHeader(status)
	_ = json.MarshalEncode(jsontext.NewEncoder(w), map[string]string{"errcode": code, "error": msg})
}

func TestSchedulePaths(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		api       API
		wantPath  string
		wantQuery string
		wantBody  map[string]any
	}{
		{
			name:     "stable",
			api:      Stable,
			wantPath: "/_matrix/client/v3/rooms/%21room:example.org/delayed_event/m.room.message/txn1",
			wantBody: map[string]any{"delay_ms": float64(90000), "content": map[string]any{"body": "hi"}},
		},
		{
			name:     "unstable",
			api:      Unstable,
			wantPath: "/_matrix/client/unstable/org.matrix.msc4140/rooms/%21room:example.org/delayed_event/m.room.message/txn1",
			wantBody: map[string]any{"delay_ms": float64(90000), "content": map[string]any{"body": "hi"}},
		},
		{
			name:      "legacy",
			api:       Legacy,
			wantPath:  "/_matrix/client/v3/rooms/%21room:example.org/send/m.room.message/txn1",
			wantQuery: "org.matrix.msc4140.delay=90000",
			wantBody:  map[string]any{"body": "hi"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, reqs := newTestClient(t, func(w http.ResponseWriter, _ request) {
				_ = json.MarshalEncode(jsontext.NewEncoder(w), map[string]string{"delay_id": "syd_abc"})
			})
			got, err := Schedule(context.Background(), cli, tt.api, "!room:example.org", event.EventMessage,
				map[string]any{"body": "hi"}, 90*time.Second, 0, "txn1")
			if err != nil {
				t.Fatal(err)
			}
			if got != "syd_abc" {
				t.Errorf("delay ID = %q, want syd_abc", got)
			}
			if len(*reqs) != 1 {
				t.Fatalf("got %d requests, want 1", len(*reqs))
			}
			req := (*reqs)[0]
			if req.method != http.MethodPut || req.path != tt.wantPath || req.query != tt.wantQuery {
				t.Errorf("request = %s %s?%s, want PUT %s?%s", req.method, req.path, req.query, tt.wantPath, tt.wantQuery)
			}
			gotBody, _ := json.Marshal(req.body, json.Deterministic(true))
			wantBody, _ := json.Marshal(tt.wantBody, json.Deterministic(true))
			if string(gotBody) != string(wantBody) {
				t.Errorf("body = %s, want %s", gotBody, wantBody)
			}
		})
	}
}

func TestScheduleRejectsWithoutCalling(t *testing.T) {
	t.Parallel()
	cli, reqs := newTestClient(t, func(w http.ResponseWriter, _ request) {
		t.Error("unexpected request")
	})
	ctx := context.Background()
	if _, err := Schedule(ctx, cli, Unsupported, "!r:x", event.EventMessage, map[string]any{}, time.Minute, 0, "t"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("unsupported: err = %v", err)
	}
	if _, err := Schedule(ctx, cli, Stable, "!r:x", event.EventMessage, map[string]any{}, 0, 0, "t"); !errors.Is(err, ErrDelayTooLarge) {
		t.Errorf("zero delay: err = %v", err)
	}
	if len(*reqs) != 0 {
		t.Errorf("made %d requests, want 0", len(*reqs))
	}
}

func TestScheduleErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		code   string
		want   error
	}{
		{"stable too large", http.StatusBadRequest, "M_DELAY_TOO_LARGE", ErrDelayTooLarge},
		{"unstable too large", http.StatusBadRequest, "ORG.MATRIX.MSC4140_DELAY_TOO_LARGE", ErrDelayTooLarge},
		{"legacy too large", http.StatusBadRequest, "M_MAX_DELAY_EXCEEDED", ErrDelayTooLarge},
		{"too many", http.StatusTooManyRequests, "M_LIMIT_EXCEEDED", ErrTooManyScheduled},
		{"unrecognized", http.StatusNotFound, "M_UNRECOGNIZED", ErrUnsupported},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, reqs := newTestClient(t, func(w http.ResponseWriter, _ request) {
				if tt.status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "3600")
				}
				writeMatrixError(w, tt.status, tt.code, "no")
			})
			_, err := Schedule(context.Background(), cli, Stable, "!r:x", event.EventMessage, map[string]any{}, time.Minute, 0, "t")
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			// The scheduled-event limit must not be retried after Retry-After.
			if len(*reqs) != 1 {
				t.Errorf("made %d requests, want 1", len(*reqs))
			}
		})
	}
}

func TestScheduleMissingDelayID(t *testing.T) {
	t.Parallel()
	cli, _ := newTestClient(t, func(w http.ResponseWriter, _ request) {
		_, _ = io.WriteString(w, `{}`)
	})
	if _, err := Schedule(context.Background(), cli, Stable, "!r:x", event.EventMessage, map[string]any{}, time.Minute, 0, "t"); err == nil {
		t.Error("expected an error when the server returns no delay ID")
	}
}

func TestUpdatePaths(t *testing.T) {
	t.Parallel()
	tests := []struct {
		api      API
		wantPath string
		wantBody string
	}{
		{Stable, "/_matrix/client/v1/delayed_events/syd_abc/cancel", `{}`},
		{Unstable, "/_matrix/client/unstable/org.matrix.msc4140/delayed_events/syd_abc/cancel", `{}`},
		{Legacy, "/_matrix/client/unstable/org.matrix.msc4140/delayed_events/syd_abc", `{"action":"cancel"}`},
	}
	for _, tt := range tests {
		cli, reqs := newTestClient(t, func(w http.ResponseWriter, _ request) {
			_, _ = io.WriteString(w, `{}`)
		})
		if tt.api == Legacy {
			cli.SpecVersions = &mautrix.RespVersions{UnstableFeatures: map[string]bool{"org.matrix.msc4140": true}}
		}
		if err := Update(context.Background(), cli, tt.api, "syd_abc", event.DelayActionCancel); err != nil {
			t.Fatalf("api %d: %v", tt.api, err)
		}
		req := (*reqs)[0]
		body, _ := json.Marshal(req.body, json.Deterministic(true))
		if req.method != http.MethodPost || req.path != tt.wantPath || string(body) != tt.wantBody {
			t.Errorf("api %d: request = %s %s %s, want POST %s %s", tt.api, req.method, req.path, body, tt.wantPath, tt.wantBody)
		}
	}
}

func TestUpdateErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		code   string
		want   error
	}{
		{"not found", http.StatusNotFound, "M_NOT_FOUND", ErrNotFound},
		{"conflict", http.StatusConflict, "M_UNKNOWN", ErrFinalised},
		{"bare 404", http.StatusNotFound, "", ErrUnsupported},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, _ := newTestClient(t, func(w http.ResponseWriter, _ request) {
				if tt.code == "" {
					w.WriteHeader(tt.status)
					return
				}
				writeMatrixError(w, tt.status, tt.code, "no")
			})
			err := Update(context.Background(), cli, Stable, "syd_abc", event.DelayActionSend)
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestLookup(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		resp string
		want Status
	}{
		{
			name: "scheduled",
			resp: `{"delay_id":"syd_abc","room_id":"!r:x","type":"m.room.message","delay_ms":60000,"delayed_since_ts":1000,"content":{}}`,
			want: Status{Outcome: Scheduled, SendAt: time.UnixMilli(61000)},
		},
		{
			name: "sent",
			resp: `{"delay_id":"syd_abc","delay_ms":60000,"delayed_since_ts":1000,"finalised":{"event_id":"$sent","finalised_ts":61000}}`,
			want: Status{Outcome: Sent, EventID: "$sent"},
		},
		{
			name: "cancelled",
			resp: `{"delay_id":"syd_abc","delay_ms":60000,"delayed_since_ts":1000,"finalised":{"finalised_ts":5000}}`,
			want: Status{Outcome: Cancelled},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, reqs := newTestClient(t, func(w http.ResponseWriter, _ request) {
				_, _ = io.WriteString(w, tt.resp)
			})
			got, err := Lookup(context.Background(), cli, Stable, "syd_abc")
			if err != nil {
				t.Fatal(err)
			}
			if got.Outcome != tt.want.Outcome || !got.SendAt.Equal(tt.want.SendAt) || got.EventID != tt.want.EventID || got.Err != nil {
				t.Errorf("status = %+v, want %+v", got, tt.want)
			}
			if p := (*reqs)[0].path; p != "/_matrix/client/v1/delayed_events/syd_abc" {
				t.Errorf("path = %s", p)
			}
		})
	}
}

func TestLookupFailed(t *testing.T) {
	t.Parallel()
	cli, _ := newTestClient(t, func(w http.ResponseWriter, _ request) {
		_, _ = io.WriteString(w, `{"delay_id":"syd_abc","finalised":{"error":{"errcode":"M_FORBIDDEN","error":"no power"},"finalised_ts":5}}`)
	})
	got, err := Lookup(context.Background(), cli, Unstable, "syd_abc")
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != Failed || !errors.Is(got.Err, mautrix.MForbidden) {
		t.Errorf("status = %+v, want failed with M_FORBIDDEN", got)
	}
}

func TestLookupLegacy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		resp    string
		want    Outcome
		wantErr error
	}{
		{"scheduled", `{"scheduled":[{"delay_id":"syd_abc","delay":60000,"running_since":1000}]}`, Scheduled, nil},
		{"sent", `{"finalised":[{"scheduled_event":{"delay_id":"syd_abc"},"outcome":"send","reason":"delay","event_id":"$e"}]}`, Sent, nil},
		{"cancelled", `{"finalised":[{"scheduled_event":{"delay_id":"syd_abc"},"outcome":"cancel","reason":"action"}]}`, Cancelled, nil},
		{"failed", `{"finalised":[{"scheduled_event":{"delay_id":"syd_abc"},"outcome":"cancel","reason":"error","error":{"errcode":"M_FORBIDDEN"}}]}`, Failed, nil},
		{"deprecated keys", `{"delayed_events":[{"delay_id":"syd_abc","delay":1,"running_since":1}]}`, Scheduled, nil},
		{"other events only", `{"scheduled":[{"delay_id":"syd_other"}]}`, 0, ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, reqs := newTestClient(t, func(w http.ResponseWriter, _ request) {
				_, _ = io.WriteString(w, tt.resp)
			})
			got, err := Lookup(context.Background(), cli, Legacy, "syd_abc")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Outcome != tt.want {
				t.Errorf("outcome = %d, want %d", got.Outcome, tt.want)
			}
			if req := (*reqs)[0]; req.path != "/_matrix/client/unstable/org.matrix.msc4140/delayed_events" || req.query != "delay_id=syd_abc" {
				t.Errorf("request = %s?%s", req.path, req.query)
			}
		})
	}
}

func TestCallsNeedDelayID(t *testing.T) {
	t.Parallel()
	cli, _ := newTestClient(t, func(w http.ResponseWriter, _ request) {
		t.Error("unexpected request")
	})
	var empty id.DelayID
	if err := Update(context.Background(), cli, Stable, empty, event.DelayActionSend); !errors.Is(err, ErrNotFound) {
		t.Errorf("update: err = %v", err)
	}
	if _, err := Lookup(context.Background(), cli, Stable, empty); !errors.Is(err, ErrNotFound) {
		t.Errorf("lookup: err = %v", err)
	}
}

func TestScheduleSticky(t *testing.T) {
	t.Parallel()
	cli, reqs := newTestClient(t, func(w http.ResponseWriter, _ request) {
		_ = json.MarshalEncode(jsontext.NewEncoder(w), map[string]string{"delay_id": "d"})
	})
	for i, api := range []API{Stable, Unstable} {
		if _, err := Schedule(t.Context(), cli, api, "!r:x", event.Type{Type: "m.rtc.member", Class: event.MessageEventType}, map[string]any{}, time.Minute, 2*time.Hour, "t"); err != nil {
			t.Fatal(err)
		}
		req := (*reqs)[i]
		if req.query != "" || req.body["org.matrix.msc4354.sticky_duration_ms"] != float64(3600000) {
			t.Errorf("API %d: query %q, body %v, want the capped sticky duration in the body", api, req.query, req.body)
		}
	}
	cli.SpecVersions = &mautrix.RespVersions{Versions: []mautrix.SpecVersion{mautrix.MustParseSpecVersion("v1.20")}}
	if _, err := Schedule(t.Context(), cli, Stable, "!r:x", event.Type{Type: "m.rtc.member", Class: event.MessageEventType}, map[string]any{}, time.Minute, time.Hour, "t"); err != nil {
		t.Fatal(err)
	}
	if req := (*reqs)[2]; req.query != "" || req.body["sticky_duration_ms"] != float64(3600000) || len(req.body) != 3 {
		t.Errorf("v1.20: query %q, body %v, want only the stable name", req.query, req.body)
	}
	cli.SpecVersions = nil
	if _, err := Schedule(t.Context(), cli, Legacy, "!r:x", event.Type{Type: "m.rtc.member", Class: event.MessageEventType}, map[string]any{}, time.Minute, time.Hour, "t"); err != nil {
		t.Fatal(err)
	}
	if got := (*reqs)[3].query; got != "org.matrix.msc4140.delay=60000&org.matrix.msc4354.sticky_duration_ms=3600000" {
		t.Errorf("legacy query %q", got)
	}
}
