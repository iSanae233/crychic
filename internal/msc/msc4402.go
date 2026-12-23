// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package msc

import "crychic/internal/spec"

var MSC4402 = register(Proposal{Number: 4402, Title: "Consistent redirects for .well-known-files", Status: Released, Spec: specV120}).amends(spec.ServerDiscoveryWellKnownURIs)
