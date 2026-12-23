// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package matrix

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"crychic/internal/hicli/database"
	"crychic/internal/matrix/roomstate"
	"crychic/internal/msc"
)

// MessageLink is a matrix.to permalink to eventID, sent by sender in
// roomID, routed through servers that can lead to the room. It is empty for
// a local echo, which has no event ID yet.
func (s *Service) MessageLink(roomID id.RoomID, eventID id.EventID, sender id.UserID) string {
	if roomID == "" || eventID == "" || strings.HasPrefix(string(eventID), "~") {
		return ""
	}
	return messageLink(roomID, eventID, roomstate.Via(s.selfUserID(), sender, s.roomMembersSnapshot(roomID)))
}

func messageLink(roomID id.RoomID, eventID id.EventID, via []string) string {
	return roomID.EventURI(eventID, via...).MatrixToURL()
}

// MessageSource holds inspectable metadata and pretty-printed event JSON for
// the Message Properties / View Source dialog.
type MessageSource struct {
	EventID        id.EventID
	RoomID         id.RoomID
	Sender         id.UserID
	SenderName     string
	KeySharedBy    id.UserID
	PrevSender     id.UserID
	PrevSenderName string
	EventType      string
	Timestamp      time.Time
	Encrypted      bool
	SessionID      id.SessionID
	DecryptedJSON  string
	OriginalJSON   string
	MatrixToLink   string
}

func decodeJSONForDisplay(raw []byte) any {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	return v
}

// GetMessageSource loads event metadata and pretty-printed JSON source for
// roomID/eventID from the local cache or database.
func (s *Service) GetMessageSource(ctx context.Context, roomID id.RoomID, eventID id.EventID) *MessageSource {
	if s == nil || roomID == "" || eventID == "" {
		return nil
	}
	ev := s.loadEvent(ctx, roomID, eventID)
	if ev == nil || (ev.StateKey == nil && s.ignored.has(ev.Sender)) {
		return nil
	}

	redacted := ev.RedactedBy != ""
	evType := ev.Type
	if !redacted && ev.DecryptedType != "" {
		evType = ev.DecryptedType
	}
	sessionID := ev.MegolmSessionID
	if redacted {
		sessionID = ""
	}
	src := &MessageSource{
		EventID:      ev.ID,
		RoomID:       ev.RoomID,
		Sender:       ev.Sender,
		SenderName:   s.roomState.MemberName(ev.RoomID, ev.Sender),
		EventType:    evType,
		Timestamp:    ev.Timestamp.Time,
		Encrypted:    ev.Type == event.EventEncrypted.Type,
		SessionID:    sessionID,
		MatrixToLink: s.MessageLink(ev.RoomID, ev.ID, ev.Sender),
	}

	// Build a clean full event envelope for OriginalJSON and (if encrypted) DecryptedJSON.
	origEnv := map[string]any{
		"event_id":         ev.ID,
		"room_id":          ev.RoomID,
		"sender":           ev.Sender,
		"type":             ev.Type,
		"origin_server_ts": ev.Timestamp.UnixMilli(),
	}
	if ev.StateKey != nil {
		origEnv["state_key"] = *ev.StateKey
		if !redacted {
			src.PrevSender = id.UserID(gjson.GetBytes(ev.Unsigned, "prev_sender").Str)
			if src.PrevSender != "" {
				src.PrevSenderName = s.roomState.MemberName(ev.RoomID, src.PrevSender)
			}
		}
	}
	if redacted {
		// Matrix redaction strips non-protected keys, stickiness, and any
		// decrypted payload, keeping only protected content keys and
		// unsigned.redacted_because.
		origEnv["content"] = redactedContentForDisplay(ev.Type, ev.Content)
		if unsigned := s.redactedUnsignedEnvelope(ev); unsigned != nil {
			origEnv["unsigned"] = unsigned
		}
	} else {
		content := ev.Content
		if !src.Encrypted {
			content = s.editedContentForDisplay(ev, evType, content)
		}
		origEnv["content"] = decodeJSONForDisplay(content)
		addStickyEnvelope(origEnv, ev)
		if len(ev.Unsigned) > 2 {
			origEnv["unsigned"] = decodeJSONForDisplay(ev.Unsigned)
		}
	}
	src.OriginalJSON = marshalPrettyJSON(origEnv)

	if !redacted && len(ev.Decrypted) > 0 {
		decEnv := map[string]any{
			"event_id":         ev.ID,
			"room_id":          ev.RoomID,
			"sender":           ev.Sender,
			"type":             evType,
			"origin_server_ts": ev.Timestamp.UnixMilli(),
			"content":          decodeJSONForDisplay(s.editedContentForDisplay(ev, evType, ev.Decrypted)),
		}
		// The sticky object sits outside the encrypted payload, so it is
		// part of the event either way.
		addStickyEnvelope(decEnv, ev)
		src.DecryptedJSON = marshalPrettyJSON(decEnv)
	}

	return src
}

