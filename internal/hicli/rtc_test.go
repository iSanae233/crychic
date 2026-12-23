// Copyright (c) 2024 Tulir Asokan
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package hicli

import (
	"encoding/json/v2"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"maunium.net/go/mautrix"

	"crychic/internal/hicli/jsoncmd"
)

func TestParseRTCTransports(t *testing.T) {
	var spec, legacy RTCTransportsResponse
	_ = json.Unmarshal([]byte(`{"transports":[{"type":"m.livekit","url":"wss://a"},{"type":"m.livekit"}]}`), &spec)
	_ = json.Unmarshal([]byte(`{"rtc_transports":[{"type":"livekit","url":"wss://b"},{"type":"livekit","livekit_service_url":"https://c"}]}`), &legacy)
	if got := spec.Parsed(); !slices.Equal(got, []jsoncmd.RTCTransport{{Type: "m.livekit", URL: "wss://a"}}) {
		t.Errorf("spec: %+v", got)
	}
	if got := legacy.Parsed(); !slices.Equal(got, []jsoncmd.RTCTransport{{Type: "m.livekit", URL: "wss://b"}}) {
		t.Errorf("legacy: %+v", got)
	}
}

func TestRTCPaths(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(`{"transports":[],"jwt":"t"}`))
	}))
	defer srv.Close()
	for _, tc := range []struct {
		versions *mautrix.RespVersions
		want     []string
	}{
		{&mautrix.RespVersions{UnstableFeatures: map[string]bool{"org.matrix.msc4143.stable": true, "org.matrix.msc4195.stable": true}}, []string{
			"GET /_matrix/client/v1/rtc/transports",
			"POST /_matrix/client/v1/rtc/livekit/get_token",
			"POST /_matrix/client/v1/rtc/livekit/delegate_delayed_leave",
		}},
		{&mautrix.RespVersions{UnstableFeatures: map[string]bool{"org.matrix.msc4143": true}}, []string{
			"GET /_matrix/client/unstable/org.matrix.msc4143/rtc/transports",
			"POST /_matrix/client/unstable/io.element.msc4195/rtc/livekit/get_token",
			"POST /_matrix/client/unstable/io.element.msc4195/rtc/livekit/delegate_delayed_leave",
		}},
	} {
		paths = nil
		cli, _ := mautrix.NewClient(srv.URL, "@me:x", "tok")
		cli.SpecVersions = tc.versions
		h := &HiClient{Client: cli}
		if _, err := h.RTCTransports(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := h.RTCLivekitGetToken(t.Context(), &mautrix.ReqRTCLivekitGetToken{}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.RTCLivekitDelegateDelayedLeave(t.Context(), &mautrix.ReqRTCLivekitDelegateDelayedLeave{}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(paths, tc.want) {
			t.Errorf("paths %v, want %v", paths, tc.want)
		}
	}
	cli, _ := mautrix.NewClient(srv.URL, "@me:x", "tok")
	if _, err := (&HiClient{Client: cli}).RTCTransports(t.Context()); err != ErrMatrixRTCUnsupported {
		t.Errorf("no MatrixRTC: %v", err)
	}
}

func TestStickyQuery(t *testing.T) {
	v120 := &mautrix.RespVersions{Versions: []mautrix.SpecVersion{mautrix.MustParseSpecVersion("v1.20")}}
	if got := StickyQuery(v120, time.Minute, 0); !maps.Equal(got, map[string]string{"sticky_duration_ms": "60000"}) {
		t.Errorf("v1.20: %v", got)
	}
	if got := StickyQuery(nil, 2*time.Hour, 0); !maps.Equal(got, map[string]string{"org.matrix.msc4354.sticky_duration_ms": "3600000"}) {
		t.Errorf("capped: %v", got)
	}
	if got := StickyQuery(nil, time.Minute, time.Second); !maps.Equal(got, map[string]string{"org.matrix.msc4354.sticky_duration_ms": "60000", "org.matrix.msc4140.delay": "1000"}) {
		t.Errorf("unstable: %v", got)
	}
}
