// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package spec

// Change is an entry of a release's changelog.
type Change struct {
	// API is the changelog section, such as "Client-Server API".
	API      string
	Category string
	Text     string
	// PRs are the spec pull requests; the first identifies the change.
	PRs []int
	// MSCs are the proposals the entry names.
	MSCs []int
}

// TargetChanges lists Target's changelog entries for the APIs Crychic uses.
func TargetChanges() []Change { return targetChanges }

// ChangeKey identifies a change within a release's changelog.
type ChangeKey struct {
	API string
	PR  int
}

func (c Change) Key() ChangeKey { return ChangeKey{c.API, c.PRs[0]} }

// Disposition is how Crychic handles a change.
type Disposition uint8

const (
	// Implemented means Crychic does what the change says.
	Implemented Disposition = iota + 1
	// NotApplicable means the change asks nothing of a client.
	NotApplicable
	// Partial means Crychic does some of what the change says.
	Partial
	// Missing means Crychic does not follow the change yet.
	Missing
	// WontImplement means Crychic intentionally does not implement the feature.
	WontImplement
)

// Review is how Crychic handles one change.
type Review struct {
	Disposition Disposition
	// Ref backs the disposition: the commit, files or library that do the
	// work, why it does not apply, or what is missing.
	Ref string
}

func implemented(ref string) Review   { return Review{Implemented, ref} }
func notApplicable(why string) Review { return Review{NotApplicable, why} }
func partial(what string) Review      { return Review{Partial, what} }
func missing(what string) Review      { return Review{Missing, what} }
func wontImplement(why string) Review { return Review{WontImplement, why} }

// Reviewed returns how Crychic handles c.
func Reviewed(c Change) (Review, bool) {
	r, ok := reviews[c.Key()]
	return r, ok
}

const (
	clientServerAPI = "Client-Server API"
	serverServerAPI = "Server-Server API"
	roomVersionsAPI = "Room Versions"
	olmMegolmAPI    = "Olm & Megolm"
	appendicesAPI   = "Appendices"
)

// reviews covers every entry of targetChanges. Raising Target replaces it
// with the next release's.
var reviews = map[ChangeKey]Review{
	{clientServerAPI, 2404}: implemented("internal/hicli/login.go, internal/matrix/server_info.go"),
	{clientServerAPI, 2408}: notApplicable("Crychic only sends access tokens in the Authorization header"),
	{clientServerAPI, 2462}: implemented("internal/matrix/delayed/delayed.go, internal/matrix/delayed/support.go"),
	{clientServerAPI, 2480}: implemented("internal/hicli/rtc.go, internal/matrix/calls/membership.go, internal/matrix/calls/keys.go, internal/rtc/call.go"),
	{clientServerAPI, 2411}: implemented("internal/matrix/codec.go"),
	{clientServerAPI, 2427}: implemented("internal/matrix/message_source.go"),
	{clientServerAPI, 2440}: partial("internal/matrix/media_preview.go resolves the config and remembers revealed media; there is no control to hide a single item that is shown"),
	{clientServerAPI, 2451}: implemented("internal/matrix/capabilities.go"),
	{clientServerAPI, 2475}: implemented("internal/matrix/sticky/sticky.go, internal/matrix/sticky/send.go, internal/matrix/delayed/delayed.go"),
	{clientServerAPI, 2394}: implemented("mautrix crypto/decryptolm.go"),
	{clientServerAPI, 2407}: notApplicable("server behaviour"),
	{clientServerAPI, 2410}: implemented("internal/hicli/keybundle.go"),
	{clientServerAPI, 2413}: notApplicable("describes the format the spec already used"),
	{clientServerAPI, 2417}: notApplicable("rewording"),
	{clientServerAPI, 2418}: notApplicable("renames a definition"),
	{clientServerAPI, 2426}: notApplicable("adds links"),
	{clientServerAPI, 2428}: implemented("internal/matrix/uia/uia.go"),
	{clientServerAPI, 2432}: implemented("mautrix ErrOAuthInvalidGrant and the other OAuth errors"),
	{clientServerAPI, 2438}: notApplicable("changes no English or Chinese emoji name"),
	{clientServerAPI, 2454}: notApplicable("typos"),
	{clientServerAPI, 2455}: notApplicable("corrects the OpenAPI security scheme"),
	{clientServerAPI, 2457}: implemented("mautrix event.VerificationAcceptEventContent"),
	{clientServerAPI, 2459}: implemented("internal/matrix/policy_server.go"),
	{clientServerAPI, 2467}: implemented("internal/hicli/html.go, internal/matrix/text_format.go"),
	{clientServerAPI, 2469}: notApplicable("Crychic only pages relations backwards"),
	{clientServerAPI, 2472}: notApplicable("rewording"),
	{clientServerAPI, 2477}: notApplicable("server behaviour"),
	{clientServerAPI, 2485}: notApplicable("rewording"),
	{clientServerAPI, 2486}: notApplicable("fixes examples"),
	{clientServerAPI, 2494}: notApplicable("Crychic unbans through /unban"),

	{serverServerAPI, 2475}: notApplicable("server behaviour"),
	{serverServerAPI, 2426}: notApplicable("adds links"),
	{serverServerAPI, 2450}: notApplicable("server behaviour"),
	{serverServerAPI, 2452}: notApplicable("server behaviour"),

	{roomVersionsAPI, 2475}: notApplicable("server behaviour"),
	{roomVersionsAPI, 2448}: notApplicable("server behaviour"),

	{olmMegolmAPI, 2421}: notApplicable("typesetting"),

	{appendicesAPI, 2396}: implemented("internal/matrix/mentions.go, internal/matrix/message_source.go"),
	{appendicesAPI, 2454}: notApplicable("typos"),
}
