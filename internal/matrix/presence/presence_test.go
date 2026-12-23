// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package presence

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"crychic/internal/hicli"
	"crychic/internal/hicli/database"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"crychic/internal/config"
	"crychic/internal/config/configtest"
	"crychic/internal/msc"
	"crychic/internal/state"
)

func TestPresenceFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode config.PresenceMode
		idle bool
		want event.Presence
	}{
		{config.PresenceAutomatic, false, event.PresenceOnline},
		{config.PresenceAutomatic, true, event.PresenceUnavailable},
		{config.PresenceOnline, true, event.PresenceOnline},
		{config.PresenceAway, false, event.PresenceUnavailable},
		{config.PresenceOffline, false, event.PresenceOffline},
	} {
		if got := presenceFor(tc.mode, tc.idle); got != tc.want {
			t.Errorf("presenceFor(%q, %v) = %q, want %q", tc.mode, tc.idle, got, tc.want)
		}
	}
}

func TestApplyPresenceLocked(t *testing.T) {
	t.Parallel()
	const alice = id.UserID("@alice:example.org")
	st := state.NewStore()

	if !applyLocked(st, alice, event.PresenceUnavailable, "away for lunch") {
		t.Fatal("first update reported no change")
	}
	if st.Presence[alice] != state.PresenceUnavailable || st.StatusMessages[alice] != "away for lunch" {
		t.Fatalf("got %v %q", st.Presence[alice], st.StatusMessages[alice])
	}
	if applyLocked(st, alice, event.PresenceUnavailable, "away for lunch") {
		t.Error("identical update reported a change")
	}
	if !applyLocked(st, alice, event.PresenceOnline, "") {
		t.Fatal("clearing update reported no change")
	}
	if _, ok := st.StatusMessages[alice]; ok || st.Presence[alice] != state.PresenceOnline {
		t.Errorf("status not cleared: %v %q", st.Presence[alice], st.StatusMessages[alice])
	}
	if applyLocked(st, alice, event.Presence("busy"), "meeting") {
		t.Error("unknown presence value applied")
	}
	if st.StatusMessages[alice] != "" {
		t.Error("status from unknown presence value stored")
	}
}

type testHost struct {
	room    id.RoomID
	offline func() bool
}

func (*testHost) Notify()                 {}
func (*testHost) SessionEnded() bool      { return false }
func (h *testHost) ActiveRoom() id.RoomID { return h.room }
func (h *testHost) Offline() bool         { return h.offline != nil && h.offline() }

func newTestPresence(t *testing.T, serverURL string, self id.UserID, mode config.PresenceMode, sliding bool) *Presence {
	t.Helper()
	cli, err := mautrix.NewClient(serverURL, self, "tok")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	cli.DefaultHTTPRetries = 0
	hc := &hicli.HiClient{
		Client:  cli,
		Account: &database.Account{UserID: self, DeviceID: "DEV", HomeserverURL: serverURL},
	}
	if sliding {
		cli.SpecVersions = &mautrix.RespVersions{
			UnstableFeatures: map[string]bool{msc.SlidingSyncFeature.UnstableFlag: true},
		}
	}
	prefs := config.DefaultAccountPreferences()
	prefs.PresenceMode = mode
	prefsStore := configtest.AccountPrefsStore(t, t.TempDir(), "acc", prefs)
	st := state.NewStore()
	st.Account.UserID = self
	s := New(&testHost{}, func() *hicli.HiClient { return hc }, st, func() *config.AccountPrefsStore { return prefsStore }, zerolog.Nop())
	hc.SyncHooks.Presence = s.Ingest
	hc.SyncHooks.PresencePublished = s.Published
	s.Seed()
	t.Cleanup(func() {
		s.Stop(true)
		prefsStore.Flush()
	})
	return s
}

