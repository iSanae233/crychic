// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package matrix

import (
	"context"
	"encoding/json/jsontext"

	"encoding/json/v2"
	"errors"
	"maps"
	"slices"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"crychic/internal/hicli"
	"crychic/internal/hicli/database"
	"crychic/internal/hicli/jsoncmd"
	"crychic/internal/matrix/rtcwire"
	"crychic/internal/state"
)

func (s *Service) handleEvent(raw any) {
	switch evt := raw.(type) {
	case *jsoncmd.ClientState:
		chain := s.trust.OwnTrustChain(context.Background(), evt.UserID)
		s.store.WithLock(func(st *state.Store) {
			st.Account.Initialized = evt.Initialized
			st.Account.LoggedIn = evt.IsLoggedIn
			verified := evt.IsVerified
			if !verified && !evt.VerificationState.StateChecked && evt.IsLoggedIn && s.client.Account != nil &&
				(s.client.Account.NextBatch != "" || s.client.HasLocalVerificationSecrets(context.Background())) {
				// Already-synced or locally-verified session: keep workspace mounted while startup verification check runs.
				verified = true
			}
			st.Account.Verified = verified
			st.Account.VerificationChecked = evt.VerificationState.StateChecked
			st.Account.HasCrossSigning = evt.VerificationState.HasCrossSigning
			st.Account.TrustChain = chain
			st.Account.HasSSSS = evt.VerificationState.HasSSSS
			st.Account.UserID = evt.UserID
			st.Account.IsGuest = evt.IsGuest
			st.Account.DeviceID = evt.DeviceID
			st.Account.HomeserverURL = evt.HomeserverURL
			if evt.Displayname != "" {
				st.Account.DisplayName = evt.Displayname
			} else if evt.UserID != "" {
				st.Account.DisplayName = string(evt.UserID)
			}
			st.Account.AvatarMXC = evt.AvatarURL
		})
		if evt.UserID != "" && (evt.Displayname != "" || evt.AvatarURL != "") {
			var upd userProfile
			if name := evt.Displayname; name != "" {
				upd.displayName = &name
			}
			if avatar := evt.AvatarURL; avatar != "" {
				upd.avatarMXC = &avatar
			}
			s.storeProfile(evt.UserID, upd)
		}
		s.notify()
		s.trust.SyncPollState()

	case *jsoncmd.SyncStatus:
		s.store.WithLock(func(st *state.Store) {
			st.Account.SyncStatus = syncStatus(evt.Type)
			st.Account.SyncError = evt.Error
			st.Account.SyncFailure = evt.Failure
		})
		s.notify()

	case *jsoncmd.SyncComplete:
		s.sticky.ApplySync(evt)
		addedInvites, removedInvites := s.applySyncComplete(evt)
		s.calls.AfterSync(s.log.WithContext(context.Background()), evt)
		s.notify()
		s.dispatchNotifications(evt, addedInvites, removedInvites)
		s.dispatchDeviceNotificationSettings(evt.AccountData)
		ctx := s.log.WithContext(context.Background())
		for _, td := range evt.ToDevice {
			if rtcwire.IsEncryptionKey(td.Type.Type) {
				s.calls.HandleKey(ctx, td)
				continue
			}
			if kind, ok := rtcwire.MeshKindOf(td.Type.Type); ok {
				s.calls.HandleMesh(ctx, td, kind)
				continue
			}
			s.trust.RouteToDevice(ctx, td.Sender, td.Type, td.Content)
		}
		// ClearState lists stored rooms with old events.
		if !evt.ClearState {
			for _, sr := range evt.Rooms {
				if sr != nil {
					s.trust.RouteRoomEvents(sr.Events)
				}
			}
		}

	case *jsoncmd.EventsDecrypted:
		roots := make(map[id.EventID]struct{})
		polls := make(map[id.RoomID]map[id.EventID]struct{})
		for _, dbEvt := range evt.Events {
			s.ingestDecryptedEvent(evt.RoomID, dbEvt)
			s.sticky.Decrypted(dbEvt)
			if root := threadRootOf(dbEvt); root != "" {
				roots[root] = struct{}{}
			}
			addPollTarget(polls, evt.RoomID, dbEvt)
		}
		s.refreshTouchedThreads(context.Background(), map[id.RoomID]map[id.EventID]struct{}{evt.RoomID: roots})
		s.refreshPollTargets(context.Background(), polls)
		s.calls.AfterDecrypt(context.Background(), evt.RoomID, evt.Events)
		s.notify()
		s.releaseDecryptedNotifications(evt.RoomID, evt.Events)
		s.trust.RouteRoomEvents(evt.Events)

	case *jsoncmd.Typing:
		var names []string
		selfID := s.selfUserID()
		for _, uid := range evt.UserIDs {
			if uid == selfID {
				continue
			}
			names = append(names, s.roomState.MemberName(evt.RoomID, uid))
		}
		s.store.WithLock(func(st *state.Store) {
			st.Typing[evt.RoomID] = names
		})
		s.notify()

	case *jsoncmd.SendComplete:
		if evt.Event != nil && errors.Is(evt.Error, hicli.ErrSendCanceled) {
			s.store.WithLock(func(st *state.Store) {
				st.RemoveLocalEchoLocked(evt.Event.RoomID, evt.Event.TransactionID)
			})
			s.notify()
		} else if evt.Event != nil {
			evCopy := *evt.Event
			if evt.Error != nil && (evCopy.SendError == "" || evCopy.SendError == "not sent") {
				evCopy.SendError = evt.Error.Error()
			}
			s.ingestSingleEvent(evCopy.RoomID, &evCopy)
			if pollID := pollTargetOf(&evCopy); pollID != "" {
				s.refreshPolls(context.Background(), evCopy.RoomID, []id.EventID{pollID})
			}
			s.notify()
		}
	}
}

