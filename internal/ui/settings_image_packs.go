// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package ui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"crychic/internal/matrix/media"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	nsui "github.com/nsgo-dev/nsgo/ui"
	"maunium.net/go/mautrix/id"

	"crychic/internal/locales"
	"crychic/internal/matrix"
	"crychic/internal/matrix/mxerr"
	"crychic/internal/state"
)

const imagePackActionTimeout = 30 * time.Second

type imagePackPendingKey struct {
	service  *matrix.Service
	roomID   id.RoomID
	stateKey string
}

func (s *settingsState) discoveredPackBusy(pack matrix.ImagePackSubscription) bool {
	return s.app.imagePackSubscriptionsPending.Get(imagePackPendingKey{s.app.matrix, pack.RoomID, pack.StateKey})
}

type imagePackPreviewTarget struct {
	roomID   id.RoomID
	stateKey string
	name     string
}

func (s *settingsState) showStickersRoot() bool {
	return s.activeSection() == "stickers" && s.previewPack.Get() == nil
}

func (s *settingsState) showPackPreview() bool {
	return s.activeSection() == "stickers" && s.previewPack.Get() != nil
}

func (s *settingsState) personalStickers() []state.CustomEmoji {
	_ = s.app.rev.Get()
	return s.app.matrix.PersonalImages(context.Background())
}

type imagePackSource struct {
	service  *matrix.Service
	revision uint64
}

func (s *settingsState) imagePackSource(cx *core.Scope) func() imagePackSource {
	current := core.NewMemo(cx, func() imagePackSource {
		_ = s.app.rev.Get()
		return imagePackSource{s.app.matrix, s.app.matrix.ImagePackDiscoveryRevision()}
	})
	return current.Get
}

func (s *settingsState) stickersPage(cx *core.Scope) core.Node {
	source := s.imagePackSource(cx)
	subs := core.NewMemoFunc(cx, func() []matrix.ImagePackSubscription {
		return source().service.ImagePackSubscriptions(context.Background())
	}, slices.Equal)
	tab := s.stickersTab
	return core.View{
		Style: core.Style{
			FlexGrow:  1,
			MinHeight: core.Pt(0),
			MaxWidth:  core.Pt(uiPt(560)),
			Width:     core.Pct(100),
			AlignSelf: core.AlignCenter,
			Padding:   core.Edges{Left: uiPt(20), Top: uiPt(4), Right: uiPt(20), Bottom: uiPt(16)},
			Gap:       uiPt(12),
		},
		Children: []core.Node{
			s.app.adwToggleGroup(cx,
				adwToggleOption{
					LabelFunc: func() string { return locales.ImagePackTabSubscribed(cx) },
					Active:    func() bool { return tab.Get() == "subscribed" },
					OnPress:   func() { tab.Set("subscribed") },
				},
				adwToggleOption{
					LabelFunc: func() string { return locales.ImagePackTabDiscover(cx) },
					Active:    func() bool { return tab.Get() == "discover" },
					OnPress:   func() { tab.Set("discover") },
				},
				adwToggleOption{
					LabelFunc: func() string { return locales.ImagePackTabPersonal(cx) },
					Active:    func() bool { return tab.Get() == "personal" },
					OnPress:   func() { tab.Set("personal") },
				},
			),
			core.Show{
				When: func() bool { return tab.Get() == "subscribed" },
				Then: func(cx *core.Scope) core.Node {
					return core.Scroll{
						Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0)},
						Children: []core.Node{
							core.Dynamic(func(cx *core.Scope) core.Node {
								packs := subs.Get()
								if len(packs) == 0 {
									return s.app.adwStatusPageFunc(cx, lucide.Sticker, func() string { return locales.StickerSubscriptionsEmpty(cx) }, func() string { return locales.StickerSubscriptionsHint(cx) })
								}
								rows := make([]core.Node, 0, len(packs))
								for _, pk := range packs {
									pack := pk
									rows = append(rows, s.app.subscribedPackRow(cx, pack, func() {
										cp := pack
										s.previewPack.Set(&cp)
									}))
								}
								return s.app.adwBoxedList(cx, rows...)
							}),
						},
					}
				},
			},
			core.Show{
				When: func() bool { return tab.Get() == "discover" },
				Then: s.discoverPacksPage,
			},
			core.Show{
				When: func() bool { return tab.Get() == "personal" },
				Then: func(cx *core.Scope) core.Node {
					return core.View{
						Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0), Gap: uiPt(10)},
						Children: []core.Node{
							s.app.adwBoxedList(cx,
								s.app.adwActionRowFunc(
									cx,
									func() string { return locales.PersonalImageAdd(cx) },
									nil,
									adwRowTrailingIcon(core.Icon{
										SVG:       lucide.Plus(),
										StyleFunc: func() core.Style { return core.Style{FontSize: uiPt(16), Color: s.app.roles().TextSecondary} },
									}),
									s.pickPersonalImage,
								),
							),
							s.app.imagePackItemsView(
								cx,
								"personal-sticker-list",
								func() string { return locales.ImagePackPersonalEmpty(cx) },
								s.personalStickers,
								func(item state.CustomEmoji, done func(error)) {
									service := s.app.matrix
									if service == nil {
										done(mxerr.ErrClientUnavailable)
										return
									}
									go func() {
										ctx, cancel := context.WithTimeout(context.Background(), imagePackActionTimeout)
										defer cancel()
										err := service.RemovePersonalImage(ctx, item.Shortcode)
										cx.Post(func() { done(err) })
									}()
								},
							),
						},
					}
				},
			},
		},
	}
}

