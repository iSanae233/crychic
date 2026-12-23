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
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"go.mau.fi/util/jsontime"
	"go.mau.fi/util/ptr"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/crypto"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/format"
	"maunium.net/go/mautrix/format/mdext"
	"maunium.net/go/mautrix/id"

	"crychic/internal/hicli/cmdspec"
	"crychic/internal/hicli/database"
	"crychic/internal/hicli/jsoncmd"
)

var baseExtensions = goldmark.WithExtensions(
	mdext.LongStrike,
	extension.Table,
	mdext.Spoiler,
	mdext.Math,
	mdext.CustomEmoji,
	extension.TaskList,
)

var (
	defaultNoHTML   = goldmark.New(baseExtensions, format.HTMLOptions, goldmark.WithExtensions(mdext.EscapeHTML))
	defaultWithHTML = goldmark.New(baseExtensions, format.HTMLOptions)
)

var htmlToMarkdownForInput = func() *format.HTMLParser {
	cp := *format.MarkdownHTMLParser
	return &cp
}()

func init() {
	htmlToMarkdownForInput.PillConverter = func(displayname, mxid, eventID string, ctx format.Context) string {
		switch {
		case len(mxid) == 0, mxid[0] == '@':
			return fmt.Sprintf("[%s](%s)", displayname, id.UserID(mxid).URI().MatrixToURL())
		case len(eventID) > 0:
			return fmt.Sprintf("[%s](%s)", displayname, id.RoomID(mxid).EventURI(id.EventID(eventID)).MatrixToURL())
		case mxid[0] == '!' && displayname == mxid:
			return fmt.Sprintf("[%s](%s)", displayname, id.RoomID(mxid).URI().MatrixToURL())
		case mxid[0] == '#':
			return fmt.Sprintf("[%s](%s)", displayname, id.RoomAlias(mxid).URI().MatrixToURL())
		default:
			return htmlToMarkdownForInput.LinkConverter(displayname, "https://matrix.to/#/"+url.PathEscape(mxid), ctx)
		}
	}
	htmlToMarkdownForInput.ImageConverter = func(src, alt, title, width, height string, isEmoji bool) string {
		if isEmoji {
			return fmt.Sprintf(`![%s](%s %q)`, alt, src, "Emoji: "+title)
		} else if title != "" {
			return fmt.Sprintf(`![%s](%s %q)`, alt, src, title)
		} else {
			return fmt.Sprintf(`![%s](%s)`, alt, src)
		}
	}
}

func (h *HiClient) getPerMessageProfilesForRoom(ctx context.Context, roomID id.RoomID) *event.PerMessageProfilesEventContent {
	profiles, ok := h.roomPerMessageProfiles.Get(roomID)
	if ok {
		return profiles
	}
	evt, err := h.DB.AccountData.GetRoom(ctx, h.Account.UserID, roomID, event.AccountDataPerMessageProfiles)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Stringer("room_id", roomID).Msg("Failed to get per-message profiles from room account data")
		return nil
	}
	if evt != nil {
		if err = json.Unmarshal(evt.Content, &profiles); err != nil {
			zerolog.Ctx(ctx).Err(err).Stringer("room_id", roomID).Msg("Failed to unmarshal per-message profiles from room account data")
		}
	}
	h.roomPerMessageProfiles.Set(roomID, profiles)
	return profiles
}

func (h *HiClient) getPerMessageProfiles(ctx context.Context) *event.PerMessageProfilesEventContent {
	profilesPtr := h.globalPerMessageProfiles.Load()
	if profilesPtr != nil {
		return *profilesPtr
	}
	evt, err := h.DB.AccountData.GetGlobal(ctx, h.Account.UserID, event.AccountDataPerMessageProfiles)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to get per-message profiles from account data")
		return nil
	}
	var profiles *event.PerMessageProfilesEventContent
	if evt != nil {
		if err = json.Unmarshal(evt.Content, &profiles); err != nil {
			zerolog.Ctx(ctx).Err(err).Msg("Failed to unmarshal per-message profiles from account data")
			return nil
		}
	}
	h.globalPerMessageProfiles.Store(&profiles)
	return profiles
}

