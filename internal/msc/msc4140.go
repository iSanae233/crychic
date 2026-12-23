// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package msc

import (
	"maunium.net/go/mautrix"

	"crychic/internal/spec"
)

var MSC4140 = register(Proposal{Number: 4140, Title: "Cancellable delayed events", Status: Released, Spec: specV120}).amends(spec.DelayedEvents).uses("UnstableDelay", "UnstableDelayID")

const delayedEventsPrefix = "org.matrix.msc4140"

var (
	// DelayedEventsCapability carries the account's delayed event limits.
	DelayedEventsCapability = MSC4140.define(Name{Stable: "m.delayed_events", Unstable: delayedEventsPrefix + ".delayed_events"})
	// DelayedEventsEndpoint is the unstable endpoint prefix.
	DelayedEventsEndpoint = MSC4140.define(Name{Unstable: delayedEventsPrefix})
	// DelayQuery is the send query parameter that delays an event.
	DelayQuery = MSC4140.define(Name{Unstable: delayedEventsPrefix + ".delay"})
	// DelayTooLarge is the error code for a delay beyond the server's limit.
	DelayTooLarge = MSC4140.define(Name{Stable: "M_DELAY_TOO_LARGE", Unstable: "ORG.MATRIX.MSC4140_DELAY_TOO_LARGE"})

	// DelayedEventsFeature is the /versions flag of the unstable endpoints.
	// Servers on the draft before acceptance advertise it with no capability,
	// so it never stands for a spec release.
	DelayedEventsFeature = mautrix.UnstableFeature{UnstableFlag: delayedEventsPrefix}
	// DelayedEventsStableFeature is the /versions flag of the stable endpoints.
	DelayedEventsStableFeature = MSC4140.feature(delayedEventsPrefix + ".stable")
)