func stagePickedImageFile(file core.File) (string, func(), error) {
	if file.Path != "" {
		var cleanup func()
		if file.Temporary {
			path := file.Path
			cleanup = func() { _ = os.Remove(path) }
		}
		return file.Path, cleanup, nil
	}
	src, err := file.Open()
	if err != nil {
		return "", nil, err
	}
	defer src.Close()
	tmp, err := os.CreateTemp("", "crychic-personal-image-*")
	if err != nil {
		return "", nil, err
	}
	path := tmp.Name()
	_, copyErr := io.Copy(tmp, src)
	closeErr := tmp.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		_ = os.Remove(path)
		return "", nil, err
	}
	return path, func() { _ = os.Remove(path) }, nil
}

func (s *settingsState) pickPersonalImage() {
	if s.app.matrix == nil {
		return
	}
	pickImageFiles(s.cx, locales.PersonalImagePickTitle(s.cx), locales.CommonSelect(s.cx), func(files []core.File, err error) {
		if err != nil {
			s.app.showToast(locales.PersonalImagePickFailed(s.cx, err.Error()))
			return
		}
		if len(files) == 0 {
			return
		}
		f := files[0]
		localPath, cleanup, stageErr := stagePickedImageFile(f)
		if stageErr != nil {
			s.app.showToast(locales.PersonalImagePickFailed(s.cx, stageErr.Error()))
			return
		}
		name := cmp.Or(f.Name, filepath.Base(localPath))
		baseName := strings.TrimSuffix(name, filepath.Ext(name))
		s.app.saveEmojiTarget.Set(&saveEmojiTarget{
			LocalPath:          localPath,
			LocalCleanup:       cleanup,
			Filename:           name,
			MIME:               f.MIME,
			SuggestedShortcode: matrix.SuggestImagePackShortcode(baseName),
			Body:               baseName,
			IsSticker:          true,
			SelectableUsage:    true,
		})
	})
}

func (a *App) imagePackRowThumb(cx *core.Scope, pack matrix.ImagePackSubscription) core.Node {
	preview := a.trackMedia(cx, func() media.Ref {
		return media.Ref{MXC: pack.AvatarMXC, Use: media.Inline, Size: stickerThumbMaxEdge}
	}, nil)
	return core.View{
		StyleFunc: func() core.Style {
			bg := core.Transparent
			if preview.Current() == nil {
				bg = a.roles().Hover
			}
			return core.Style{
				Width:          core.Pt(uiPt(36)),
				Height:         core.Pt(uiPt(36)),
				CornerRadius:   uiPt(8),
				Background:     bg,
				FlexShrink:     core.NoShrink,
				AlignItems:     core.AlignCenter,
				JustifyContent: core.JustifyCenter,
			}
		},
		Children: []core.Node{
			preview.View(mediaViewSpec{
				Fit:    core.Contain,
				Style:  core.Style{Width: core.Pt(uiPt(36)), Height: core.Pt(uiPt(36))},
				Failed: a.mediaFailedIcon(uiPt(18)),
				Placeholder: func(*core.Scope) core.Node {
					return core.Icon{
						SVG:       lucide.Sticker(),
						StyleFunc: func() core.Style { return core.Style{FontSize: uiPt(18), Color: a.roles().TextMuted} },
					}
				},
			}),
		},
	}
}