func parseTextFormatCommand(text string) (event.MessageEventContent, bool) {
	if strings.HasPrefix(text, "/plain ") {
		text = strings.TrimPrefix(text, "/plain ")
		return format.TextToContent(text), true
	} else if strings.HasPrefix(text, "/html ") {
		text = strings.TrimPrefix(text, "/html ")
		html := strings.Replace(text, "\n", "<br>", -1)
		_, mentions := format.HTMLToMarkdownFull(nil, html)
		return event.MessageEventContent{
			MsgType:       event.MsgText,
			Body:          html,
			Format:        event.FormatHTML,
			FormattedBody: html,
			Mentions:      mentions,
		}, true
	} else if strings.HasPrefix(text, "/htmlmd ") {
		text = strings.TrimPrefix(text, "/htmlmd ")
		return format.RenderMarkdownCustom(text, defaultWithHTML), true
	}
	return event.MessageEventContent{}, false
}

const gomuksInputMime = "text/x-gomuks-input"

func inputTextToExtensible(text string) *event.ExtensibleTextContainer {
	content, ok := parseTextFormatCommand(text)
	if !ok {
		content = format.RenderMarkdownCustom(text, defaultNoHTML)
	}
	container := &event.ExtensibleTextContainer{Text: make([]event.ExtensibleText, 0, 3)}
	if content.FormattedBody != "" {
		container.Text = append(container.Text, event.ExtensibleText{
			Body:     content.FormattedBody,
			MimeType: "text/html",
		})
	}
	container.Text = append(container.Text, event.ExtensibleText{
		Body:     content.Body,
		MimeType: "text/plain",
	}, event.ExtensibleText{
		MimeType: gomuksInputMime,
		Body:     text,
	})
	return container
}

func (h *HiClient) SendMessage(
	ctx context.Context,
	roomID id.RoomID,
	base *event.MessageEventContent,
	extra map[string]any,
	text string,
	relatesTo *event.RelatesTo,
	mentions *event.Mentions,
	urlPreviews []*event.BeeperLinkPreview,
) (*database.Event, error) {
	return h.sendMessage(ctx, roomID, base, extra, text, relatesTo, mentions, urlPreviews, nil)
}

// SendMessageAndWait is SendMessage, but waits for the homeserver result
// instead of returning as soon as the local echo is stored.
func (h *HiClient) SendMessageAndWait(
	ctx context.Context,
	roomID id.RoomID,
	base *event.MessageEventContent,
	extra map[string]any,
	text string,
	relatesTo *event.RelatesTo,
	mentions *event.Mentions,
	urlPreviews []*event.BeeperLinkPreview,
) (*database.Event, error) {
	done := make(chan error, 1)
	evt, err := h.sendMessage(ctx, roomID, base, extra, text, relatesTo, mentions, urlPreviews, done)
	if err != nil {
		return nil, err
	}
	if evt == nil || evt.TransactionID == "" {
		return evt, nil
	}
	if err := <-done; err != nil {
		return evt, err
	}
	return evt, nil
}

// SendRawMessageAndWait sends content as an m.room.message event and waits
// for the homeserver result. Raw content is used when typed message content
// would drop fields such as media info or gallery itemtypes.
func (h *HiClient) SendRawMessageAndWait(
	ctx context.Context,
	roomID id.RoomID,
	content any,
) (*database.Event, error) {
	done := make(chan error, 1)
	evt, err := h.send(ctx, roomID, event.EventMessage, content, "", false, false, 0, done)
	if err != nil {
		return nil, err
	}
	if evt == nil || evt.TransactionID == "" {
		return evt, nil
	}
	if err := <-done; err != nil {
		return evt, err
	}
	return evt, nil
}

