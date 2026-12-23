// Copyright (c) 2024 Tulir Asokan
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package hicli

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"crychic/internal/hicli/jsoncmd"
	"crychic/internal/msc"
)

// ErrMatrixRTCUnsupported means the homeserver advertises no MatrixRTC.
var ErrMatrixRTCUnsupported = errors.New("server does not advertise MatrixRTC support")

// rtcPath uses the stable v1 API when the server has it, else the MSC prefix.
func rtcPath(cli *mautrix.Client, versions *mautrix.RespVersions, stable bool, unstablePrefix string, path ...any) (string, error) {
	switch {
	case stable:
		return cli.BuildClientURL(append([]any{"v1"}, path...)...), nil
	case versions.Supports(msc.MatrixRTCFeature):
		return cli.BuildClientURL(append([]any{"unstable", unstablePrefix}, path...)...), nil
	default:
		return "", ErrMatrixRTCUnsupported
	}
}

type RTCTransportsResponse struct {
	Transports []jsontext.Value `json:"transports"`
	// Legacy is the field name the reference implementation uses on the unstable endpoint.
	Legacy []jsontext.Value `json:"rtc_transports"`
}

func (resp RTCTransportsResponse) Parsed() []jsoncmd.RTCTransport {
	raw := resp.Transports
	if raw == nil {
		raw = resp.Legacy
	}
	var out []jsoncmd.RTCTransport
	for _, item := range raw {
		var t jsoncmd.RTCTransport
		if json.Unmarshal(item, &t) != nil {
			continue
		}
		if t.Type == msc.LiveKitTransport.Unstable {
			t.Type = msc.LiveKitTransport.Stable
		}
		if t.Type == "" || t.URL == "" {
			continue
		}
		out = append(out, t)
	}
	return slices.Compact(out)
}

func RTCTransportsURL(cli *mautrix.Client, versions *mautrix.RespVersions) (string, error) {
	return rtcPath(cli, versions, versions.Supports(msc.MatrixRTCStableFeature), msc.RTCEndpoint.Unstable, "rtc", "transports")
}

// RTCTransports reads the MSC4143 transports, and the older field names too.
func (h *HiClient) RTCTransports(ctx context.Context) (*jsoncmd.RespRTCTransports, error) {
	url, err := RTCTransportsURL(h.Client, h.Client.SpecVersions)
	if err != nil {
		return nil, err
	}
	var resp RTCTransportsResponse
	if _, err := h.Client.MakeRequest(ctx, http.MethodGet, url, nil, &resp); err != nil {
		return nil, err
	}
	return &jsoncmd.RespRTCTransports{Transports: resp.Parsed()}, nil
}

// RTCLivekitGetToken asks the homeserver for a LiveKit token (MSC4195).
func (h *HiClient) RTCLivekitGetToken(ctx context.Context, req *mautrix.ReqRTCLivekitGetToken) (*mautrix.RespRTCLivekitGetToken, error) {
	url, err := rtcPath(h.Client, h.Client.SpecVersions, h.Client.SpecVersions.Supports(msc.LiveKitStableFeature), msc.LiveKitEndpoint.Unstable, "rtc", "livekit", "get_token")
	if err != nil {
		return nil, err
	}
	var resp mautrix.RespRTCLivekitGetToken
	if _, err := h.Client.MakeRequest(ctx, http.MethodPost, url, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RTCLivekitDelegateDelayedLeave hands a scheduled leave to the homeserver (MSC4195).
func (h *HiClient) RTCLivekitDelegateDelayedLeave(ctx context.Context, req *mautrix.ReqRTCLivekitDelegateDelayedLeave) (*mautrix.RespRTCLivekitDelegateDelayedLeave, error) {
	url, err := rtcPath(h.Client, h.Client.SpecVersions, h.Client.SpecVersions.Supports(msc.LiveKitStableFeature), msc.LiveKitEndpoint.Unstable, "rtc", "livekit", "delegate_delayed_leave")
	if err != nil {
		return nil, err
	}
	if _, err := h.Client.MakeRequest(ctx, http.MethodPost, url, req, nil); err != nil {
		return nil, err
	}
	return &mautrix.RespRTCLivekitDelegateDelayedLeave{}, nil
}

// StickyQuery builds the sticky and delay parameters of the send endpoint. The
// spec has no delay parameter there, so only its unstable name is sent.
func StickyQuery(versions *mautrix.RespVersions, sticky, delay time.Duration) map[string]string {
	query := map[string]string{}
	if sticky > 0 {
		query[msc.StickyDuration.FormOn(versions)] = strconv.FormatInt(min(sticky, event.MaxStickyDuration).Milliseconds(), 10)
	}
	if delay > 0 {
		query[msc.DelayQuery.Unstable] = strconv.FormatInt(delay.Milliseconds(), 10)
	}
	return query
}

// SendStickyEvent sends a sticky event; with a delay it returns the delay ID.
func (h *HiClient) SendStickyEvent(ctx context.Context, roomID id.RoomID, evtType event.Type, content any, sticky, delay time.Duration) (id.EventID, error) {
	query := StickyQuery(h.Client.SpecVersions, sticky, delay)
	room, err := h.DB.Room.GetJoined(ctx, roomID)
	if err != nil {
		return "", fmt.Errorf("failed to get room metadata: %w", err)
	} else if room == nil {
		return "", fmt.Errorf("unknown room")
	}
	if room.EncryptionEvent != nil {
		if content, err = h.Encrypt(ctx, room, evtType, content); err != nil {
			return "", fmt.Errorf("failed to encrypt event: %w", err)
		}
		evtType = event.EventEncrypted
	}
	url := h.Client.BuildURLWithQuery(mautrix.ClientURLPath{"v3", "rooms", roomID, "send", evtType.String(), h.Client.TxnID()}, query)
	var resp mautrix.RespSendEvent
	if _, err := h.Client.MakeRequest(ctx, http.MethodPut, url, content, &resp); err != nil {
		return "", err
	}
	if resp.UnstableDelayID != "" {
		return id.EventID(resp.UnstableDelayID), nil
	}
	return resp.EventID, nil
}
