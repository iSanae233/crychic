// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package msc

import "crychic/internal/spec"

var MSC4278 = register(Proposal{Number: 4278, Title: "Media preview controls", Status: Released, Spec: specV120}).amends(spec.MediaPreviewConfiguration)

// Element still reads the unstable account data type.
// compat(element)
var MediaPreviewConfig = MSC4278.define(Name{Stable: "m.media_preview_config", Unstable: "io.element.msc4278.media_preview_config", Write: WriteBoth})