func (h *HiClient) sendMessage(
	ctx context.Context,
	roomID id.RoomID,
	base *event.MessageEventContent,
	extra map[string]any,
	text string,
	relatesTo *event.RelatesTo,
	mentions *event.Mentions,
	urlPreviews []*event.BeeperLinkPreview,
	done chan<- error,
) (*database.Event, error) {
	hasCommand := base != nil && base.MSC4391BotCommand != nil
	if hasCommand && mentions != nil && mentions.Has(cmdspec.FakeGomuksSender) && len(mentions.UserIDs) == 1 {
		return h.ProcessCommand(ctx, roomID, base.MSC4391BotCommand, base, relatesTo)
	}
	var unencrypted bool
	var ts int64
	var rawInputBody bool
	var perMessageProfile *event.BeeperPerMessageProfile
	globalPMPs := h.getPerMessageProfiles(ctx)
	roomPMPs := h.getPerMessageProfilesForRoom(ctx, roomID)
	msgType := event.MsgText
	origText := text
Loop:
	for {
		if perMessageProfile == nil {
			text, perMessageProfile = event.PickPerMessageProfile(globalPMPs, roomPMPs, text)
		}
		spaceIdx := strings.IndexByte(text, ' ')
		if spaceIdx < 2 {
			break
		}
		switch strings.ToLower(text[:spaceIdx]) {
		case "/timestamp":
			parts := strings.SplitN(text, " ", 3)
			if len(parts) != 3 {
				return nil, fmt.Errorf("missing parameters for /timestamp")
			}
			var err error
			ts, err = strconv.ParseInt(parts[1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("malformed timestamp: %w", err)
			}
			text = parts[2]
			continue
		case "/unencrypted":
			unencrypted = true
		case "/rawinputbody":
			rawInputBody = true
		case "/me":
			msgType = event.MsgEmote
		case "/notice":
			msgType = event.MsgNotice
		default:
			break Loop
		}
		text = text[spaceIdx+1:]
	}
	content, ok := parseTextFormatCommand(text)
	if !ok && text != "" {
		hasUnstructuredCommand := unencrypted || rawInputBody || ts != 0 || msgType != event.MsgText ||
			content.BeeperPerMessageProfile != nil
		if !hasCommand && strings.HasPrefix(text, "/") && !hasUnstructuredCommand {
			if strings.HasPrefix(text, "//") {
				text = text[1:]
			} else {
				return database.MakeFakeEvent(roomID, "Use two slashes to send a non-command message starting with a slash"), nil
			}
		}
		content = format.RenderMarkdownCustom(text, defaultNoHTML)
	}
	if rawInputBody {
		content.Body = text
	}
	content.MsgType = msgType
	if base != nil {
		if text != "" {
			base.Body = content.Body
			base.Format = content.Format
			base.FormattedBody = content.FormattedBody
			base.Mentions = content.Mentions
		}
		content = *base
		if text == "" && content.MsgType.IsText() && content.FormattedBody != "" && content.Body == "" {
			content.Body, _ = format.HTMLToMarkdownFull(htmlToMarkdownForInput, content.FormattedBody)
		}
	}
	if perMessageProfile != nil {
		content.BeeperPerMessageProfile = perMessageProfile
		content.AddPerMessageProfileFallback()
	}
	if content.Mentions == nil {
		content.Mentions = &event.Mentions{}
	}
	if mentions != nil {
		content.Mentions.Room = mentions.Room
		for _, userID := range mentions.UserIDs {
			if userID != h.Account.UserID {
				content.Mentions.Add(userID)
			}
		}
	}
	content.BeeperLinkPreviews = urlPreviews
	if relatesTo != nil {
		if relatesTo.Type == event.RelReplace {
			contentCopy := content
			content = event.MessageEventContent{
				Body:       "",
				MsgType:    contentCopy.MsgType,
				URL:        contentCopy.URL,
				GeoURI:     contentCopy.GeoURI,
				NewContent: &contentCopy,
				RelatesTo:  relatesTo,
			}
			if contentCopy.File != nil {
				content.URL = contentCopy.File.URL
			}
			if extra != nil {
				extra = map[string]any{
					"m.new_content": extra,
				}
			}
		} else {
			content.RelatesTo = relatesTo
		}
	}
	evtType := event.EventMessage
	if content.MsgType == "m.sticker" {
		content.MsgType = ""
		evtType = event.EventSticker
	}
	return h.send(ctx, roomID, evtType, &event.Content{Parsed: content, Raw: extra}, origText, unencrypted, false, ts, done)
}

func (h *HiClient) MarkRead(ctx context.Context, roomID id.RoomID, eventID id.EventID, receiptType event.ReceiptType, threadID string) error {
	room, err := h.DB.Room.GetJoined(ctx, roomID)
	if err != nil {
		return fmt.Errorf("failed to get room metadata: %w", err)
	} else if room == nil {
		return fmt.Errorf("unknown room")
	}
	if threadID != "" {
		return h.Client.SendReceipt(ctx, roomID, eventID, receiptType, map[string]string{
			"thread_id": threadID,
		})
	}
	content := &mautrix.ReqSetReadMarkers{
		FullyRead: eventID,
	}
	if receiptType == event.ReceiptTypeRead {
		content.Read = eventID
	} else if receiptType == event.ReceiptTypeReadPrivate {
		content.ReadPrivate = eventID
	} else {
		return fmt.Errorf("invalid receipt type: %v", receiptType)
	}
	err = h.Client.SetReadMarkers(ctx, roomID, content)
	if err != nil {
		return fmt.Errorf("failed to mark event as read: %w", err)
	}
	if ptr.Val(room.MarkedUnread) {
		err = h.Client.SetRoomAccountData(ctx, roomID, event.AccountDataMarkedUnread.Type, &event.MarkedUnreadEventContent{Unread: false})
		if err != nil {
			return fmt.Errorf("failed to mark room as read: %w", err)
		}
	}
	return nil
}

func (h *HiClient) SetTyping(ctx context.Context, roomID id.RoomID, timeout time.Duration) error {
	_, err := h.Client.UserTyping(ctx, roomID, timeout > 0, timeout)
	return err
}

func (h *HiClient) SetState(
	ctx context.Context,
	roomID id.RoomID,
	evtType event.Type,
	stateKey string,
	content any,
	extra ...mautrix.ReqSendEvent,
) (id.EventID, error) {
	room, err := h.DB.Room.GetJoined(ctx, roomID)
	if err != nil {
		return "", fmt.Errorf("failed to get room metadata: %w", err)
	} else if room == nil {
		return "", fmt.Errorf("unknown room")
	}
	resp, err := h.Client.SendStateEvent(ctx, room.ID, evtType, stateKey, content, extra...)
	if err != nil {
		return "", err
	}
	if resp.UnstableDelayID != "" {
		// Mildly hacky, but it's fine'
		return id.EventID(resp.UnstableDelayID), nil
	}
	return resp.EventID, nil
}

func (h *HiClient) Send(
	ctx context.Context,
	roomID id.RoomID,
	evtType event.Type,
	content any,
	disableEncryption bool,
	synchronous bool,
) (*database.Event, error) {
	return h.send(ctx, roomID, evtType, content, "", disableEncryption, synchronous, 0, nil)
}

func (h *HiClient) Resend(ctx context.Context, txnID string) (*database.Event, error) {
	h.sendCancelsLock.Lock()
	defer h.sendCancelsLock.Unlock()
	if _, inFlight := h.sendCancels[txnID]; inFlight {
		return nil, fmt.Errorf("event is already being sent")
	}
	dbEvt, err := h.DB.Event.GetByTransactionID(ctx, txnID)
	if err != nil {
		return nil, fmt.Errorf("failed to get event by transaction ID: %w", err)
	} else if dbEvt == nil {
		return nil, fmt.Errorf("unknown transaction ID")
	} else if dbEvt.ID != "" && !strings.HasPrefix(dbEvt.ID.String(), "~") {
		return nil, fmt.Errorf("event was already sent successfully")
	}
	room, err := h.DB.Room.GetJoined(ctx, dbEvt.RoomID)
	if err != nil {
		return nil, fmt.Errorf("failed to get room metadata: %w", err)
	} else if room == nil {
		return nil, fmt.Errorf("unknown room")
	}
	dbEvt.SendError = ""
	sendCtx := h.trackSendLocked(ctx, txnID)
	go h.actuallySend(sendCtx, room, ptr.Clone(dbEvt), event.Type{Type: dbEvt.Type, Class: event.MessageEventType}, false, false, nil)
	return dbEvt, nil
}

// ErrSendCanceled is the SendComplete error of a local echo that CancelSend
// deleted before it reached the homeserver.
var ErrSendCanceled = errors.New("send canceled")

// SendErrorAborted is the SendError of a send whose started request
// CancelSend aborted. The homeserver may still have received it.
const SendErrorAborted = "send aborted"

// SendErrorInterrupted is the SendError assigned on startup to local echoes
// whose send was interrupted when the previous process exited.
const SendErrorInterrupted = "send interrupted"

// errCancelRequested is the context cause CancelSend gives an in-flight send.
// The HTTP error of an aborted request wraps this cause, so it must differ
// from ErrSendCanceled or an aborted request would read as a deletion.
var errCancelRequested = errors.New(SendErrorAborted)

// CancelSend cancels an unsent local echo. A queued or encrypting send and a
// failed send are deleted and reported as a SendComplete with ErrSendCanceled.
// A send whose request has already started is aborted and fails normally
// instead, because the homeserver may have received it.
func (h *HiClient) CancelSend(ctx context.Context, txnID string) error {
	h.sendCancelsLock.Lock()
	if cancel, inFlight := h.sendCancels[txnID]; inFlight {
		cancel(errCancelRequested)
		h.sendCancelsLock.Unlock()
		return nil
	}
	dbEvt, err := h.DB.Event.GetByTransactionID(ctx, txnID)
	if err == nil && dbEvt != nil && !strings.HasPrefix(dbEvt.ID.String(), "~") {
		err = fmt.Errorf("event was already sent successfully")
	} else if err == nil && dbEvt != nil {
		err = h.DB.Event.DeleteUnsent(ctx, dbEvt.RowID)
	}
	h.sendCancelsLock.Unlock()
	if err != nil {
		return err
	} else if dbEvt == nil {
		return fmt.Errorf("unknown transaction ID")
	}
	h.sendEventLock.Lock()
	h.EventHandler(&jsoncmd.SendComplete{Event: dbEvt, Error: ErrSendCanceled})
	h.sendEventLock.Unlock()
	return nil
}

// trackSendLocked returns the context of a send that CancelSend can cancel.
// sendCancelsLock must be held.
func (h *HiClient) trackSendLocked(ctx context.Context, txnID string) context.Context {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	h.sendCancels[txnID] = cancel
	return ctx
}

func (h *HiClient) untrackSend(txnID string) {
	h.sendCancelsLock.Lock()
	cancel := h.sendCancels[txnID]
	delete(h.sendCancels, txnID)
	h.sendCancelsLock.Unlock()
	if cancel != nil {
		cancel(nil)
	}
}

func (h *HiClient) send(
	ctx context.Context,
	roomID id.RoomID,
	evtType event.Type,
	content any,
	overrideEditSource string,
	disableEncryption bool,
	synchronous bool,
	ts int64,
	done chan<- error,
) (*database.Event, error) {
	room, err := h.DB.Room.GetJoined(ctx, roomID)
	if err != nil {
		return nil, fmt.Errorf("failed to get room metadata: %w", err)
	} else if room == nil {
		return nil, fmt.Errorf("unknown room")
	}
	txnID := "hicli-" + h.Client.TxnID()
	dbEvt := &database.Event{
		RoomID:          room.ID,
		ID:              id.EventID(fmt.Sprintf("~%s", txnID)),
		Sender:          h.Account.UserID,
		Timestamp:       jsontime.UnixMilliNow(),
		Unsigned:        []byte("{}"),
		TransactionID:   txnID,
		DecryptionError: "",
		SendError:       "not sent",
		Reactions:       map[string]int{},
	}
	var overrideTimestamp bool
	if ts > 0 {
		dbEvt.Timestamp = jsontime.UMInt(ts)
		overrideTimestamp = true
	}
	if room.EncryptionEvent != nil && evtType != event.EventReaction && !disableEncryption {
		dbEvt.Type = event.EventEncrypted.Type
		dbEvt.DecryptedType = evtType.Type
		dbEvt.Decrypted, err = json.Marshal(content)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal event content: %w", err)
		}
		dbEvt.Content = jsontext.Value("{}")
		dbEvt.RelatesTo, dbEvt.RelationType = database.GetRelatesToFromBytes(dbEvt.Decrypted)
	} else {
		dbEvt.Type = evtType.Type
		dbEvt.Content, err = json.Marshal(content)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal event content: %w", err)
		}
		dbEvt.RelatesTo, dbEvt.RelationType = database.GetRelatesToFromBytes(dbEvt.Content)
	}
	var inlineImages []id.ContentURI
	mautrixEvt := dbEvt.AsRawMautrix()
	if mautrixEvt != nil {
		dbEvt.LocalContent, inlineImages = h.calculateLocalContent(ctx, dbEvt, mautrixEvt)
	}
	if overrideEditSource != "" && dbEvt.LocalContent != nil {
		dbEvt.LocalContent.EditSource = overrideEditSource
	}
	// Track the send before inserting it, so CancelSend never finds an
	// untracked row whose send is about to start.
	h.sendCancelsLock.Lock()
	sendCtx := h.trackSendLocked(ctx, txnID)
	h.sendCancelsLock.Unlock()
	_, err = h.DB.Event.Insert(ctx, dbEvt)
	if err != nil {
		h.untrackSend(txnID)
		return nil, fmt.Errorf("failed to insert event into database: %w", err)
	}
	if mautrixEvt != nil {
		h.cacheMedia(ctx, mautrixEvt, dbEvt.RowID)
	}
	for _, uri := range inlineImages {
		h.addMediaCache(ctx, dbEvt.RowID, uri.CUString(), nil, nil, "")
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		err := h.SetTyping(ctx, room.ID, 0)
		if err != nil {
			zerolog.Ctx(ctx).Err(err).Msg("Failed to stop typing while sending message")
		}
	}()
	if synchronous {
		h.actuallySend(sendCtx, room, dbEvt, evtType, true, overrideTimestamp, nil)
	} else {
		go h.actuallySend(sendCtx, room, ptr.Clone(dbEvt), evtType, false, overrideTimestamp, done)
	}
	return dbEvt, nil
}

