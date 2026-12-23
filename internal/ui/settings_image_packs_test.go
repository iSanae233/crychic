// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package ui

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"crychic/internal/locales"
	"crychic/internal/matrix"
	"crychic/internal/state"
)

func TestStickersAndPersonalCollectionSettings(t *testing.T) {
	for _, width := range []int{390, 1100} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			app, _, driver := newInviteTestApp(t, width, 740, nil)
			app.openSettingsTab("stickers")
			driver.Settle()
			driver.Find("text:Subscribed")
			driver.Find("text:No subscribed packs yet.")
			if driver.Exists("id:personal-sticker-list") {
				t.Fatal("personal list already mounted on subscribed tab")
			}
			driver.Find("text:Find packs in Discover or subscribe from a sticker message.")
			driver.Press(`role:radio "Discover"`)
			driver.Settle()
			driver.Find("text:No packs to discover")
			driver.Find("label:Search packs")
			driver.Press("text:Personal")
			driver.Settle()
			driver.Find("text:No saved items yet.")
			driver.Press(`role:radio "Subscribed"`)
			driver.Settle()
			driver.Find("text:No subscribed packs yet.")
		})
	}
}

func TestPersonalStickerCollectionSearchAndRemove(t *testing.T) {
	app := &App{}
	var items *core.Signal[[]state.CustomEmoji]
	var initial []state.CustomEmoji
	for i := range 1200 {
		initial = append(initial, state.CustomEmoji{Shortcode: fmt.Sprintf("cat_%04d", i), Body: fmt.Sprintf("Cat %04d", i)})
	}
	initial[1199].Body = "Waving cat"
	driver := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		items = core.NewSignalFunc(cx, initial, slices.Equal)
		return app.imagePackItemsView(cx, "personal-sticker-list", func() string { return locales.ImagePackPersonalEmpty(cx) }, items.Get, func(item state.CustomEmoji, done func(error)) {
			items.Set(slices.DeleteFunc(slices.Clone(items.Get()), func(current state.CustomEmoji) bool { return item.Shortcode == current.Shortcode }))
			done(nil)
		})
	}, nsgotest.Size(390, 520))
	driver.Settle()
	driver.Find("text::cat_0000:")
	driver.Type("label:Search stickers", "waving")
	driver.Settle()
	driver.Find("text::cat_1199:")
	driver.RightClick("text::cat_1199:")
	driver.Settle()
	driver.Press("label:Remove cat_1199")
	driver.Settle()
	driver.Find("text:No matching stickers")
	if len(items.Get()) != 1199 {
		t.Fatal("remove did not update collection")
	}
	driver.Press("label:Clear filter")
	driver.Settle()
	driver.Type("label:Search stickers", ":cat_0760:")
	driver.Settle()
	driver.Find("label:Cat 0760 (:cat_0760:)")
}

func TestSubscribedPackRowClickAndHideIsolation(t *testing.T) {
	a, _, _ := newInviteTestApp(t, 600, 300, nil)
	opened := 0
	pack := matrix.ImagePackSubscription{
		RoomID:    "!cats:example.org",
		StateKey:  "cats",
		Name:      "Cats",
		RoomName:  "Cat Room",
		Count:     3,
		Available: true,
	}
	driver := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		a.rev = core.NewSignal[uint64](cx, 0)
		return a.adwBoxedList(cx, a.subscribedPackRow(cx, pack, func() { opened++ }))
	}, nsgotest.Size(600, 300))
	driver.Settle()
	driver.Press("label:Hide from picker")
	driver.Settle()
	if opened != 0 {
		t.Fatalf("pressing Hide button also opened pack preview (%d)", opened)
	}
	if !isStickerPackHidden(a.accountPrefs().Get().HiddenStickerPacks, pack.RoomID, pack.StateKey) {
		t.Fatal("pack was not hidden")
	}
	driver.Press("text:Cats")
	driver.Settle()
	if opened != 1 {
		t.Fatalf("pressing pack row did not open pack preview (%d)", opened)
	}
}