func TestFetchPresenceErrorHandling(t *testing.T) {
	t.Parallel()
	const (
		self      = id.UserID("@me:example.org")
		missing   = id.UserID("@missing:remote.org")
		forbidden = id.UserID("@private:remote.org")
		alice     = id.UserID("@alice:example.org")
		flaky     = id.UserID("@flaky:example.org")
	)
	var flakyCalls atomic.Int32
	var unrec atomic.Bool
	var totalCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if unrec.Load() {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errcode":"M_UNRECOGNIZED","error":"Unrecognized"}`))
			return
		}
		switch r.URL.Path {
		case "/_matrix/client/v3/presence/" + string(missing) + "/status":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errcode":"M_NOT_FOUND","error":"Not found"}`))
		case "/_matrix/client/v3/presence/" + string(forbidden) + "/status":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errcode":"M_FORBIDDEN","error":"Forbidden"}`))
		case "/_matrix/client/v3/presence/" + string(alice) + "/status":
			_, _ = w.Write([]byte(`{"presence":"online","status_msg":"hi"}`))
		case "/_matrix/client/v3/presence/" + string(flaky) + "/status":
			if flakyCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"errcode":"M_UNKNOWN","error":"boom"}`))
				return
			}
			_, _ = w.Write([]byte(`{"presence":"unavailable"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	s := newTestPresence(t, srv.URL, self, config.PresenceAutomatic, false)
	// Per-user 404 M_NOT_FOUND / 403 M_FORBIDDEN / transient 500 must not disable presence or drop batch updates.
	s.fetchUsers(t.Context(), []id.UserID{missing, forbidden, alice, flaky})
	if s.unsupported() {
		t.Fatal("per-user error marked presenceUnsupported")
	}
	s.store.WithRLock(func(st *state.Store) {
		if st.Presence[alice] != state.PresenceOnline || st.StatusMessages[alice] != "hi" {
			t.Fatalf("alice = %v %q, want online/hi", st.Presence[alice], st.StatusMessages[alice])
		}
	})

	// Transient 500 must not poison TTL, so an immediate retry succeeds.
	s.fetchUsers(t.Context(), []id.UserID{flaky})
	s.store.WithRLock(func(st *state.Store) {
		if st.Presence[flaky] != state.PresenceUnavailable {
			t.Fatalf("flaky = %v, want unavailable after retry", st.Presence[flaky])
		}
	})

	// M_UNRECOGNIZED disables future fetches.
	unrec.Store(true)
	s.fetchUsers(t.Context(), []id.UserID{"@other:example.org"})
	if !s.unsupported() {
		t.Fatal("M_UNRECOGNIZED did not mark presenceUnsupported")
	}
	before := totalCalls.Load()
	s.fetchUsers(t.Context(), []id.UserID{"@another:example.org"})
	if totalCalls.Load() != before {
		t.Fatalf("expected no requests after M_UNRECOGNIZED, got %d", totalCalls.Load()-before)
	}
}

func TestPublishPresenceFallbackAndRollback(t *testing.T) {
	t.Parallel()
	const self = id.UserID("@me:example.org")
	var (
		mu       sync.Mutex
		failPut  bool
		lastBody struct {
			Presence  event.Presence `json:"presence"`
			StatusMsg string         `json:"status_msg"`
		}
		putCount int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errcode":"M_NOT_FOUND","error":"No presence"}`))
			return
		}
		mu.Lock()
		fail := failPut
		if !fail {
			_ = json.UnmarshalRead(r.Body, &lastBody)
			putCount++
		}
		mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"errcode":"M_UNKNOWN","error":"transient"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	s := newTestPresence(t, srv.URL, self, config.PresenceAutomatic, false)
	if err := s.publish(t.Context(), nil); err != nil {
		t.Fatalf("publishPresence on GET M_NOT_FOUND: %v", err)
	}
	mu.Lock()
	if putCount != 1 || lastBody.Presence != event.PresenceOnline || lastBody.StatusMsg != "" {
		mu.Unlock()
		t.Fatalf("putCount=%d body=%+v", putCount, lastBody)
	}
	failPut = true
	mu.Unlock()

	// Failed Refresh rolls back last so a later retry publishes.
	s.pickMode(config.PresenceAway)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got, _ := s.last.Load().(event.Presence); got == event.PresenceOnline {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got, _ := s.last.Load().(event.Presence); got != event.PresenceOnline {
		t.Fatalf("lastPresence = %q, want rollback to online", got)
	}
}

func TestSlidingPresenceLoop(t *testing.T) {
	t.Parallel()
	const (
		self   = id.UserID("@me:example.org")
		dmPeer = id.UserID("@alice:example.org")
	)
	var (
		selfPuts atomic.Int32
		selfGets atomic.Int32
		peerGets atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_matrix/client/v3/presence/" + string(self) + "/status":
			if r.Method == http.MethodGet {
				selfGets.Add(1)
				_, _ = w.Write([]byte(`{"presence":"online","status_msg":"lunch"}`))
				return
			}
			selfPuts.Add(1)
			_, _ = w.Write([]byte(`{}`))
		case "/_matrix/client/v3/presence/" + string(dmPeer) + "/status":
			peerGets.Add(1)
			_, _ = w.Write([]byte(`{"presence":"online"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Non-sliding-sync service does not start the periodic loop.
	v3 := newTestPresence(t, srv.URL, self, config.PresenceAutomatic, false)
	v3.pollEvery = 15 * time.Millisecond
	v3.startLoop()
	v3.pollMu.Lock()
	v3Started := v3.pollCancel != nil
	v3.pollMu.Unlock()
	if v3Started {
		t.Fatal("presence loop started for non-sliding-sync service")
	}

	s := newTestPresence(t, srv.URL, self, config.PresenceAutomatic, true)
	s.pollEvery = 20 * time.Millisecond
	s.store.WithLock(func(st *state.Store) {
		st.Rooms["!dm:example.org"] = &state.Room{ID: "!dm:example.org", DMUserID: dmPeer}
	})
	s.host.(*testHost).room = "!dm:example.org"

	// While system network is offline, pollSliding does no I/O.
	s.host.(*testHost).offline = func() bool { return true }
	s.pollSliding(t.Context())
	if selfPuts.Load() != 0 || peerGets.Load() != 0 {
		t.Fatalf("polled while offline: puts=%d peerGets=%d", selfPuts.Load(), peerGets.Load())
	}
	s.host.(*testHost).offline = nil

	// Start fetches the active DM and the user's own status message, and keeps
	// ticking until stopped.
	s.Start(t.Context())
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && peerGets.Load() < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if peerGets.Load() < 2 || selfPuts.Load() != 0 || selfGets.Load() == 0 {
		t.Fatalf("unexpected loop activity: puts=%d selfGets=%d peerGets=%d", selfPuts.Load(), selfGets.Load(), peerGets.Load())
	}
}

// Offline mode still polls self and sends nothing.
func TestSlidingPollInOfflineMode(t *testing.T) {
	t.Parallel()
	const self = id.UserID("@me:example.org")
	var selfPuts, selfGets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/_matrix/client/v3/presence/"+string(self)+"/status" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodGet {
			selfGets.Add(1)
			_, _ = w.Write([]byte(`{"presence":"online","status_msg":"lunch"}`))
			return
		}
		selfPuts.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	s := newTestPresence(t, srv.URL, self, config.PresenceOffline, true)
	s.pollSliding(t.Context())
	if selfPuts.Load() != 0 || selfGets.Load() != 1 {
		t.Fatalf("offline mode: puts=%d selfGets=%d, want 0 and 1", selfPuts.Load(), selfGets.Load())
	}
}

// pickMode does what the settings page does: save the mode, then refresh.
func (s *Presence) pickMode(mode config.PresenceMode) {
	s.prefs().Save(func(p *config.AccountPreferences) { p.PresenceMode = mode })
	s.Refresh()
}

// Only a mode the user picked is written with PUT. Going idle is left to sync,
// so it cannot overwrite a status message set on another device.
func TestOnlyPickedModeIsPut(t *testing.T) {
	t.Parallel()
	const self = id.UserID("@me:example.org")
	for _, sliding := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var puts atomic.Int32
			srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPut {
					puts.Add(1)
					_, _ = w.Write([]byte(`{}`))
					return
				}
				// The homeserver has not seen a report from this device yet.
				_, _ = w.Write([]byte(`{"presence":"offline","status_msg":"lunch"}`))
			}))
			s := newTestPresence(t, "http://matrix.example.org", self, config.PresenceAutomatic, sliding)
			s.client().Client.Client = srv.Client()
			expect := func(when string, wantPuts int32, want state.PresenceState) {
				t.Helper()
				synctest.Wait()
				if got := puts.Load(); got != wantPuts {
					t.Fatalf("sliding=%v %s: puts = %d, want %d", sliding, when, got, wantPuts)
				}
				s.store.WithRLock(func(st *state.Store) {
					if st.Presence[self] != want || st.StatusMessages[self] != "lunch" {
						t.Fatalf("sliding=%v %s: shows %v %q, want %v lunch", sliding, when, st.Presence[self], st.StatusMessages[self], want)
					}
				})
			}

			s.fetchUsers(t.Context(), []id.UserID{self})
			fetched := state.PresenceOffline
			if sliding {
				fetched = state.PresenceOnline
			}
			expect("after a fetch", 0, fetched)
			s.SetIdle(true)
			expect("idle", 0, state.PresenceUnavailable)
			s.SetIdle(false)
			expect("back", 0, state.PresenceOnline)
			s.pickMode(config.PresenceAway)
			expect("picked away", 1, state.PresenceUnavailable)
			s.pickMode(config.PresenceAutomatic)
			expect("picked automatic", 2, state.PresenceOnline)
			s.SetIdle(true)
			expect("idle again", 2, state.PresenceUnavailable)
		})
	}
}

func TestIngestStampsTTL(t *testing.T) {
	t.Parallel()
	const self = id.UserID("@me:example.org")
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"presence":"offline"}`))
	}))
	defer srv.Close()

	s := newTestPresence(t, srv.URL, self, config.PresenceAutomatic, false)
	s.Ingest([]*event.Event{{
		Sender: self,
		Type:   event.EphemeralEventPresence,
		Content: event.Content{
			Parsed: &event.PresenceEventContent{
				Presence:      event.PresenceOnline,
				StatusMessage: "working",
			},
		},
	}})

	// Freshly ingested presence satisfies TTL so fetchInitial does not overwrite it.
	s.fetchInitial(t.Context())
	if gets.Load() != 0 {
		t.Fatalf("fetchInitialPresence issued %d GETs after Ingest", gets.Load())
	}
}