// getSendLock returns the room's send semaphore. A channel instead of a mutex
// lets a canceled send leave the queue without waiting for its turn.
func (h *HiClient) getSendLock(roomID id.RoomID) chan struct{} {
	h.sendLockLock.Lock()
	defer h.sendLockLock.Unlock()
	l, ok := h.sendLock[roomID]
	if !ok {
		l = make(chan struct{}, 1)
		h.sendLock[roomID] = l
	}
	return l
}

func (h *HiClient) actuallySend(
	ctx context.Context,
	room *database.Room,
	dbEvt *database.Event,
	evtType event.Type,
	synchronous bool,
	overrideTimestamp bool,
	done chan<- error,
) {
	// Database writes must still land after CancelSend cancels ctx.
	dbCtx := context.WithoutCancel(ctx)
	var err error
	var requestStarted bool
	var release func()
	defer func() {
		if !requestStarted && errors.Is(context.Cause(ctx), errCancelRequested) {
			err = ErrSendCanceled
			if err2 := h.DB.Event.DeleteUnsent(dbCtx, dbEvt.RowID); err2 != nil {
				zerolog.Ctx(ctx).Err(err2).Msg("Failed to delete canceled event from database")
			}
		} else if dbEvt.SendError != "" {
			err2 := h.DB.Event.UpdateSendError(dbCtx, dbEvt.RowID, dbEvt.SendError)
			if err2 != nil {
				zerolog.Ctx(ctx).Err(err2).AnErr("send_error", err).
					Msg("Failed to update send error in database after sending failed")
			}
			// Sync can confirm the event although its request failed.
			sent, err2 := h.DB.Event.GetByRowID(dbCtx, dbEvt.RowID)
			if err2 != nil {
				zerolog.Ctx(ctx).Err(err2).Msg("Failed to check whether the event was sent after sending failed")
			} else if sent != nil && !strings.HasPrefix(sent.ID.String(), "~") {
				dbEvt.ID, dbEvt.Timestamp, dbEvt.SendError = sent.ID, sent.Timestamp, ""
				err = nil
			}
		}
		if !synchronous {
			// Untrack before delivering SendComplete so a CancelSend or Resend
			// triggered by the event never sees a stale in-flight entry, while
			// sendEventLock preserves SendComplete ordering against CancelSend.
			h.sendEventLock.Lock()
			h.untrackSend(dbEvt.TransactionID)
			h.EventHandler(&jsoncmd.SendComplete{
				Event: dbEvt,
				Error: err,
			})
			h.sendEventLock.Unlock()
		} else {
			h.untrackSend(dbEvt.TransactionID)
		}
		if release != nil {
			release()
		}
		if done != nil {
			done <- err
		}
	}()
	if !synchronous {
		l := h.getSendLock(room.ID)
		select {
		case l <- struct{}{}:
			release = func() { <-l }
		case <-ctx.Done():
			return
		}
	}
	var sendContent jsontext.Value
	if dbEvt.Decrypted != nil && len(dbEvt.Content) <= 2 {
		var encryptedContent *event.EncryptedEventContent
		encryptedContent, err = h.Encrypt(ctx, room, evtType, dbEvt.Decrypted)
		if err != nil {
			dbEvt.SendError = fmt.Sprintf("failed to encrypt: %v", err)
			zerolog.Ctx(ctx).Err(err).Msg("Failed to encrypt event")
			return
		}
		evtType = event.EventEncrypted
		dbEvt.MegolmSessionID = encryptedContent.SessionID
		dbEvt.Content, err = json.Marshal(encryptedContent)
		if err != nil {
			dbEvt.SendError = fmt.Sprintf("failed to marshal encrypted content: %v", err)
			zerolog.Ctx(ctx).Err(err).Msg("Failed to marshal encrypted content")
			return
		}
		sendContent = dbEvt.Content
		err = h.DB.Event.UpdateEncryptedContent(dbCtx, dbEvt)
		if err != nil {
			dbEvt.SendError = fmt.Sprintf("failed to save event after encryption: %v", err)
			zerolog.Ctx(ctx).Err(err).Msg("Failed to save event after encryption")
			return
		}
	} else {
		sendContent = dbEvt.Content
	}
	var resp *mautrix.RespSendEvent
	req := mautrix.ReqSendEvent{
		TransactionID: dbEvt.TransactionID,
		DontEncrypt:   true,
	}
	if overrideTimestamp {
		req.Timestamp = dbEvt.Timestamp.UnixMilli()
	}
	if ctx.Err() != nil {
		return
	}
	requestStarted = true
	resp, err = h.Client.SendMessageEvent(ctx, room.ID, evtType, sendContent, req)
	if err != nil {
		dbEvt.SendError = err.Error()
		if errors.Is(context.Cause(ctx), errCancelRequested) {
			dbEvt.SendError = SendErrorAborted
		}
		err = fmt.Errorf("failed to send event: %w", err)
		return
	}
	if resp == nil {
		dbEvt.SendError = "empty send event response"
		err = errors.New(dbEvt.SendError)
		return
	}
	dbEvt.ID = resp.EventID
	var rowID database.EventRowID
	rowID, err = h.DB.Event.UpdateID(dbCtx, dbEvt.RowID, dbEvt.ID)
	if err != nil {
		err = fmt.Errorf("failed to update event ID in database: %w", err)
		return
	}
	dbEvt.RowID, dbEvt.SendError = rowID, ""
}

