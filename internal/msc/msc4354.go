// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package msc

import "crychic/internal/spec"

var MSC4354 = register(Proposal{Number: 4354, Title: "Sticky Events", Status: Released, Spec: specV120}).amends(spec.StickyEvents)

var (
	// StickyObject is the event key of the sticky object.
	StickyObject = MSC4354.define(Name{Stable: "sticky", Unstable: "msc4354_sticky"})
	// StickyKey is the content key that groups sticky events into a map.
	StickyKey = MSC4354.define(Name{Stable: "sticky_key", Unstable: "msc4354_sticky_key", Write: WriteStable})
	// StickyRemaining is the unsigned key of how long, in milliseconds, the
	// homeserver still counts an event as sticky.
	StickyRemaining = MSC4354.define(Name{Stable: "sticky_duration_remaining_ms", Unstable: "msc4354_sticky_duration_ttl_ms"})

	// StickyDuration is the send query parameter, and the delayed event body
	// key, that makes an event sticky.
	StickyDuration = MSC4354.define(Name{Stable: "sticky_duration_ms", Unstable: "org.matrix.msc4354.sticky_duration_ms"})

	// StickyEventsFeature is the /versions flag of sticky events.
	StickyEventsFeature = MSC4354.feature("org.matrix.msc4354")
)
