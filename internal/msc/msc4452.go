// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package msc

import "crychic/internal/spec"

var MSC4452 = register(Proposal{Number: 4452, Title: "Preview URL capabilities API", Status: Released, Spec: specV120}).amends(spec.ContentRepository, spec.CapabilitiesMPreviewUrlCapability)

// PreviewURLCapability says whether the server serves link previews.
var PreviewURLCapability = MSC4452.define(Name{Stable: "m.preview_url", Unstable: "io.element.msc4452.preview_url"})
