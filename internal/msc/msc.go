// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package msc names the Matrix spec proposals (MSCs) Crychic implements, the
// other implementations whose extensions it uses, and the identifiers they
// define. Each identifier's stable and unstable forms are declared here once,
// in the file of its proposal or vendor, so code elsewhere never spells a
// namespaced name.
package msc

import (
	"cmp"
	"slices"
	"strconv"

	"maunium.net/go/mautrix"

	"crychic/internal/spec"
)

// mautrix has no constant for this release yet.
var specV120 = mautrix.MustParseSpecVersion("v1.20")

// Status is how far a proposal has come.
type Status uint8

const (
	// Open is under review.
	Open Status = iota
	// Accepted passed review but is not written into the spec yet.
	Accepted
	// Unreleased is in the spec but in no release yet.
	Unreleased
	// Released is in the spec release Proposal.Spec.
	Released
	// Abandoned was closed without acceptance; servers may still serve it.
	Abandoned
)

// Proposal is an MSC Crychic implements.
type Proposal struct {
	Number int
	Title  string
	Status Status
	// Spec is the first spec release with the proposal, set when Released.
	Spec mautrix.SpecVersion

	amended  []*spec.Section
	names    []Name
	features []mautrix.UnstableFeature
	mautrix  []string
}

func (p *Proposal) String() string { return "MSC" + strconv.Itoa(p.Number) }

var proposals []*Proposal

func register(p Proposal) *Proposal {
	proposals = append(proposals, &p)
	return &p
}

// All lists the proposals Crychic implements, by number.
func All() []*Proposal {
	out := slices.Clone(proposals)
	slices.SortFunc(out, func(a, b *Proposal) int { return cmp.Compare(a.Number, b.Number) })
	return out
}

// amends records the spec sections p changes or adds to.
func (p *Proposal) amends(sections ...*spec.Section) *Proposal {
	p.amended = append(p.amended, sections...)
	return p
}

// define declares n as one of p's names.
func (p *Proposal) define(n Name) Name {
	n.MSC = p
	p.names = append(p.names, n)
	return n
}

// feature is p's /versions flag. A homeserver also supports p once it
// advertises the spec release that contains p.
func (p *Proposal) feature(flag string) mautrix.UnstableFeature {
	f := mautrix.UnstableFeature{UnstableFlag: flag, SpecVersion: p.Spec}
	p.features = append(p.features, f)
	return f
}

// Vendor is an implementation whose own extensions, defined by no MSC,
// Crychic reads or writes.
type Vendor struct {
	names []Name
	Name  string
	// Tracker is the vendor's issue tracker, as owner/repo.
	Tracker string

	mautrix []string
}

var vendors []*Vendor

func vendor(name, tracker string) *Vendor {
	v := &Vendor{Name: name, Tracker: tracker}
	vendors = append(vendors, v)
	return v
}

// uses records the mautrix identifiers that implement v's extensions.
func (v *Vendor) uses(names ...string) *Vendor {
	v.mautrix = append(v.mautrix, names...)
	return v
}

// define declares n as one of v's extensions. Extensions have only an
// unstable form.
func (v *Vendor) define(n Name) Name {
	n.Vendor = v
	v.names = append(v.names, n)
	return n
}

// uses records the mautrix identifiers, such as event.StateMSC4391BotCommand
// or a content field like MSC4293RedactEvents, that implement p.
func (p *Proposal) uses(names ...string) *Proposal {
	p.mautrix = append(p.mautrix, names...)
	return p
}

// adopt declares f, a /versions flag mautrix already names, as p's.
func (p *Proposal) adopt(f mautrix.UnstableFeature) mautrix.UnstableFeature {
	p.features = append(p.features, f)
	return f
}

// Write is which forms of a Name Crychic writes.
type Write uint8

const (
	// WriteNone leaves the form to the feature: the name is only read, or a
	// reply mirrors the form of the event it answers.
	WriteNone Write = iota
	WriteUnstable
	WriteStable
	WriteBoth
)

// RoomState describes whether a Name is a room state event type and its
// state_key shape, so sliding sync can subscribe to every MSC room state
// Crychic reads without maintaining a separate list by hand.
type RoomState uint8

const (
	RoomStateNone RoomState = iota
	RoomStateEmptyKey
	RoomStateAnyKey
)

func RoomStates() []Name {
	var states []Name
	collect := func(names []Name) {
		for _, n := range names {
			if n.RoomState != RoomStateNone {
				states = append(states, n)
			}
		}
	}
	for _, p := range All() {
		collect(p.names)
	}
	ordered := slices.Clone(vendors)
	slices.SortFunc(ordered, func(a, b *Vendor) int { return cmp.Compare(a.Name, b.Name) })
	for _, v := range ordered {
		collect(v.names)
	}
	return states
}

// Name is an identifier a proposal or vendor defines, such as an event type,
// a content, unsigned, capability or profile field key, an error code or an
// endpoint prefix. Either form is empty when its origin defines none. Exactly
// one of MSC and Vendor is set.
type Name struct {
	RoomState RoomState
	MSC       *Proposal
	Vendor    *Vendor
	Stable    string
	Unstable  string
	Write     Write
	// Keep is a compat ref, like those of compat(...) comments, for keeping
	// the unstable form once the proposal is at or below spec.Floor, because
	// other implementations still use it.
	Keep string
}

// Section is the spec section that defines n's stable form: the first of
// the sections its proposal amends whose top-level section names it in
// spec.Target, since a module's definitions often sit outside the
// subsection a change is about. It is nil for a vendor name and until the
// proposal is in spec.Target.
func (n Name) Section() *spec.Section {
	if n.MSC == nil || n.Stable == "" || n.MSC.Status != Released || n.MSC.Spec.GreaterThan(spec.Target) {
		return nil
	}
	for _, s := range n.MSC.amended {
		root := s
		for root.Parent != nil {
			root = root.Parent
		}
		if root.Names(n.Stable) {
			return s
		}
	}
	return nil
}

// Reads lists the forms to read, in order of precedence: the stable form
// first, as it is what the spec settles on.
func (n Name) Reads() []string {
	return nonEmpty(n.Stable, n.Unstable)
}

// Writes lists the forms Crychic writes.
func (n Name) Writes() []string {
	switch n.Write {
	case WriteUnstable:
		return nonEmpty(n.Unstable)
	case WriteStable:
		return nonEmpty(n.Stable)
	case WriteBoth:
		return nonEmpty(n.Stable, n.Unstable)
	default:
		return nil
	}
}

// ReadForm is the form to read first: the stable form when the Name has one.
func (n Name) ReadForm() string {
	for _, form := range n.Reads() {
		return form
	}
	return ""
}

// WriteForm is the form to write: the stable form when Crychic writes both.
// It is empty for a Name Crychic only reads.
func (n Name) WriteForm() string {
	for _, form := range n.Writes() {
		return form
	}
	return ""
}

// FormOn is the form a homeserver with versions understands: the stable one
// once it advertises the spec release that contains the proposal.
func (n Name) FormOn(versions *mautrix.RespVersions) string {
	if n.MSC != nil && n.MSC.Status == Released && versions.ContainsGreaterOrEqual(n.MSC.Spec) {
		return n.Stable
	}
	return n.Unstable
}

// Preferred is the form to create a value under when none exists yet: the
// first form Crychic writes, or the first it reads for a name it only reads.
func (n Name) Preferred() string {
	if form := n.WriteForm(); form != "" {
		return form
	}
	return n.ReadForm()
}

func nonEmpty(forms ...string) []string {
	out := forms[:0:0]
	for _, f := range forms {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}