func filterDiscoveredPacks(packs []matrix.DiscoverableImagePack, query string) []matrix.DiscoverableImagePack {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return packs
	}
	var matches []matrix.DiscoverableImagePack
	for _, pack := range packs {
		if strings.Contains(strings.ToLower(pack.Name), query) || strings.Contains(strings.ToLower(pack.RoomName), query) {
			matches = append(matches, pack)
		}
	}
	return matches
}

func (s *settingsState) discoverPacksPage(cx *core.Scope) core.Node {
	a := s.app
	query := s.stickersQuery
	current := s.imagePackSource(cx)
	packs := core.NewMemoFunc(cx, func() []matrix.DiscoverableImagePack {
		return current().service.DiscoverImagePacks(context.Background())
	}, slices.Equal)
	return core.View{
		Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0), Gap: uiPt(10)},
		Children: []core.Node{
			a.adwSearchField(cx, query, func() string { return locales.ImagePackSearchPacks(cx) },
				func() string { return locales.ImagePackSearchPacks(cx) }, false, nil, func(value string) { query.Set(value) }, core.Edges{}),
			core.Scroll{
				Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0)},
				Children: []core.Node{
					core.Dynamic(func(cx *core.Scope) core.Node {
						all := packs.Get()
						if len(all) == 0 {
							return a.adwStatusPageFunc(cx, lucide.Sticker, func() string { return locales.ImagePackDiscoveryEmpty(cx) }, func() string { return locales.ImagePackDiscoveryEmptyHint(cx) })
						}
						matches := filterDiscoveredPacks(all, query.Get())
						if len(matches) == 0 {
							return a.adwStatusPageFunc(cx, lucide.Search, func() string { return locales.ImagePackNoMatchingPacks(cx) }, nil)
						}
						rows := make([]core.Node, 0, len(matches))
						for _, pack := range matches {
							p := pack.ImagePackSubscription
							busy := func() bool { return s.discoveredPackBusy(p) }
							rows = append(rows, a.adwActionRowWithPrefixFunc(cx,
								core.Icon{SVG: lucide.Sticker(), StyleFunc: func() core.Style {
									return core.Style{FontSize: uiPt(24), Color: a.roles().TextMuted, FlexShrink: core.NoShrink}
								}},
								func() string { return p.Name },
								func() string { return p.RoomName + " · " + locales.DetailsPackItems(cx, p.Count) },
								a.adwCompactButtonBusy(cx, func() string {
									if pack.Watched {
										return locales.ImagePackTabSubscribed(cx)
									}
									return locales.DetailsPackLoad(cx)
								}, adwButtonRegular, func() bool { return pack.Watched }, busy, func() {
									s.subscribeDiscoveredPack(p)
								}),
								func() { s.previewPack.Set(&p) },
							))
						}
						return a.adwBoxedList(cx, rows...)
					}),
				},
			},
		},
	}
}

func (s *settingsState) subscribeDiscoveredPack(pack matrix.ImagePackSubscription) {
	a := s.app
	service := a.matrix
	key := imagePackPendingKey{service, pack.RoomID, pack.StateKey}
	if service == nil || a.imagePackSubscriptionsPending.Get(key) || service.IsImagePackWatched(context.Background(), pack.RoomID, pack.StateKey) {
		return
	}
	a.imagePackSubscriptionsPending.Set(key, true)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), imagePackActionTimeout)
		defer cancel()
		err := service.SubscribeToDiscoveredPack(ctx, pack.RoomID, pack.StateKey)
		a.postToRoot(func(cx *core.Scope) {
			a.imagePackSubscriptionsPending.Set(key, false)
			if a.matrix != service {
				return
			}
			if err != nil {
				a.showErrorToast(err, formatMatrixError(locales.For(cx), err))
				return
			}
			a.showToast(locales.DetailsPackLoadedToast(cx, pack.Name))
		})
	}()
}