func TestRefreshPresenceRateLimitConverges(t *testing.T) {
	t.Parallel()
	const self = id.UserID("@me:example.org")
	var (
		mu       sync.Mutex
		putCount int
		lastSent event.Presence
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"presence":"online","status_msg":""}`))
			return
		}
		var body struct {
			Presence event.Presence `json:"presence"`
		}
		_ = json.UnmarshalRead(r.Body, &body)
		mu.Lock()
		putCount++
		n := putCount
		if n > 1 {
			lastSent = body.Presence
		}
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"errcode":"M_LIMIT_EXCEEDED","error":"Too many requests","retry_after_ms":40}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	s := newTestPresence(t, srv.URL, self, config.PresenceAutomatic, false)
	// Configure high client retries to verify Refresh disables mautrix retries.
	s.client().Client.DefaultHTTPRetries = 4
	s.client().Client.DefaultHTTPBackoff = 500 * time.Millisecond

	s.pickMode(config.PresenceAway)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := putCount == 2 && lastSent == event.PresenceUnavailable
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	gotCount, gotSent := putCount, lastSent
	mu.Unlock()
	if gotCount != 2 || gotSent != event.PresenceUnavailable {
		t.Fatalf("got putCount=%d lastSent=%q, want 2 and unavailable", gotCount, gotSent)
	}
	if got, _ := s.last.Load().(event.Presence); got != event.PresenceUnavailable {
		t.Fatalf("lastPresence = %q, want unavailable", got)
	}
}

// The server can end the session from inside a poll, so pausing must not wait
// for the poll. Stopping must, because the client goes away next.
func TestPauseDoesNotWaitForPollButStopDoes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newTestPresence(t, "http://matrix.example.org", "@me:example.org", config.PresenceAutomatic, true)
		polled := make(chan struct{})
		s.host.(*testHost).offline = func() bool {
			s.Pause()
			close(polled)
			return true
		}
		s.startLoop()
		<-polled

		release := make(chan struct{})
		s.host.(*testHost).offline = func() bool {
			<-release
			return true
		}
		s.startLoop()
		time.Sleep(pollInterval + time.Second)
		stopped := false
		go func() {
			s.Stop(true)
			stopped = true
		}()
		synctest.Wait()
		if stopped {
			t.Fatal("Stop returned while a poll was running")
		}
		close(release)
		synctest.Wait()
		if !stopped {
			t.Fatal("Stop did not return after the poll ended")
		}
	})
}
