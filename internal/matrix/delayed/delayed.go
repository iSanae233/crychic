// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package delayed speaks MSC4140 to the homeserver and nothing else: it knows
// the endpoints of each dialect, not what is scheduled or why.
package delayed

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"crychic/internal/hicli"
	"crychic/internal/matrix/mxerr"
	"crychic/internal/msc"
)

var (
	// ErrUnsupported means the homeserver cannot schedule events.
	ErrUnsupported = errors.New("this homeserver does not support sending messages later")
	// ErrDelayTooLarge means the delay is over the homeserver's limit.
	ErrDelayTooLarge = errors.New("this homeserver does not allow sending that far ahead")
	// ErrTooManyScheduled means the account already has as many scheduled
	// events as the homeserver allows.
	ErrTooManyScheduled = errors.New("too many messages are already scheduled")
	// ErrNotFound means the homeserver no longer knows the
	// delayed event: it was never scheduled by this account, or its record
	// has expired.
	ErrNotFound = errors.New("the scheduled message no longer exists")
	// ErrFinalised means the delayed event was already sent or
	// cancelled, so the action conflicts with what happened to it.
	ErrFinalised = errors.New("the scheduled message was already sent or cancelled")
)

var (
	mDelayTooLarge         = mautrix.RespError{ErrCode: msc.DelayTooLarge.Stable}
	mDelayTooLargeUnstable = mautrix.RespError{ErrCode: msc.DelayTooLarge.Unstable}
	// mMaxDelayExceeded is what servers on the pre-acceptance draft return.
	mMaxDelayExceeded = mautrix.RespError{ErrCode: "M_MAX_DELAY_EXCEEDED"}
)

// Outcome is what has become of a delayed event.
type Outcome uint8

const (
	// Scheduled is still waiting for its send time.
	Scheduled Outcome = iota
	// Sent was sent into the room.
	Sent
	// Cancelled was cancelled by a client.
	Cancelled
	// Failed was cancelled because sending it failed.
	Failed
)

// Status is a delayed event as the homeserver reports it.
type Status struct {
	Outcome Outcome
	// SendAt is when a scheduled event is due; zero when unknown.
	SendAt time.Time
	// EventID is the sent event's ID, when the server reports it.
	EventID id.EventID
	// Err is why sending failed, for Failed.
	Err error
}

// endpointPrefix is the path in front of the endpoints of api. The
// scheduling endpoint is under v3 and the others under v1 once stable.
func endpointPrefix(api API, scheduling bool) []any {
	switch {
	case api == Unstable:
		return []any{"unstable", msc.DelayedEventsEndpoint.Unstable}
	case scheduling:
		return []any{"v3"}
	default:
		return []any{"v1"}
	}
}

type respSchedule struct {
	DelayID id.DelayID `json:"delay_id"`
}

// scheduleBody is the body of the delayed_event endpoint, which takes the
// sticky duration here rather than in the query as the send endpoint does.
func scheduleBody(versions *mautrix.RespVersions, content any, delay, sticky time.Duration) map[string]any {
	body := map[string]any{"delay_ms": delay.Milliseconds(), "content": content}
	if sticky > 0 {
		body[msc.StickyDuration.FormOn(versions)] = min(sticky, event.MaxStickyDuration).Milliseconds()
	}
	return body
}

// Schedule asks the homeserver to send a message event of
// evtType with content into roomID after delay, and returns its delay ID.
// A positive sticky keeps the sent event sticky that long; txnID makes retries idempotent.
func Schedule(
	ctx context.Context,
	cli *mautrix.Client,
	api API,
	roomID id.RoomID,
	evtType event.Type,
	content any,
	delay, sticky time.Duration,
	txnID string,
) (id.DelayID, error) {
	if delay <= 0 {
		return "", ErrDelayTooLarge
	}
	// A 429 here usually means the scheduled-event limit, whose Retry-After
	// is the next scheduled send time; waiting that out would freeze the send.
	ctx = mautrix.WithMaxRetries(ctx, 0)
	var delayID id.DelayID
	var err error
	switch api {
	case Legacy:
		// mautrix's sender always sends MSC4354's parameter, so the query is built here.
		var resp mautrix.RespSendEvent
		url := cli.BuildURLWithQuery(mautrix.ClientURLPath{"v3", "rooms", roomID, "send", evtType.String(), txnID}, hicli.StickyQuery(cli.SpecVersions, sticky, delay))
		_, err = cli.MakeRequest(ctx, http.MethodPut, url, content, &resp)
		delayID = resp.UnstableDelayID
	case Unstable, Stable:
		path := append(endpointPrefix(api, true), "rooms", roomID, "delayed_event", evtType.String(), txnID)
		var resp respSchedule
		_, err = cli.MakeRequest(ctx, http.MethodPut, cli.BuildClientURL(path...), scheduleBody(cli.SpecVersions, content, delay, sticky), &resp)
		delayID = resp.DelayID
	default:
		return "", ErrUnsupported
	}
	if err != nil {
		return "", classifyError(err)
	}
	if delayID == "" {
		return "", errors.New("homeserver did not return a delay ID")
	}
	return delayID, nil
}