func (a *App) subscribedPackRow(cx *core.Scope, pack matrix.ImagePackSubscription, onOpen func()) core.Node {
	busy := core.NewSignal(cx, false)
	hidden := func() bool {
		_ = a.rev.Get()
		return isStickerPackHidden(a.accountPrefs().Get().HiddenStickerPacks, pack.RoomID, pack.StateKey)
	}
	thumb := a.imagePackRowThumb(cx, pack)
	unsubscribe := func() {
		service := a.matrix
		if service == nil || busy.Get() {
			return
		}
		busy.Set(true)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), imagePackActionTimeout)
			defer cancel()
			err := service.SetRoomPackWatched(ctx, pack.RoomID, pack.StateKey, false)
			a.postToRoot(func(cx *core.Scope) {
				if a.matrix != service {
					return
				}
				busy.Set(false)
				if err != nil {
					a.showErrorToast(err, formatMatrixError(locales.For(cx), err))
					return
				}
				a.setStickerPackHidden(pack.RoomID, pack.StateKey, false)
				a.showToast(locales.DetailsPackUnloadedToast(cx, pack.Name))
			})
		}()
	}
	visLabel := func() string {
		if hidden() {
			return locales.ImagePackShow(cx)
		}
		return locales.ImagePackHide(cx)
	}
	visButton := core.View{
		LabelFunc: visLabel,
		Tooltip:   a.tooltipFunc(visLabel),
		Role:      core.RoleButton,
		Disabled:  busy.Get,
		OnPress:   func(core.PressEvent) { a.setStickerPackHidden(pack.RoomID, pack.StateKey, !hidden()) },
		StyleFunc: func() core.Style {
			p := a.roles()
			return core.Style{
				Width:          core.Pt(uiPt(32)),
				Height:         core.Pt(uiPt(32)),
				CornerRadius:   uiPt(7),
				AlignItems:     core.AlignCenter,
				JustifyContent: core.JustifyCenter,
				FlexShrink:     core.NoShrink,
				Hover:          &core.Style{Background: p.Hover},
				Active:         &core.Style{Background: p.Active},
				Disabled:       &core.Style{Opacity: core.Alpha(0.5)},
			}
		},
		Children: []core.Node{
			core.Icon{
				SVGFunc: func() *core.SVG {
					if hidden() {
						return lucide.EyeOff()
					}
					return lucide.Eye()
				},
				StyleFunc: func() core.Style {
					c := a.roles().TextSecondary
					if hidden() {
						c = a.roles().TextFaint
					}
					return core.Style{FontSize: uiPt(16), Color: c}
				},
			},
		},
	}
	unsubBtn := a.adwCompactButtonBusy(cx, func() string { return locales.DetailsPackUnload(cx) }, adwButtonDestructive, nil, busy.Get, unsubscribe)
	subtitle := func() string {
		if !pack.Available {
			return locales.StickerSubscriptionUnavailable(cx, pack.RoomName)
		}
		if pack.Count > 0 {
			return pack.RoomName + " · " + locales.DetailsPackItems(cx, pack.Count)
		}
		return pack.RoomName
	}
	var onPress func()
	if pack.Available && onOpen != nil {
		onPress = func() {
			if !busy.Get() {
				onOpen()
			}
		}
	}
	return a.adwActionRowWithPrefixFunc(
		cx,
		thumb,
		func() string { return pack.Name },
		subtitle,
		core.View{
			Style:    core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: uiPt(6), FlexShrink: core.NoShrink},
			Children: []core.Node{visButton, unsubBtn},
		},
		onPress,
	)
}