func TestPersonalCollectionAddImageFromFileAndErrorFormatting(t *testing.T) {
	gifData, err := base64.StdEncoding.DecodeString("R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7")
	if err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(t.TempDir(), "🥺")
	if err := os.WriteFile(imgPath, gifData, 0o600); err != nil {
		t.Fatal(err)
	}

	a, st, driver := newInviteTestApp(t, 1100, 740, nil)
	a.matrix = matrix.NewLocalService(st)
	t.Cleanup(func() { a.matrix = nil })

	driver.PickFiles = func(nsgotest.FilePick) []core.File {
		return []core.File{{Path: imgPath, Name: "🥺", Temporary: true}}
	}

	a.openSettingsTab("stickers")
	driver.Settle()
	driver.Press("text:Personal")
	driver.Settle()
	driver.Press("text:Add Image")
	driver.Settle()

	target := a.saveEmojiTarget.Get()
	// The name has no character a shortcode allows, so it only fills the description.
	if target == nil || target.LocalPath != imgPath || target.SuggestedShortcode != "" || target.Body != "🥺" || !target.SelectableUsage || !target.IsSticker {
		t.Fatalf("unexpected saveEmojiTarget: %+v", target)
	}
	rule := "Shortcodes can use only the letters A to Z, digits, hyphens, and underscores, up to 100 characters."
	driver.Type(`role:dialog "Save to Personal Pack" >> role:textbox >> nth=0`, "可爱")
	driver.Settle()
	driver.Find(`role:dialog "Save to Personal Pack" >> text:"` + rule + `"`)
	driver.Clear(`role:dialog "Save to Personal Pack" >> role:textbox >> nth=0`)
	driver.Type(`role:dialog "Save to Personal Pack" >> role:textbox >> nth=0`, "cute")
	driver.Settle()
	if got := driver.QueryMounted(`role:dialog "Save to Personal Pack" >> text:"` + rule + `"`); len(got) != 0 {
		t.Fatal("the shortcode rule should go once the shortcode is valid")
	}
	driver.Find(`role:dialog "Save to Personal Pack" >> text:"Sticker"`)
	driver.Find(`role:dialog "Save to Personal Pack" >> text:"Custom Emoji"`)
	driver.Find(`role:dialog "Save to Personal Pack" >> text:"Both"`)
	driver.Press(`role:dialog "Save to Personal Pack" >> text:"Both"`)
	driver.Settle()
	driver.Press(`role:dialog "Save to Personal Pack" >> text:"Cancel"`)
	driver.Settle()

	if _, err := os.Stat(imgPath); !os.IsNotExist(err) {
		t.Fatalf("expected temporary picked file to be cleaned up on dialog close, stat err=%v", err)
	}

	for _, lang := range []string{"en", "zh-Hans"} {
		msgs := locales.In(lang)
		if got := formatMatrixError(msgs, matrix.ErrImagePackShortcodeInvalid); got != msgs.ImagePackShortcodeInvalid() || got == msgs.ImagePackInvalid() {
			t.Fatalf("%s shortcode error format = %q, want %q", lang, got, msgs.ImagePackShortcodeInvalid())
		}
		if got := formatMatrixError(msgs, &matrix.InvalidShortcodeError{Shortcode: "可爱"}); got != msgs.ImagePackImportShortcodeInvalid("可爱") {
			t.Fatalf("%s import shortcode error format = %q", lang, got)
		}
		if got := formatMatrixError(msgs, matrix.ErrImagePackNotImage); got != msgs.ImagePackNotImage() {
			t.Fatalf("%s not-image error format = %q, want %q", lang, got, msgs.ImagePackNotImage())
		}
	}
}

func TestFilterDiscoveredPacks(t *testing.T) {
	packs := []matrix.DiscoverableImagePack{
		{ImagePackSubscription: matrix.ImagePackSubscription{Name: "Cats", RoomName: "Art"}},
		{ImagePackSubscription: matrix.ImagePackSubscription{Name: "Dogs", RoomName: "Cat Lovers"}, Watched: true},
		{ImagePackSubscription: matrix.ImagePackSubscription{Name: "Birds", RoomName: "Nature"}},
	}
	for _, tc := range []struct {
		query string
		count int
	}{
		{"", 3}, {"  CAT  ", 2}, {"nature", 1}, {"nothing", 0},
	} {
		if got := filterDiscoveredPacks(packs, tc.query); len(got) != tc.count {
			t.Errorf("filter %q: %+v", tc.query, got)
		}
	}
}

func TestDiscoveredPackPendingShared(t *testing.T) {
	a, _, _ := newInviteTestApp(t, 600, 300, nil)
	first, second := &settingsState{app: a}, &settingsState{app: a}
	pack := matrix.ImagePackSubscription{RoomID: "!cats:example.org", StateKey: "cats"}
	key := imagePackPendingKey{a.matrix, pack.RoomID, pack.StateKey}
	a.imagePackSubscriptionsPending.Set(key, true)
	if !first.discoveredPackBusy(pack) || !second.discoveredPackBusy(pack) {
		t.Fatal("pending subscription not shared across settings views")
	}
	if second.discoveredPackBusy(matrix.ImagePackSubscription{RoomID: pack.RoomID, StateKey: "other"}) {
		t.Fatal("unrelated pack marked pending")
	}
	a.imagePackSubscriptionsPending.Set(key, false)
	if first.discoveredPackBusy(pack) {
		t.Fatal("completed subscription still marked pending")
	}
}