// applySyncComplete applies a sync to the store. Its order matters: ignored
// users come before any message is converted, each room's state before its
// timeline, and the space list after every room.
func (s *Service) applySyncComplete(syncEvt *jsoncmd.SyncComplete) (addedInvites []state.Invite, removedInvites []id.RoomID) {
	if syncEvt == nil {
		return nil, nil
	}
	if syncEvt.ClearState {
		s.clearForSync()
	}

	_, packsChanged := syncEvt.AccountData[accountDataImagePackRooms]
	_, legacyPacksChanged := syncEvt.AccountData[accountDataEmoteRooms]
	if packsChanged || legacyPacksChanged || syncEvt.ClearState {
		// A fresh empty snapshot invalidates in-flight account-data writes.
		s.imagePackWatchConfirmed.Store(new(jsontext.Value))
	}
	packsChanged = packsChanged || legacyPacksChanged || syncEvt.ClearState || len(syncEvt.LeftRooms) > 0

	timelines := newSyncTimelines()
	readMarkers := make(map[id.RoomID]id.EventID)
	var unignored []id.UserID

	globalPreview, hasGlobalPreview := s.syncedMediaPreview("", syncEvt.AccountData)
	roomPreviews := make(map[id.RoomID]state.MediaPreviewConfig)
	decoders := make(map[id.RoomID]eventDecoder, len(syncEvt.Rooms))
	for roomID, sr := range syncEvt.Rooms {
		if sr != nil {
			decoders[roomID] = s.syncDecoder(sr)
			if cfg, ok := s.syncedMediaPreview(roomID, sr.AccountData); ok {
				roomPreviews[roomID] = cfg
			}
		}
	}
	activeRoom := s.ActiveRoom()
	var forgotten []id.RoomID
	var scheduled []state.ScheduledMessage
	s.store.WithLock(func(st *state.Store) {
		unignored = applyIgnoredUserListLocked(s, st, syncEvt.AccountData)
		scheduled = s.applyArchivedRoomsLocked(st, syncEvt.ArchivedRooms)
		applySpaceEdgesLocked(st, syncEvt.SpaceEdges)
		if len(syncEvt.LeftRooms) > 0 {
			var dropped []state.ScheduledMessage
			forgotten, dropped = s.dropLeftRoomsLocked(st, syncEvt)
			scheduled = append(scheduled, dropped...)
		}
		for roomID, sr := range syncEvt.Rooms {
			if sr == nil {
				continue
			}
			if sr.Meta != nil {
				delete(st.LeftRooms, roomID)
				previous := st.Rooms[roomID]
				current := s.convertRoom(sr.Meta, previous)
				if previous == nil || previous.Name != current.Name || previous.AvatarMXC != current.AvatarMXC {
					packsChanged = true
				}
				st.Rooms[roomID] = current
			}
			if len(sr.State[stateImagePack]) != 0 || len(sr.State[stateRoomEmotes]) != 0 {
				packsChanged = true
			}
			for _, evt := range sr.Events {
				if evt != nil && (evt.Type == stateImagePack.Type || evt.Type == stateRoomEmotes.Type) {
					packsChanged = true
					break
				}
			}
			enc := st.Rooms[roomID] != nil && st.Rooms[roomID].IsEncrypted
			members, membersChanged := s.roomState.ApplySync(roomID, sr, enc)
			// A gappy sync unloads the room, so older history can be paginated
			// again from the new gap.
			isLoaded := s.timeline.applySync(roomID, sr.Events, sr.Reset)
			timelines.collect(roomID, sr.Events)

			if membersChanged {
				st.Members[roomID] = members
				st.MembersRev[roomID]++
				if r, ok := st.Rooms[roomID]; ok && len(members) > 0 {
					r.MemberCount = len(members)
				}
				s.backfillTimelineProfilesLocked(st, roomID)
			}

			applyRoomTagsLocked(st, roomID, sr.AccountData)
			s.applySpaceOrderLocked(st, roomID, sr.AccountData)
			if cfg, ok := roomPreviews[roomID]; ok {
				s.mediaPreviews.setRoom(roomID, cfg)
			}
			applyMarkedUnreadLocked(st, roomID, sr.AccountData)
			if marker := fullyReadMarker(sr.AccountData); marker != "" {
				readMarkers[roomID] = marker
			}
			if s.client != nil {
				if rs := s.client.PushRules.Load(); rs != nil {
					if r, exists := st.Rooms[roomID]; exists {
						r.NotifyLevel = roomNotifyLevel(rs, roomID)
					}
				}
			}

			limit := maxInactiveTimelineMsgs
			if roomID == activeRoom || isLoaded {
				limit = maxActiveTimelineMsgs
			}
			s.applySyncTimelineLocked(st, roomID, sr, decoders[roomID], limit, timelines)
		}

		// A push rule change can move the level of rooms outside this batch.
		if _, ok := syncEvt.AccountData[event.AccountDataPushRules]; ok && s.client != nil {
			rs := s.client.PushRules.Load()
			for roomID, r := range st.Rooms {
				r.NotifyLevel = roomNotifyLevel(rs, roomID)
			}
		}

		applyInvitePermissionConfigLocked(st, syncEvt.AccountData)
		s.identity.ApplyLocked(st, syncEvt.AccountData)
		s.applyRecentEmojiLocked(st, syncEvt.AccountData)
		if hasGlobalPreview {
			st.Account.MediaPreview = globalPreview
		}
		s.trust.ApplyKeyBackupLocked(st, syncEvt.AccountData)
		addedInvites, removedInvites = applyInvitesLocked(st, syncEvt)
		st.RebuildSpacesLocked()
	})

	if len(syncEvt.LeftRooms) > 0 {
		s.presence.LeaveRooms(syncEvt.LeftRooms)
	}
	for _, rid := range forgotten {
		s.forgetRoomData(rid)
	}
	for _, msg := range scheduled {
		s.cancelLeftScheduled(msg)
	}
	if len(readMarkers) > 0 {
		s.adoptReadMarkers(readMarkers)
	}
	if len(unignored) > 0 {
		go s.revealUsers(context.Background(), unignored)
	}
	s.finishSyncTimelines(timelines, slices.Collect(maps.Keys(syncEvt.Rooms)))
	if packsChanged {
		s.imagePackDiscoveryRevision.Add(1)
	}
	return addedInvites, removedInvites
}

