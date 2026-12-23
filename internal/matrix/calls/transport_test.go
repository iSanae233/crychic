// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package calls

import (
	"crychic/internal/matrix/rtcwire"

	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"crychic/internal/hicli"
	"crychic/internal/matrix/delayed"

	"maunium.net/go/mautrix"
)

func newTransportTestCalls(t *testing.T, url string, versions *mautrix.RespVersions) *Calls {
	t.Helper()
	cli, err := mautrix.NewClient(url, "@me:example.org", "token")
	if err != nil {
		t.Fatal(err)
	}
	cli.SpecVersions = versions
	h := &hicli.HiClient{Client: cli}
	h.API = &hicli.JSONAPI{HiClient: h}
	s, _ := callsWithClient(h)
	return s
}

var delayedOK = delayed.Support{API: delayed.Stable, MaxDelay: 1 << 40, MaxScheduled: 10}

// stableRTCVersions advertises MatrixRTC, LiveKit and sticky events under
// the flags servers use before a spec release includes them.
func stableRTCVersions() *mautrix.RespVersions {
	return &mautrix.RespVersions{
		Versions:         []mautrix.SpecVersion{mautrix.SpecV119},
		UnstableFeatures: map[string]bool{"org.matrix.msc4143.stable": true, "org.matrix.msc4195.stable": true, "org.matrix.msc4354": true},
	}
}

func TestParseRTCSupport(t *testing.T) {
	t.Parallel()
	unstable := &mautrix.RespVersions{
		Versions:         []mautrix.SpecVersion{mautrix.SpecV119},
		UnstableFeatures: map[string]bool{"org.matrix.msc4143": true, "org.matrix.msc4354": true},
	}
	unstableLK := &mautrix.RespVersions{
		Versions:         []mautrix.SpecVersion{mautrix.SpecV119},
		UnstableFeatures: map[string]bool{"org.matrix.msc4143.stable": true, "org.matrix.msc4195.stable": true, "org.matrix.msc4354": true},
	}
	partial := &mautrix.RespVersions{
		Versions:         []mautrix.SpecVersion{mautrix.SpecV119},
		UnstableFeatures: map[string]bool{"org.matrix.msc4143": true},
	}
	none := &mautrix.RespVersions{Versions: []mautrix.SpecVersion{mautrix.SpecV119}}
	v120 := &mautrix.RespVersions{Versions: []mautrix.SpecVersion{mautrix.MustParseSpecVersion("v1.20")}}
	tests := []struct {
		name     string
		versions *mautrix.RespVersions
		delayed  delayed.Support
		api      RTCAPI
		missing  []RTCFeature
	}{
		{"unstable", unstable, delayedOK, RTCUnstable, nil},
		{"stable flags", unstableLK, delayedOK, RTCStable, nil},
		{"v1.20 without flags", v120, delayedOK, RTCStable, nil},
		{"partial", partial, delayed.Support{}, RTCUnstable, []RTCFeature{RTCFeatureStickyEvents, RTCFeatureDelayedEvents}},
		{"none", none, delayed.Support{}, RTCUnsupported, []RTCFeature{RTCFeatureMatrixRTC, RTCFeatureStickyEvents, RTCFeatureDelayedEvents}},
	}
	for _, tc := range tests {
		got := ParseRTCSupport(tc.versions, tc.delayed)
		if got.API != tc.api || !slices.Equal(got.Missing, tc.missing) {
			t.Errorf("%s: got %+v", tc.name, got)
		}
		if got.Available() != (len(tc.missing) == 0) {
			t.Errorf("%s: Available() = %v", tc.name, got.Available())
		}
	}
}

func TestRTCTransportsAndToken(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_matrix/client/v1/rtc/transports" {
			_, _ = w.Write([]byte(`{"transports":[{"type":"m.livekit","url":"wss://sfu"},{"type":"org.example","url":"x"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"jwt":"tok"}`))
	}))
	defer srv.Close()
	s := newTransportTestCalls(t, srv.URL, stableRTCVersions())
	urls, err := s.RTCTransports(t.Context())
	if err != nil || !slices.Equal(urls, []string{"wss://sfu"}) {
		t.Fatalf("transports: %v %v", err, urls)
	}
	jwt, err := s.LiveKitToken(t.Context(), &mautrix.ReqRTCLivekitGetToken{URL: urls[0], RoomID: "!r:x", SlotID: rtcwire.ElementSlot, MemberID: "m"})
	if err != nil || jwt != "tok" {
		t.Fatalf("token: %v %q", err, jwt)
	}

	s = newTransportTestCalls(t, srv.URL, &mautrix.RespVersions{Versions: []mautrix.SpecVersion{mautrix.SpecV119}})
	if _, err := s.RTCTransports(t.Context()); !errors.Is(err, ErrRTCUnsupported) {
		t.Fatalf("no MatrixRTC: %v", err)
	}
}