// Update sends, cancels or restarts a scheduled delayed event.
// Repeating an action that already happened succeeds, per MSC4140.
func Update(ctx context.Context, cli *mautrix.Client, api API, delayID id.DelayID, action event.DelayAction) error {
	if delayID == "" {
		return ErrNotFound
	}
	var err error
	switch api {
	case Legacy:
		_, err = cli.UpdateDelayedEvent(ctx, &mautrix.ReqUpdateDelayedEvent{DelayID: delayID, Action: action})
	case Unstable, Stable:
		path := append(endpointPrefix(api, false), "delayed_events", delayID, string(action))
		_, err = cli.MakeRequest(ctx, http.MethodPost, cli.BuildClientURL(path...), struct{}{}, nil)
	default:
		return ErrUnsupported
	}
	if err != nil {
		return classifyError(err)
	}
	return nil
}

type finalisedError struct {
	ErrCode string `json:"errcode"`
	Err     string `json:"error"`
}

type respLookup struct {
	DelayMS        int64 `json:"delay_ms"`
	DelayedSinceTS int64 `json:"delayed_since_ts"`
	Finalised      *struct {
		Error   *finalisedError `json:"error"`
		EventID id.EventID      `json:"event_id"`
	} `json:"finalised"`
}

// Lookup reports what has become of a delayed event.
func Lookup(ctx context.Context, cli *mautrix.Client, api API, delayID id.DelayID) (Status, error) {
	if delayID == "" {
		return Status{}, ErrNotFound
	}
	switch api {
	case Legacy:
		resp, err := cli.DelayedEvents(ctx, &mautrix.ReqDelayedEvents{DelayID: delayID})
		if err != nil {
			return Status{}, classifyError(err)
		}
		return legacyStatus(resp, delayID)
	case Unstable, Stable:
		path := append(endpointPrefix(api, false), "delayed_events", delayID)
		var resp respLookup
		if _, err := cli.MakeRequest(ctx, http.MethodGet, cli.BuildClientURL(path...), nil, &resp); err != nil {
			return Status{}, classifyError(err)
		}
		return resp.status(), nil
	default:
		return Status{}, ErrUnsupported
	}
}

func (r respLookup) status() Status {
	f := r.Finalised
	switch {
	case f == nil:
		var sendAt time.Time
		if r.DelayedSinceTS > 0 {
			sendAt = time.UnixMilli(r.DelayedSinceTS + r.DelayMS)
		}
		return Status{Outcome: Scheduled, SendAt: sendAt}
	case f.Error != nil:
		return Status{Outcome: Failed, Err: mautrix.RespError{ErrCode: f.Error.ErrCode, Err: f.Error.Err}}
	case f.EventID != "":
		return Status{Outcome: Sent, EventID: f.EventID}
	default:
		return Status{Outcome: Cancelled}
	}
}

func legacyStatus(resp *mautrix.RespDelayedEvents, delayID id.DelayID) (Status, error) {
	if resp == nil {
		return Status{}, ErrNotFound
	}
	for _, e := range resp.Scheduled {
		if e != nil && e.DelayID == delayID {
			var sendAt time.Time
			if since := e.RunningSince.UnixMilli(); since > 0 {
				sendAt = time.UnixMilli(since + e.Delay)
			}
			return Status{Outcome: Scheduled, SendAt: sendAt}, nil
		}
	}
	for _, f := range resp.Finalised {
		if f == nil || f.DelayedEvent == nil || f.DelayedEvent.DelayID != delayID {
			continue
		}
		switch {
		case f.Outcome == event.DelayOutcomeSend:
			return Status{Outcome: Sent, EventID: f.EventID}, nil
		case f.Reason == event.DelayReasonError:
			var e finalisedError
			if len(f.Error) > 0 {
				_ = json.Unmarshal(f.Error, &e)
			}
			return Status{Outcome: Failed, Err: mautrix.RespError{ErrCode: e.ErrCode, Err: e.Err}}, nil
		default:
			return Status{Outcome: Cancelled}, nil
		}
	}
	return Status{}, ErrNotFound
}

// classifyError maps MSC4140's error responses to sentinels the
// UI can explain, keeping the original error in the chain.
func classifyError(err error) error {
	var sentinel error
	switch {
	case errors.Is(err, mDelayTooLarge), errors.Is(err, mDelayTooLargeUnstable), errors.Is(err, mMaxDelayExceeded):
		sentinel = ErrDelayTooLarge
	case errors.Is(err, mautrix.MLimitExceeded):
		sentinel = ErrTooManyScheduled
	case errors.Is(err, mautrix.MNotFound):
		sentinel = ErrNotFound
	case mxerr.IsHTTPStatus(err, http.StatusConflict):
		sentinel = ErrFinalised
	case mxerr.IsEndpointUnsupported(err):
		sentinel = ErrUnsupported
	default:
		return err
	}
	return errors.Join(sentinel, err)
}