// editedContentForDisplay is content with the latest edit's m.new_content
// applied, as the timeline shows it, or content when there is no usable edit.
func (s *Service) editedContentForDisplay(ev *database.Event, evType string, content jsontext.Value) jsontext.Value {
	if ev.LastEditRowID == 0 || (evType != event.EventMessage.Type && evType != event.EventSticker.Type) {
		return content
	}
	edit := s.lastEditOf(ev)
	if edit == nil || edit.RedactedBy != "" {
		return content
	}
	editRaw := edit.Content
	if len(edit.Decrypted) > 0 {
		editRaw = edit.Decrypted
	}
	var e struct {
		NewContent jsontext.Value `json:"m.new_content"`
	}
	var orig map[string]jsontext.Value
	if json.Unmarshal(editRaw, &e) != nil || len(e.NewContent) == 0 || json.Unmarshal(content, &orig) != nil {
		return content
	}
	edited, err := applyEdit(orig, e.NewContent)
	if err != nil {
		return content
	}
	out, err := marshalVerbatim(edited)
	if err != nil {
		return content
	}
	return out
}

var redactedContentAllowedKeys = map[string][]string{
	event.StateMember.Type:            {"membership", "join_authorised_via_users_server"},
	event.StateJoinRules.Type:         {"join_rule", "allow"},
	event.StatePowerLevels.Type:       {"ban", "events", "events_default", "invite", "kick", "redact", "state_default", "users", "users_default"},
	event.StateHistoryVisibility.Type: {"history_visibility"},
	event.EventRedaction.Type:         {"redacts"},
}

func redactedContentForDisplay(evtType string, raw []byte) any {
	if evtType == event.StateCreate.Type {
		if v := decodeJSONForDisplay(raw); v != nil {
			return v
		}
		return map[string]any{}
	}
	allowed, ok := redactedContentAllowedKeys[evtType]
	if !ok {
		return map[string]any{}
	}
	var src map[string]any
	if err := json.Unmarshal(raw, &src); err != nil || len(src) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any)
	for _, k := range allowed {
		if v, exists := src[k]; exists {
			out[k] = v
		}
	}
	if evtType == event.StateMember.Type {
		if tpi, ok := src["third_party_invite"].(map[string]any); ok {
			if signed, exists := tpi["signed"]; exists {
				out["third_party_invite"] = map[string]any{"signed": signed}
			}
		}
	}
	return out
}

func (s *Service) redactedUnsignedEnvelope(ev *database.Event) map[string]any {
	if len(ev.Unsigned) > 2 {
		var unsigned map[string]jsontext.Value
		if err := json.Unmarshal(ev.Unsigned, &unsigned); err == nil {
			if rb := bytes.TrimSpace(unsigned["redacted_because"]); len(rb) > 0 && string(rb) != "null" {
				return map[string]any{"redacted_because": decodeJSONForDisplay(rb)}
			}
		}
	}
	if redEv := s.redactionOf(ev); redEv != nil {
		because := map[string]any{
			"event_id":         redEv.ID,
			"room_id":          redEv.RoomID,
			"sender":           redEv.Sender,
			"type":             redEv.Type,
			"origin_server_ts": redEv.Timestamp.UnixMilli(),
			"content":          decodeJSONForDisplay(redEv.Content),
		}
		if redEv.StateKey != nil {
			because["state_key"] = *redEv.StateKey
		}
		return map[string]any{"redacted_because": because}
	}
	return nil
}

// addStickyEnvelope rebuilds the sticky object of an event sent sticky from its
// duration as the local database keeps it, capped at one hour. The database
// does not keep the object's name, so it follows that of the remaining time.
func addStickyEnvelope(env map[string]any, ev *database.Event) {
	if ev.StickyDuration.Duration <= 0 {
		return
	}
	key := msc.StickyObject.Unstable
	if gjson.GetBytes(ev.Unsigned, msc.StickyRemaining.Stable).Exists() {
		key = msc.StickyObject.Stable
	}
	env[key] = map[string]any{"duration_ms": ev.StickyDuration.Milliseconds()}
}