func (s *settingsState) packPreviewPage(cx *core.Scope) core.Node {
	a := s.app
	busy := core.NewSignal(cx, false)
	current := func() *matrix.ImagePackSubscription { return s.previewPack.Get() }
	source := s.imagePackSource(cx)
	watched := core.NewMemoFunc(cx, func() bool {
		p := current()
		if p == nil {
			return false
		}
		return source().service.IsImagePackWatched(context.Background(), p.RoomID, p.StateKey)
	}, func(a, b bool) bool { return a == b })
	hidden := func() bool {
		_ = a.rev.Get()
		p := current()
		if p == nil {
			return false
		}
		return isStickerPackHidden(a.accountPrefs().Get().HiddenStickerPacks, p.RoomID, p.StateKey)
	}
	readItems := func() []state.CustomEmoji {
		_ = a.rev.Get()
		p := current()
		if p == nil || a.matrix == nil {
			return nil
		}
		return a.matrix.GetRoomImagePackItems(context.Background(), p.RoomID, p.StateKey)
	}
	unsubscribe := func() {
		p, service := current(), a.matrix
		if p == nil || service == nil || busy.Get() {
			return
		}
		busy.Set(true)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), imagePackActionTimeout)
			defer cancel()
			err := service.SetRoomPackWatched(ctx, p.RoomID, p.StateKey, false)
			a.postToRoot(func(cx *core.Scope) {
				if a.matrix != service {
					return
				}
				busy.Set(false)
				if err != nil {
					a.showErrorToast(err, formatMatrixError(locales.For(cx), err))
					return
				}
				a.setStickerPackHidden(p.RoomID, p.StateKey, false)
				a.showToast(locales.DetailsPackUnloadedToast(cx, p.Name))
				s.previewPack.Set(nil)
			})
		}()
	}
	return core.View{
		Style: core.Style{
			FlexGrow:  1,
			MinHeight: core.Pt(0),
			MaxWidth:  core.Pt(uiPt(560)),
			Width:     core.Pct(100),
			AlignSelf: core.AlignCenter,
			Padding:   core.Edges{Left: uiPt(20), Top: uiPt(4), Right: uiPt(20), Bottom: uiPt(16)},
			Gap:       uiPt(12),
		},
		Children: []core.Node{
			a.adwBoxedList(cx,
				a.adwActionRowFunc(
					cx,
					func() string { return locales.ImagePackSourceRoom(cx) },
					func() string {
						if p := current(); p != nil {
							return p.RoomName
						}
						return ""
					},
					a.adwExternalLinkIcon(),
					func() {
						if p := current(); p != nil && p.RoomID != "" {
							a.openDetailsPage(cx, p.RoomID, detailsPageStickers)
						}
					},
				),
				core.View{
					Style: core.Style{
						Direction:      core.Row,
						AlignItems:     core.AlignCenter,
						JustifyContent: core.JustifySpaceBetween,
						Padding:        edgesXY(uiPt(14), uiPt(10)),
						Gap:            uiPt(8),
					},
					Children: []core.Node{
						core.View{
							Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: uiPt(6)},
							Children: []core.Node{
								core.Show{When: watched.Get, Then: func(cx *core.Scope) core.Node {
									return a.adwCompactButton(cx, func() string {
										if hidden() {
											return locales.ImagePackShow(cx)
										}
										return locales.ImagePackHide(cx)
									}, adwButtonRegular, func() {
										if p := current(); p != nil {
											a.setStickerPackHidden(p.RoomID, p.StateKey, !hidden())
										}
									})
								}},
								a.adwCompactButton(cx, func() string { return locales.ImagePackExportAction(cx) }, adwButtonRegular, func() {
									if p := current(); p != nil {
										a.exportRoomImagePack(p.RoomID, matrix.RoomEmotePackStatus{StateKey: p.StateKey, Name: p.Name})
									}
								}),
							},
						},
						core.Show{When: watched.Get,
							Then: func(cx *core.Scope) core.Node {
								return a.adwCompactButtonBusy(cx, func() string { return locales.DetailsPackUnload(cx) }, adwButtonDestructive, nil, busy.Get, unsubscribe)
							},
							Else: func(cx *core.Scope) core.Node {
								return a.adwCompactButtonBusy(cx, func() string { return locales.DetailsPackLoad(cx) }, adwButtonRegular, nil, func() bool {
									p := current()
									return busy.Get() || (p != nil && s.discoveredPackBusy(*p))
								}, func() {
									if p := current(); p != nil && !busy.Get() {
										s.subscribeDiscoveredPack(*p)
									}
								})
							},
						},
					},
				},
			),
			a.imagePackItemsView(
				cx,
				"pack-preview-list",
				func() string { return locales.ImagePackEmpty(cx) },
				readItems,
				nil,
			),
		},
	}
}

func (a *App) imagePackPreviewDialog(cx *core.Scope) core.Node {
	target := a.imagePackPreview
	readItems := func() []state.CustomEmoji {
		_ = a.rev.Get()
		t := target.Get()
		if t == nil || a.matrix == nil {
			return nil
		}
		return a.matrix.GetRoomImagePackItems(context.Background(), t.roomID, t.stateKey)
	}
	return a.adwPopup(cx, adwPopupSpec{
		Open: func() bool { return target.Get() != nil },
		OnOpenChange: func(open bool, _ base.Reason) {
			if !open {
				target.Set(nil)
			}
		},
		TitleFunc: func() string {
			if t := target.Get(); t != nil && t.name != "" {
				return t.name
			}
			return locales.PickerPackFallback(cx)
		},
		Width:            uiPt(460),
		Height:           uiPt(540),
		MobileFullScreen: true,
		Body: []core.Node{
			core.View{
				Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0), Padding: core.Edges{Left: uiPt(16), Top: uiPt(4), Right: uiPt(16), Bottom: uiPt(16)}},
				Children: []core.Node{
					a.imagePackItemsView(
						cx,
						"room-pack-preview-list",
						func() string { return locales.ImagePackEmpty(cx) },
						readItems,
						nil,
					),
				},
			},
		},
	})
}

type packGridRow struct {
	key   string
	start int
	items []state.CustomEmoji
}