func (h *HiClient) Encrypt(ctx context.Context, room *database.Room, evtType event.Type, content any) (encrypted *event.EncryptedEventContent, err error) {
	h.encryptLock.Lock()
	defer h.encryptLock.Unlock()
	h.refreshMembersBeforeEncrypt(ctx, room)
	encrypted, err = h.Crypto.EncryptMegolmEvent(ctx, room.ID, evtType, content)
	if errors.Is(err, crypto.ErrSessionExpired) || errors.Is(err, crypto.ErrNoGroupSession) || errors.Is(err, crypto.ErrSessionNotShared) {
		if err = h.shareGroupSession(ctx, room); err != nil {
			err = fmt.Errorf("failed to share group session: %w", err)
		} else if encrypted, err = h.Crypto.EncryptMegolmEvent(ctx, room.ID, evtType, content); err != nil {
			err = fmt.Errorf("failed to encrypt event after re-sharing group session: %w", err)
		}
	}
	return
}

func (h *HiClient) EnsureGroupSessionShared(ctx context.Context, roomID id.RoomID) error {
	h.encryptLock.Lock()
	defer h.encryptLock.Unlock()
	roomMeta, err := h.DB.Room.GetJoined(ctx, roomID)
	if err != nil {
		return fmt.Errorf("failed to get room metadata: %w", err)
	} else if roomMeta == nil {
		return fmt.Errorf("unknown room")
	}
	h.refreshMembersBeforeEncrypt(ctx, roomMeta)
	if session, err := h.CryptoStore.GetOutboundGroupSession(ctx, roomID); err != nil {
		return fmt.Errorf("failed to get previous outbound group session: %w", err)
	} else if session != nil && session.Shared && !session.Expired() {
		return nil
	}
	return h.shareGroupSession(ctx, roomMeta)
}

