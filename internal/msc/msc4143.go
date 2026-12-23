// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package msc

import (
	"maunium.net/go/mautrix"

	"crychic/internal/spec"
)

var MSC4143 = register(Proposal{Number: 4143, Title: "MatrixRTC – Real-time communication over Matrix", Status: Released, Spec: specV120}).amends(spec.MatrixRTCCoreFramework)

var (
	// RTCSlot is the room state event type that opens a room's call slot.
	RTCSlot = MSC4143.define(Name{RoomState: RoomStateAnyKey, Stable: "m.rtc.slot", Unstable: "org.matrix.msc4143.rtc.slot", Write: WriteStable})
	// RTCMember is the sticky event type of a call membership.
	RTCMember = MSC4143.define(Name{Stable: "m.rtc.member", Unstable: "org.matrix.msc4143.rtc.member", Write: WriteStable})
	// RTCPerMember is the slot encryption type that keys media per member.
	RTCPerMember = MSC4143.define(Name{Stable: "m.per_member", Unstable: "org.matrix.msc4143.per_member", Write: WriteStable})
	// RTCEncryptionKey is the to-device type that shares a member's media key.
	// compat(element-call): the unstable form is Element Call's, and is only read.
	RTCEncryptionKey = MSC4143.define(Name{Stable: "m.rtc.encryption_key", Unstable: "io.element.call.encryption_keys", Write: WriteStable})
	// RTCEndpoint is the unstable endpoint prefix.
	RTCEndpoint = MSC4143.define(Name{Unstable: "org.matrix.msc4143"})

	// MatrixRTCFeature is the /versions flag of the unstable endpoints.
	MatrixRTCFeature = MSC4143.adopt(mautrix.FeatureUnstableMatrixRTC)
	// MatrixRTCStableFeature is the /versions flag of the stable endpoints.
	MatrixRTCStableFeature = MSC4143.feature("org.matrix.msc4143.stable")
)