func packGridFor(width core.Points) pickerGrid {
	const (
		pad  core.Points = 10
		gap  core.Points = 8
		base core.Points = 96
	)
	inner := width - uiPt(2*pad)
	if inner <= 0 {
		return pickerGrid{cols: 4, tile: uiPt(92)}
	}
	cols := max(3, min(int((inner+uiPt(gap))/uiPt(base+gap)), 6))
	tile := (inner - uiPt(gap)*core.Points(cols-1)) / core.Points(cols)
	return pickerGrid{cols: cols, tile: tile}
}

func (a *App) imagePackItemsView(
	cx *core.Scope,
	testID string,
	emptyText func() string,
	read func() []state.CustomEmoji,
	remove func(state.CustomEmoji, func(error)),
) core.Node {
	query := core.NewSignal(cx, "")
	gridWidth := core.NewSignal(cx, core.Points(0))
	grid := core.NewMemoFunc(cx, func() pickerGrid {
		return packGridFor(gridWidth.Get())
	}, func(a, b pickerGrid) bool { return a == b })
	all := core.NewMemoFunc(cx, read, slices.Equal)
	filtered := core.NewMemoFunc(cx, func() []state.CustomEmoji {
		text := strings.TrimSpace(query.Get())
		items := all.Get()
		if text == "" {
			return items
		}
		code := strings.ToLower(strings.Trim(text, ":"))
		body := strings.ToLower(text)
		var result []state.CustomEmoji
		for _, item := range items {
			if (code != "" && strings.Contains(strings.ToLower(item.Shortcode), code)) || strings.Contains(strings.ToLower(item.Body), body) {
				result = append(result, item)
			}
		}
		return result
	}, slices.Equal)
	rowsMemo := core.NewMemoFunc(cx, func() []packGridRow {
		items := filtered.Get()
		cols := grid.Get().cols
		if len(items) == 0 || cols <= 0 {
			return nil
		}
		rows := make([]packGridRow, 0, (len(items)+cols-1)/cols)
		for i := 0; i < len(items); i += cols {
			end := min(i+cols, len(items))
			rows = append(rows, packGridRow{
				key:   fmt.Sprintf("%d:%s", cols, items[i].Shortcode),
				start: i,
				items: items[i:end],
			})
		}
		return rows
	}, func(a, b []packGridRow) bool {
		return slices.EqualFunc(a, b, func(x, y packGridRow) bool {
			return x.key == y.key && x.start == y.start && slices.Equal(x.items, y.items)
		})
	})
	openGalleryAt := func(index int) {
		items := filtered.GetUntracked()
		if index < 0 || index >= len(items) || a.lightbox == nil {
			return
		}
		gallery := make([]*lightboxTarget, 0, len(items))
		selectedIdx := -1
		for i, em := range items {
			if em.URL == "" {
				continue
			}
			caption := em.Body
			if caption == "" {
				caption = ":" + em.Shortcode + ":"
			}
			if i == index {
				selectedIdx = len(gallery)
			}
			gallery = append(gallery, &lightboxTarget{
				MXC:          em.URL,
				Caption:      caption,
				MIME:         em.MIME,
				IsSticker:    true,
				ReadOnly:     true,
				GalleryIndex: len(gallery),
				Thumb:        media.Ref{MXC: em.URL, Use: media.Inline, Size: stickerThumbMaxEdge},
			})
		}
		if selectedIdx < 0 {
			return
		}
		for _, g := range gallery {
			g.Gallery = gallery
		}
		a.lightbox.Set(gallery[selectedIdx])
	}
	tileEdge := func() core.Points { return grid.Get().tile }
	var list core.Ref
	return core.View{
		Style: core.Style{
			FlexGrow:  1,
			MinHeight: core.Pt(0),
			Gap:       uiPt(10),
		},
		Children: []core.Node{
			a.adwSearchField(cx, query, func() string { return locales.PickerSearchStickers(cx) }, func() string { return locales.PickerSearchStickers(cx) }, false, nil, func(value string) {
				query.Set(value)
				list.ScrollTo(core.Point{}, false)
			}, core.Edges{}),
			core.View{
				OnLayout: func(b core.Bounds) {
					if b.Size.Width > 0 && b.Size.Width != gridWidth.GetUntracked() {
						gridWidth.Set(b.Size.Width)
					}
				},
				StyleFunc: func() core.Style {
					p := a.roles()
					if len(filtered.Get()) == 0 {
						return core.Style{FlexGrow: 1, MinHeight: core.Pt(0)}
					}
					return core.Style{
						FlexGrow:     1,
						MinHeight:    core.Pt(0),
						Background:   p.Card,
						CornerRadius: uiPt(12),
						BorderWidth:  1,
						BorderColor:  p.Border,
						Overflow:     core.Hidden,
					}
				},
				Children: []core.Node{
					core.List{
						Ref: &list, TestID: testID, EstimatedSize: uiPt(118), MaxCells: 14,
						Count: func() int { return len(rowsMemo.Get()) },
						Key:   func(index int) any { return rowsMemo.GetUntracked()[index].key },
						RowType: func(int) any {
							return grid.GetUntracked().cols
						},
						Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0)},
						Empty: a.adwStatusPageFunc(cx, lucide.Sticker, func() string {
							if len(all.Get()) == 0 {
								return emptyText()
							}
							return locales.PickerNoMatchingStickers(cx)
						}, nil),
						Row: func(cx *core.Scope, row core.ListRow) core.Node {
							cols := grid.GetUntracked().cols
							tiles := make([]core.Node, cols)
							for c := range cols {
								col := c
								itemAt := func() (state.CustomEmoji, int, bool) {
									rows, rIdx := rowsMemo.Get(), row.Index()
									if rIdx < 0 || rIdx >= len(rows) || col >= len(rows[rIdx].items) {
										return state.CustomEmoji{}, -1, false
									}
									return rows[rIdx].items[col], rows[rIdx].start + col, true
								}
								tiles[col] = a.imagePackGridTile(cx, tileEdge, itemAt, openGalleryAt, remove)
							}
							return core.View{
								StyleFunc: func() core.Style {
									topPad := uiPt(core.Points(4))
									if row.Index() == 0 {
										topPad = uiPt(10)
									}
									bottomPad := uiPt(core.Points(4))
									if row.Index()+1 == len(rowsMemo.Get()) {
										bottomPad = uiPt(10)
									}
									return core.Style{
										Direction: core.Row,
										Gap:       uiPt(8),
										Padding:   core.Edges{Left: uiPt(10), Right: uiPt(10), Top: topPad, Bottom: bottomPad},
									}
								},
								Children: tiles,
							}
						},
					},
				},
			},
		},
	}
}