// refreshMembersBeforeEncrypt fetches a stale member list before the current
// outbound session is used again, so a leave hidden by a sync gap rotates it.
// A failed fetch does not stop the send: the room stays stale and the next
// send tries again.
func (h *HiClient) refreshMembersBeforeEncrypt(ctx context.Context, room *database.Room) {
	if !room.HasMemberList {
		// No session can have been shared yet; sharing loads the full list.
		return
	}
	if err := h.loadMembers(ctx, room); err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).
			Stringer("room_id", room.ID).
			Msg("Failed to refresh member list after a sync gap, using the stored one")
	}
}

func (h *HiClient) SendToDevice(ctx context.Context, evtType event.Type, content *mautrix.ReqSendToDevice, encrypt bool) (*mautrix.RespSendToDevice, error) {
	if encrypt {
		var err error
		content, err = h.Crypto.EncryptToDevices(ctx, evtType, content)
		if err != nil {
			return nil, fmt.Errorf("failed to encrypt: %w", err)
		}
		evtType = event.ToDeviceEncrypted
	}
	return h.Client.SendToDevice(ctx, evtType, content)
}

// loadMembers makes sure the stored member list is complete before keys are
// shared. The first call fetches the full list. After a sync gap marked it
// stale, it is fetched again and replaces stored entries that are older; a
// changed membership other than join may hide a join and a leave in the gap,
// so it drops the outbound session (spec v1.19, "Megolm session rotation").
// On failure the room stays stale and the next call tries again.
func (h *HiClient) loadMembers(ctx context.Context, room *database.Room) error {
	stale, err := h.DB.Room.IsMemberListStale(ctx, room.ID)
	if err != nil {
		return fmt.Errorf("failed to check if member list is stale: %w", err)
	}
	if room.HasMemberList && !stale {
		return nil
	}
	refresh := room.HasMemberList
	resp, err := h.Client.Members(ctx, room.ID)
	if err != nil {
		return fmt.Errorf("failed to get room member list: %w", err)
	}
	rotate := false
	err = h.DB.DoTxn(ctx, nil, func(ctx context.Context) error {
		entries := make([]*database.CurrentStateEntry, 0, len(resp.Chunk))
		for _, evt := range resp.Chunk {
			if evt.StateKey == nil {
				continue
			}
			evt.RoomID = room.ID
			membershipStr, _ := evt.Content.Raw["membership"].(string)
			membership := event.Membership(membershipStr)
			if refresh {
				existing, err := h.DB.CurrentState.Get(ctx, room.ID, event.StateMember, *evt.StateKey)
				if err != nil {
					return err
				} else if existing != nil && (existing.ID == evt.ID || existing.Timestamp.UnixMilli() > evt.Timestamp) {
					// Unchanged, or sync already stored something newer.
					continue
				}
			}
			dbEvt, err := h.processEvent(ctx, evt, nil, nil, true)
			if err != nil {
				return err
			}
			if !refresh {
				entries = append(entries, &database.CurrentStateEntry{
					EventType:  evt.Type,
					StateKey:   *evt.StateKey,
					EventRowID: dbEvt.RowID,
					Membership: membership,
				})
				continue
			}
			err = h.DB.CurrentState.Set(ctx, room.ID, event.StateMember, *evt.StateKey, dbEvt.RowID, membership)
			if err != nil {
				return err
			}
			if membership != event.MembershipJoin {
				zerolog.Ctx(ctx).Debug().
					Stringer("room_id", room.ID).
					Str("user_id", *evt.StateKey).
					Str("new_membership", string(membership)).
					Msg("Member list refetched after a sync gap shows a changed membership")
				rotate = true
			}
		}
		if len(entries) > 0 {
			if err := h.DB.CurrentState.AddMany(ctx, room.ID, false, entries); err != nil {
				return err
			}
		}
		if rotate && room.EncryptionEvent != nil {
			if err := h.CryptoStore.RemoveOutboundGroupSession(ctx, room.ID); err != nil {
				return fmt.Errorf("failed to invalidate outbound group session: %w", err)
			}
		}
		if err := h.DB.Room.ClearMemberListStale(ctx, room.ID); err != nil {
			return err
		}
		return h.DB.Room.Update(ctx, &database.Room{
			ID:            room.ID,
			HasMemberList: true,
		})
	})
	if err != nil {
		return fmt.Errorf("failed to process room member list: %w", err)
	}
	room.HasMemberList = true
	return nil
}