// clearForSync drops what is known of the rooms before a sync that sends all
// of it again, and loads what is only kept locally.
func (s *Service) clearForSync() {
	// ClearState reloads room state without carrying m.presence events under
	// sliding sync, so preserve known presence across the reset (logout clears
	// the store separately).
	var savedPresence map[id.UserID]state.PresenceState
	var savedStatuses map[id.UserID]string
	s.store.WithRLock(func(st *state.Store) {
		savedPresence = maps.Clone(st.Presence)
		savedStatuses = maps.Clone(st.StatusMessages)
	})
	s.clearMemoryCaches()
	if s.media != nil {
		s.media.Clear()
	}
	s.store.Clear()
	s.store.WithLock(func(st *state.Store) {
		maps.Copy(st.Presence, savedPresence)
		maps.Copy(st.StatusMessages, savedStatuses)
		st.Account.BlockInvites = false
		s.identity.Clear()
		s.setRecentEmojiSyncedLocked(st, nil)
		st.Account.MediaPreview = state.MediaPreviewConfig{}
		s.trust.ResetKeyBackupLocked(st)
		s.spaceOrders = nil
	})
	s.loadReadPositions(context.Background())
	s.loadRevealedMedia(context.Background())
	s.loadURLPreviews(context.Background())
	s.loadScheduledMessages(context.Background())
}