func (a *App) imagePackGridTile(
	cx *core.Scope,
	tileEdge func() core.Points,
	itemAt func() (state.CustomEmoji, int, bool),
	openGalleryAt func(int),
	remove func(state.CustomEmoji, func(error)),
) core.Node {
	hovered := core.NewSignal(cx, false)
	busy := core.NewSignal(cx, false)
	picture := a.trackMedia(cx, func() media.Ref {
		em, _, ok := itemAt()
		if !ok {
			return media.Ref{}
		}
		return media.Ref{MXC: em.URL, MIME: em.MIME, Use: media.Inline, Size: stickerThumbMaxEdge}
	}, nil)
	doRemove := func() {
		selected, _, ok := itemAt()
		if !ok || remove == nil || busy.Get() || selected.Shortcode == "" {
			return
		}
		busy.Set(true)
		remove(selected, func(err error) {
			busy.Set(false)
			if err != nil {
				a.showErrorToast(err, formatMatrixError(locales.For(cx), err))
			}
		})
	}
	tipText := func() string {
		em, _, ok := itemAt()
		if !ok {
			return ""
		}
		if em.Body != "" && em.Body != em.Shortcode {
			return em.Body + " (:" + em.Shortcode + ":)"
		}
		return ":" + em.Shortcode + ":"
	}
	tileBody := core.View{
		LabelFunc: tipText,
		Tooltip:   a.tooltipFunc(tipText),
		Role:      core.RoleButton,
		OnPress: func(core.PressEvent) {
			if _, idx, ok := itemAt(); ok {
				openGalleryAt(idx)
			}
		},
		StyleFunc: func() core.Style {
			_, _, ok := itemAt()
			edge := tileEdge()
			if !ok {
				return core.Style{Width: core.Pt(edge), Height: core.Pt(edge + uiPt(20)), FlexShrink: core.NoShrink}
			}
			p := a.roles()
			return core.Style{
				Width:          core.Pt(edge),
				Height:         core.Pt(edge + uiPt(20)),
				CornerRadius:   uiPt(10),
				Padding:        core.Edges{Left: uiPt(6), Right: uiPt(6), Top: uiPt(8), Bottom: uiPt(6)},
				Gap:            uiPt(4),
				AlignItems:     core.AlignCenter,
				JustifyContent: core.JustifyCenter,
				FlexShrink:     core.NoShrink,
				Cursor:         core.CursorPointer,
				Hover:          &core.Style{Background: p.Hover},
				Active:         &core.Style{Background: p.Active},
			}
		},
		Children: []core.Node{
			core.View{
				StyleFunc: func() core.Style {
					st := core.Style{FlexGrow: 1, Width: core.Pct(100), AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter, Gap: uiPt(4)}
					if _, _, ok := itemAt(); !ok {
						st.Display = core.DisplayNone
					}
					return st
				},
				Children: []core.Node{
					core.View{
						StyleFunc: func() core.Style {
							imgSize := max(uiPt(core.Points(48)), tileEdge()-uiPt(24))
							return core.Style{
								Width:          core.Pt(imgSize),
								Height:         core.Pt(imgSize),
								AlignItems:     core.AlignCenter,
								JustifyContent: core.JustifyCenter,
							}
						},
						Children: []core.Node{
							picture.View(mediaViewSpec{
								Fit:    core.Contain,
								Style:  core.Style{Width: core.Pct(100), Height: core.Pct(100)},
								Failed: a.mediaFailedIcon(uiPt(22)),
								Placeholder: func(*core.Scope) core.Node {
									return core.Icon{
										SVG:       lucide.Sticker(),
										StyleFunc: func() core.Style { return core.Style{FontSize: uiPt(22), Color: a.roles().TextMuted} },
									}
								},
							}),
						},
					},
					core.Text{
						ContentFunc: func() string {
							em, _, ok := itemAt()
							if !ok || em.Shortcode == "" {
								return ""
							}
							return ":" + em.Shortcode + ":"
						},
						MaxLines: 1,
						StyleFunc: func() core.Style {
							return core.Style{
								FontSize:  uiPt(11),
								Color:     a.roles().TextMuted,
								TextAlign: core.TextAlignCenter,
								MaxWidth:  core.Pct(100),
							}
						},
					},
				},
			},
		},
	}

	if remove == nil {
		return tileBody
	}

	tileWithOverlay := core.View{
		OnMouseEnter: func(core.MouseEvent) { hovered.Set(true) },
		OnMouseLeave: func(core.MouseEvent) { hovered.Set(false) },
		StyleFunc: func() core.Style {
			edge := tileEdge()
			return core.Style{
				Position:   core.Relative,
				Width:      core.Pt(edge),
				Height:     core.Pt(edge + uiPt(20)),
				FlexShrink: core.NoShrink,
			}
		},
		Children: []core.Node{
			tileBody,
			core.Show{
				When: func() bool {
					_, _, ok := itemAt()
					return ok && (hovered.Get() || busy.Get())
				},
				Then: func(cx *core.Scope) core.Node {
					removeLabel := func() string {
						em, _, ok := itemAt()
						if !ok {
							return ""
						}
						return locales.PersonalImageRemove(cx, em.Shortcode)
					}
					return core.View{
						LabelFunc: removeLabel,
						Tooltip:   a.tooltipFunc(removeLabel),
						Role:      core.RoleButton,
						Disabled:  busy.Get,
						OnPress:   func(core.PressEvent) { doRemove() },
						StyleFunc: func() core.Style {
							p := a.roles()
							return core.Style{
								Position:       core.Absolute,
								Top:            core.Pt(uiPt(4)),
								Right:          core.Pt(uiPt(4)),
								Width:          core.Pt(uiPt(24)),
								Height:         core.Pt(uiPt(24)),
								CornerRadius:   uiPt(12),
								Background:     p.Fill,
								AlignItems:     core.AlignCenter,
								JustifyContent: core.JustifyCenter,
								Cursor:         core.CursorPointer,
								Hover:          &core.Style{Background: p.FillStrong},
								Active:         &core.Style{Background: p.Active},
							}
						},
						Children: []core.Node{
							core.Show{
								When: busy.Get,
								Then: func(*core.Scope) core.Node {
									return nsui.Spinner{Size: uiPt(12), LineWidth: uiPt(1.8), Tint: func() core.Color { return a.roles().Accent }}
								},
								Else: func(*core.Scope) core.Node {
									return core.Icon{
										SVG:       lucide.Trash(),
										StyleFunc: func() core.Style { return core.Style{FontSize: uiPt(13), Color: a.roles().TextSecondary} },
									}
								},
							},
						},
					}
				},
			},
		},
	}

	return a.adwContextMenu(
		core.Style{FlexShrink: core.NoShrink},
		nil,
		tileWithOverlay,
		a.adwContextMenuDestructiveItemFunc(
			lucide.Trash,
			func() string {
				em, _, ok := itemAt()
				if !ok {
					return ""
				}
				return locales.PersonalImageRemove(cx, em.Shortcode)
			},
			doRemove,
		),
	)
}