func (h *HiClient) shareGroupSession(ctx context.Context, room *database.Room) error {
	hadMemberList := room.HasMemberList
	err := h.loadMembers(ctx, room)
	if err != nil && !hadMemberList {
		return err
	} else if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).
			Stringer("room_id", room.ID).
			Msg("Failed to refresh member list after a sync gap, sharing with the stored one")
	}
	shareToInvited := h.shouldShareKeysToInvitedUsers(ctx, room.ID)
	var users []id.UserID
	if shareToInvited {
		users, err = h.ClientStore.GetRoomJoinedOrInvitedMembers(ctx, room.ID)
	} else {
		users, err = h.ClientStore.GetRoomJoinedMembers(ctx, room.ID)
	}
	if err != nil {
		return fmt.Errorf("failed to get room member list: %w", err)
	} else if err = h.Crypto.ShareGroupSession(ctx, room.ID, users); err != nil {
		return fmt.Errorf("failed to share group session: %w", err)
	}
	return nil
}

func (h *HiClient) shouldShareKeysToInvitedUsers(ctx context.Context, roomID id.RoomID) bool {
	historyVisibility, err := h.DB.CurrentState.Get(ctx, roomID, event.StateHistoryVisibility, "")
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to get history visibility event")
		return false
	} else if historyVisibility == nil {
		zerolog.Ctx(ctx).Warn().Msg("History visibility event not found")
		return false
	}
	mautrixEvt := historyVisibility.AsRawMautrix()
	if mautrixEvt == nil {
		return false
	}
	err = mautrixEvt.Content.ParseRaw(mautrixEvt.Type)
	if err != nil && !errors.Is(err, event.ErrContentAlreadyParsed) {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to parse history visibility event")
		return false
	}
	hv, ok := mautrixEvt.Content.Parsed.(*event.HistoryVisibilityEventContent)
	if !ok {
		zerolog.Ctx(ctx).Warn().Msg("Unexpected parsed content type for history visibility event")
		return false
	}
	return hv.HistoryVisibility == event.HistoryVisibilityInvited ||
		hv.HistoryVisibility == event.HistoryVisibilityShared ||
		hv.HistoryVisibility == event.HistoryVisibilityWorldReadable
}