// applyArchivedRoomsLocked lists rooms the user left and returns the messages
// that were scheduled in them.
func (s *Service) applyArchivedRoomsLocked(st *state.Store, rooms []*database.Room) (scheduled []state.ScheduledMessage) {
	for _, r := range rooms {
		info := r.Leave
		left := &state.LeftRoom{
			Room:       *s.convertRoom(r, nil),
			Membership: info.Membership,
			Sender:     info.Sender,
			Reason:     info.Reason,
		}
		if info.Timestamp > 0 {
			left.LeftAt = time.UnixMilli(info.Timestamp)
		}
		st.LeftRooms[r.ID] = left
		scheduled = append(scheduled, st.Scheduled[r.ID]...)
		delete(st.Scheduled, r.ID)
	}
	return scheduled
}

func applySpaceEdgesLocked(st *state.Store, spaceEdges map[id.RoomID][]*database.SpaceEdge) {
	for spaceID, edges := range spaceEdges {
		children := make([]id.RoomID, 0, len(edges))
		orders := make(map[id.RoomID]string)
		for _, edge := range edges {
			if edge != nil && edge.ChildID != "" {
				children = append(children, edge.ChildID)
				if state.IsValidSpaceOrder(edge.Order) {
					orders[edge.ChildID] = edge.Order
				}
			}
		}
		st.SpaceEdges[spaceID] = children
		st.SpaceChildOrders[spaceID] = orders
	}
}

// dropLeftRoomsLocked removes the rooms syncEvt says were left. It returns those
// that are not kept as archived rooms, and the messages scheduled in them.
func (s *Service) dropLeftRoomsLocked(st *state.Store, syncEvt *jsoncmd.SyncComplete) (forgotten []id.RoomID, scheduled []state.ScheduledMessage) {
	archived := make(map[id.RoomID]bool, len(syncEvt.ArchivedRooms))
	for _, r := range syncEvt.ArchivedRooms {
		archived[r.ID] = true
	}
	s.timeline.leave(syncEvt.LeftRooms)
	s.roomState.Drop(syncEvt.LeftRooms)
	s.mediaPreviews.dropRooms(syncEvt.LeftRooms)
	for _, rid := range syncEvt.LeftRooms {
		delete(st.Rooms, rid)
		delete(st.SpaceEdges, rid)
		delete(st.SpaceChildOrders, rid)
		delete(st.SpaceHierarchy, rid)
		delete(st.Timelines, rid)
		delete(st.TimelineRev, rid)
		delete(st.FocusedTimelines, rid)
		delete(st.ThreadTimelines, rid)
		delete(st.Members, rid)
		delete(st.MembersRev, rid)
		delete(st.Typing, rid)
		delete(st.ReadReceipts, rid)
		if !archived[rid] {
			delete(st.LeftRooms, rid)
			delete(st.ReadPositions, rid)
			forgotten = append(forgotten, rid)
			scheduled = append(scheduled, st.Scheduled[rid]...)
			delete(st.Scheduled, rid)
		}
		st.DropThreadsLocked(rid)
		delete(s.spaceOrders, rid)
	}
	return forgotten, scheduled
}

func applyRoomTagsLocked(st *state.Store, roomID id.RoomID, accountData map[event.Type]*database.AccountData) {
	if tagData, ok := accountData[event.AccountDataRoomTags]; ok && tagData != nil {
		var tags event.TagEventContent
		if err := json.Unmarshal(tagData.Content, &tags); err == nil {
			if r, exists := st.Rooms[roomID]; exists {
				r.Tags = tags.Tags
			}
		}
	}
}

func applyMarkedUnreadLocked(st *state.Store, roomID id.RoomID, accountData map[event.Type]*database.AccountData) {
	if unreadData, ok := accountData[event.AccountDataMarkedUnread]; ok && unreadData != nil {
		var mu event.MarkedUnreadEventContent
		if err := json.Unmarshal(unreadData.Content, &mu); err == nil {
			if r, exists := st.Rooms[roomID]; exists {
				r.MarkedUnread = mu.Unread
			}
		}
	}
}

// fullyReadMarker returns the event of the room's m.fully_read marker, or ""
// when accountData has none.
func fullyReadMarker(accountData map[event.Type]*database.AccountData) id.EventID {
	fr := accountData[event.AccountDataFullyRead]
	if fr == nil {
		return ""
	}
	var c event.FullyReadEventContent
	if json.Unmarshal(fr.Content, &c) != nil {
		return ""
	}
	return c.EventID
}

func syncStatus(t jsoncmd.SyncStatusType) state.SyncStatus {
	switch t {
	case jsoncmd.SyncStatusOK:
		return state.SyncOK
	case jsoncmd.SyncStatusErroring:
		return state.SyncErroring
	case jsoncmd.SyncStatusFailed:
		return state.SyncFailed
	default:
		return state.SyncWaiting
	}
}
