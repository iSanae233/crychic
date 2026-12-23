// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package ui

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	nsui "github.com/nsgo-dev/nsgo/ui"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"

	"crychic/internal/config"
	"crychic/internal/custody"
	"crychic/internal/locales"
	"crychic/internal/matrix"
	"crychic/internal/state"
	"crychic/internal/theme"
)

// timeZoneStatusWidth fits the widest 12-hour preview, "12:30 PM · UTC+12:45",
// at 11.5pt, and stays fixed so errors replacing the preview never resize the input.
const timeZoneStatusWidth = 140

func (a *App) setDeveloperMode(on bool) {
	a.savePrefs(func(p *config.Preferences) { p.DeveloperMode = on })
}

// setLogLevel applies level at once and saves it for later launches.
func (a *App) setLogLevel(level zerolog.Level) {
	a.applyLogLevel(level)
	a.savePrefs(func(p *config.Preferences) { p.LogLevel = level.String() })
}

func (a *App) applyLogLevel(level zerolog.Level) {
	zerolog.SetGlobalLevel(level)
	a.logLevel.Set(level)
}

func (a *App) setShowProperties(on bool) {
	a.savePrefs(func(p *config.Preferences) { p.ShowProperties = on })
}

func (a *App) canShowProperties() bool {
	return a.developerMode != nil && a.developerMode.Get() &&
		a.showProperties != nil && a.showProperties.Get()
}

func (a *App) setPrivateReadReceipts(on bool) {
	if a.privateReadReceipts == nil {
		return
	}
	a.saveAccountPrefs(func(p *config.AccountPreferences) {
		p.PrivateReadReceipts = on
	})
}

func (a *App) setSendTypingNotifications(on bool) {
	if a.disableTypingNotifications == nil {
		return
	}
	a.saveAccountPrefs(func(p *config.AccountPreferences) {
		p.DisableTypingNotifications = !on
	})
}

func (a *App) setRedactReports(on bool) {
	a.savePrefs(func(p *config.Preferences) { p.KeepIdentifiersInReports = !on })
}

// redactReports reports whether exported diagnostics and crash reports
// replace identifiers.
func (a *App) redactReports() bool {
	return a.keepIdentifiersInReports == nil || !a.keepIdentifiersInReports.Get()
}

func (a *App) showBackgroundAccountUnreadBadge() bool {
	return a.hideBackgroundAccountUnreadBadge == nil || !a.hideBackgroundAccountUnreadBadge.Get()
}

func (a *App) setShowBackgroundAccountUnreadBadge(on bool) {
	a.savePrefs(func(p *config.Preferences) { p.HideBackgroundAccountUnreadBadge = !on })
}

func (a *App) setNeverSendToUnverified(on bool) {
	if a.neverSendUnverified == nil {
		return
	}
	a.saveAccountPrefs(func(p *config.AccountPreferences) {
		p.NeverSendToUnverifiedDevices = on
	})
}

func (a *App) setDirectCallPolicy(policy config.DirectCallPolicy) {
	if a.directCalls == nil {
		return
	}
	a.saveAccountPrefs(func(p *config.AccountPreferences) {
		p.DirectCalls.Policy = policy
	})
}

func (a *App) setDirectCallPreferDirect(on bool) {
	if a.directCalls == nil {
		return
	}
	a.saveAccountPrefs(func(p *config.AccountPreferences) {
		p.DirectCalls.PreferDirect = on
	})
}

func (a *App) setDirectCallAlongside(on bool) {
	if a.directCalls == nil {
		return
	}
	a.saveAccountPrefs(func(p *config.AccountPreferences) {
		p.DirectCalls.AllowAlongside = on
	})
}

func (a *App) setDirectCallRelayOnly(on bool) {
	if a.directCalls == nil {
		return
	}
	a.saveAccountPrefs(func(p *config.AccountPreferences) {
		p.DirectCalls.RelayOnly = on
	})
}

func (a *App) setURLPreviews(on bool) {
	if a.disableURLPreviews == nil {
		return
	}
	a.saveAccountPrefs(func(p *config.AccountPreferences) {
		p.DisableURLPreviews = !on
	})
}

func (a *App) setURLPreviewsInEncrypted(on bool) {
	if a.urlPreviewsInEncrypted == nil {
		return
	}
	a.saveAccountPrefs(func(p *config.AccountPreferences) {
		p.URLPreviewsInEncrypted = on
	})
}

// openSettings opens the settings dialog on the default overview (or General
// in two-pane layouts).
func (a *App) openSettings() {
	if a.settingsTab != nil {
		a.settingsTab.Set("general")
	}
	if a.settingsShowPage != nil {
		a.settingsShowPage.Set(false)
	}
	if a.settingsOpen != nil {
		a.settingsOpen.Set(true)
	}
}

// openSettingsTab opens the settings dialog directly to tab (including
// secondary sections and subpages in single-pane layouts).
func (a *App) openSettingsTab(tab string) {
	switch tab {
	case "appearance":
		tab = "interface"
	case "network":
		tab = "storage"
		if a.settingsReveal != nil && a.settingsReveal.GetUntracked() == "" {
			a.settingsReveal.Set(locales.NetworkProxyMode(a.rootCx))
		}
	}
	if a.settingsTab != nil {
		a.settingsTab.Set(tab)
	}
	if a.settingsShowPage != nil {
		a.settingsShowPage.Set(true)
	}
	if a.settingsOpen != nil {
		a.settingsOpen.Set(true)
	}
}

type settingsSection struct {
	key   string
	label func(locales.Messages) string
	icon  func() *core.SVG
	page  func(*settingsState, *core.Scope) core.Node
	// developer sections are listed only in developer mode.
	developer bool
	// header sections open from the identity header instead of a list row.
	header bool
}

var settingsSections = []settingsSection{
	{key: "profile", label: locales.Messages.SettingsTabProfile, icon: lucide.User, page: func(s *settingsState, cx *core.Scope) core.Node { return s.profilePage(cx) }, header: true},
	{key: "general", label: locales.Messages.SettingsTabGeneral, icon: lucide.SlidersHorizontal, page: func(s *settingsState, cx *core.Scope) core.Node { return s.generalPage(cx) }},
	{key: "interface", label: locales.Messages.SettingsTabInterface, icon: lucide.Palette, page: func(s *settingsState, cx *core.Scope) core.Node { return s.interfacePage(cx) }},
	{key: "account", label: locales.Messages.SettingsTabAccount, icon: lucide.UserCog, page: func(s *settingsState, cx *core.Scope) core.Node { return s.accountPage(cx) }},
	{key: "stickers", label: locales.Messages.SettingsTabStickers, icon: lucide.Sticker},
	{key: "voice", label: locales.Messages.SettingsTabVoice, icon: lucide.Mic, page: func(s *settingsState, cx *core.Scope) core.Node { return s.voicePage(cx) }},
	{key: "notifications", label: locales.Messages.SettingsTabNotifications, icon: lucide.Bell, page: func(s *settingsState, cx *core.Scope) core.Node { return s.notificationsPage(cx) }},
	{key: "privacy", label: locales.Messages.SettingsTabPrivacy, icon: lucide.Shield, page: func(s *settingsState, cx *core.Scope) core.Node { return s.privacyPage(cx) }},
	{key: "storage", label: locales.Messages.SettingsTabStorage, icon: lucide.HardDrive, page: func(s *settingsState, cx *core.Scope) core.Node { return s.storagePage(cx) }},
	{key: "development", label: locales.Messages.SettingsTabDevelopment, icon: lucide.Code, page: func(s *settingsState, cx *core.Scope) core.Node { return s.developmentPage(cx) }, developer: true},
	{key: "about", label: locales.Messages.SettingsTabAbout, icon: lucide.Info, page: func(s *settingsState, cx *core.Scope) core.Node { return s.aboutPage(cx) }},
}

// settingsState holds the signals and helpers shared by every settings tab.
// One instance is created per settingsDialog call, so closing and reopening
// the dialog resets all tab-local editing state.
type settingsState struct {
	app *App
	cx  *core.Scope

	// versionTaps counts taps on the About Version row in the current
	// sequence; lastVersionTap is when the latest one landed.
	versionTaps    int
	lastVersionTap time.Time

	storage              *storageState
	fonts                *fontPickerState
	editingName          *core.Signal[bool]
	displayNameInput     *core.Signal[string]
	savingName           *core.Signal[bool]
	statusInput          *core.Signal[string]
	savingStatus         *core.Signal[bool]
	timeZoneInput        *core.Signal[string]
	savingTimeZone       *core.Signal[bool]
	timeZoneErr          *core.Signal[string]
	timeZoneDirty        bool
	bioInput             *core.Signal[string]
	savingBio            *core.Signal[bool]
	bioErr               *core.Signal[string]
	bioDirty             bool
	uploadingAvatar      *core.Signal[bool]
	uploadingBanner      *core.Signal[bool]
	savingBlockInvites   *core.Signal[bool]
	pendingBlockInvites  *core.Signal[*bool]
	serverView           *serverInfoView
	localSecurity        *localSecurityView
	compactShowPage      *core.Signal[bool]
	subpages             *core.Signal[[]string]
	matrixEncryptionOpen *core.Signal[bool]
	stickersTab          *core.Signal[string]
	stickersQuery        *core.Signal[string]
	previewPack          *core.Signal[*matrix.ImagePackSubscription]
	selectedLicense      *core.Signal[*licenseEntry]
	// flash is the title of the row a search found.
	flash *core.Signal[string]
	// nativePassedOpen expands the passed native component checks.
	nativePassedOpen *core.Signal[bool]
}

func newSettingsState(cx *core.Scope, a *App) *settingsState {
	s := &settingsState{
		app:                  a,
		cx:                   cx,
		storage:              newStorageState(cx),
		fonts:                newFontPickerState(cx),
		editingName:          core.NewSignal(cx, false),
		displayNameInput:     core.NewSignal(cx, ""),
		savingName:           core.NewSignal(cx, false),
		statusInput:          core.NewSignal(cx, ""),
		savingStatus:         core.NewSignal(cx, false),
		timeZoneInput:        core.NewSignal(cx, ""),
		savingTimeZone:       core.NewSignal(cx, false),
		timeZoneErr:          core.NewSignal(cx, ""),
		bioInput:             core.NewSignal(cx, ""),
		savingBio:            core.NewSignal(cx, false),
		bioErr:               core.NewSignal(cx, ""),
		uploadingAvatar:      core.NewSignal(cx, false),
		uploadingBanner:      core.NewSignal(cx, false),
		savingBlockInvites:   core.NewSignal(cx, false),
		pendingBlockInvites:  core.NewSignal[*bool](cx, nil),
		serverView:           newServerInfoView(cx),
		localSecurity:        newLocalSecurityView(cx),
		compactShowPage:      a.settingsShowPage,
		subpages:             core.NewSignalFunc(cx, []string(nil), nil),
		matrixEncryptionOpen: core.NewSignal(cx, false),
		stickersTab:          core.NewSignal(cx, "subscribed"),
		stickersQuery:        core.NewSignal(cx, ""),
		previewPack:          core.NewSignal[*matrix.ImagePackSubscription](cx, nil),
		selectedLicense:      core.NewSignal[*licenseEntry](cx, nil),
		flash:                core.NewSignal(cx, ""),
		nativePassedOpen:     core.NewSignal(cx, false),
	}
	return s
}

func (s *settingsState) accountSnapshot() state.AccountState {
	_ = s.app.rev.Get()
	var acc state.AccountState
	s.app.store.WithRLock(func(st *state.Store) { acc = st.Account })
	return acc
}

func (s *settingsState) blockInvitesValue() bool {
	if p := s.pendingBlockInvites.Get(); p != nil {
		return *p
	}
	return s.accountSnapshot().BlockInvites
}

func (s *settingsState) setBlockInvites(on bool) {
	if s.savingBlockInvites.Get() {
		return
	}
	fn := s.app.setBlockInvitesFn
	if fn == nil {
		if s.app.matrix == nil {
			return
		}
		fn = s.app.matrix.SetBlockInvites
	}
	want := on
	s.pendingBlockInvites.Set(&want)
	s.savingBlockInvites.Set(true)
	go func() {
		err := fn(context.Background(), want)
		s.cx.Post(func() {
			s.savingBlockInvites.Set(false)
			s.pendingBlockInvites.Set(nil)
			if err != nil {
				s.app.showErrorToast(err, locales.SettingsPrivacyBlockInvitesFailed(s.cx, formatMatrixError(locales.For(s.cx), err)))
			}
		})
	}()
}

func (s *settingsState) serverCaps() matrix.ServerCapabilities {
	_ = s.app.rev.Get()
	caps := s.app.serverCapabilities()
	if s.app.isGuestAccount() {
		caps.CanSetDisplayName = false
		caps.CanSetAvatar = false
		caps.CanSetBanner = false
		caps.CanSetBio = false
		caps.CanSetTimeZone = false
		caps.CanChangePassword = false
		caps.CanChangeThreePIDs = false
		caps.CanGetLoginToken = false
	}
	return caps
}

func (s *settingsState) resolveTarget(tab string) (section, subpage string) {
	switch tab {
	case "", "profile":
		return "profile", ""
	case "appearance":
		return "interface", ""
	case "network":
		return "storage", ""
	case "translation":
		return "general", "translation"
	case "translation-service":
		return "general", "translation-service"
	case "devices":
		return "account", "devices"
	case "server":
		return "account", "server"
	}
	for _, def := range settingsSections {
		if def.key == tab && (!def.developer || s.app.developerMode.Get()) {
			return tab, ""
		}
	}
	return "profile", ""
}

func (s *settingsState) activeSection() string {
	sec, _ := s.resolveTarget(s.app.settingsTab.Get())
	return sec
}

func (s *settingsState) ownStatus() string {
	_ = s.app.rev.Get()
	var msg string
	s.app.store.WithRLock(func(st *state.Store) { msg = st.StatusMessages[st.Account.UserID] })
	return msg
}

func (s *settingsState) ownTimeZone() string {
	tz := s.accountSnapshot().TimeZone
	if _, ok := matrix.ParseTimeZone(tz); !ok {
		return ""
	}
	return tz
}

func (s *settingsState) ownBio() string {
	return s.accountSnapshot().Bio
}

func (s *settingsState) syncProfileInputs() {
	var name, status, tz, bio string
	s.app.store.WithRLock(func(st *state.Store) {
		name = st.Account.DisplayName
		status = st.StatusMessages[st.Account.UserID]
		if _, ok := matrix.ParseTimeZone(st.Account.TimeZone); ok {
			tz = st.Account.TimeZone
		}
		bio = st.Account.Bio
	})
	s.displayNameInput.Set(name)
	s.statusInput.Set(status)
	s.timeZoneInput.Set(tz)
	s.timeZoneErr.Set("")
	s.timeZoneDirty = false
	s.bioInput.Set(bio)
	s.bioErr.Set("")
	s.bioDirty = false
}

func (s *settingsState) refreshOwnTimeZone() {
	if s.app.matrix == nil && s.app.getOwnTimeZoneFn == nil {
		return
	}
	svc := s.app.matrix
	go func() {
		tz, err := s.app.getOwnTimeZone(context.Background(), svc)
		s.cx.Post(func() {
			if err != nil || !s.app.settingsOpen.GetUntracked() || s.timeZoneDirty || s.savingTimeZone.GetUntracked() {
				return
			}
			if _, ok := matrix.ParseTimeZone(tz); !ok {
				tz = ""
			}
			s.timeZoneInput.Set(tz)
		})
	}()
}

func (s *settingsState) refreshOwnBio() {
	if s.app.matrix == nil && s.app.getOwnBioFn == nil {
		return
	}
	svc := s.app.matrix
	go func() {
		bio, err := s.app.getOwnBio(context.Background(), svc)
		s.cx.Post(func() {
			if err != nil || !s.app.settingsOpen.GetUntracked() || s.bioDirty || s.savingBio.GetUntracked() {
				return
			}
			src := bio.EditSource
			if src == "" {
				src = bio.PlainText
			}
			s.bioInput.Set(src)
		})
	}()
}

func (s *settingsState) refreshDevices() {
	s.app.refreshOwnDevices(s.cx)
}

func (s *settingsState) startEditName() {
	if !s.serverCaps().CanSetDisplayName {
		return
	}
	s.syncProfileInputs()
	s.editingName.Set(true)
}

func (s *settingsState) cancelEditName() {
	s.editingName.Set(false)
	s.syncProfileInputs()
}

func (s *settingsState) hasNameChanges() bool {
	cur := s.accountSnapshot().DisplayName
	next := strings.TrimSpace(s.displayNameInput.Get())
	return next != cur
}

func (s *settingsState) saveDisplayName() {
	if s.savingName.Get() || s.app.matrix == nil {
		return
	}
	next := strings.TrimSpace(s.displayNameInput.Get())
	if next == s.accountSnapshot().DisplayName {
		s.editingName.Set(false)
		return
	}
	s.savingName.Set(true)
	svc := s.app.matrix
	go func() {
		err := svc.SetOwnDisplayName(context.Background(), next)
		s.cx.Post(func() {
			s.savingName.Set(false)
			if err != nil {
				s.app.showErrorToast(err, locales.SettingsUpdateNameFailed(s.cx, formatMatrixError(locales.For(s.cx), err)))
				return
			}
			s.editingName.Set(false)
			s.app.showToast(locales.SettingsNameUpdated(s.cx))
		})
	}()
}

func (s *settingsState) saveStatus(next string) {
	if s.savingStatus.Get() || s.app.matrix == nil {
		return
	}
	next = strings.TrimSpace(next)
	if next == s.ownStatus() {
		s.statusInput.Set(next)
		return
	}
	s.savingStatus.Set(true)
	svc := s.app.matrix
	go func() {
		err := svc.Presence().SetStatusMessage(context.Background(), next)
		s.cx.Post(func() {
			s.savingStatus.Set(false)
			if err != nil {
				s.app.showErrorToast(err, locales.SettingsUpdateStatusFailed(s.cx, formatMatrixError(locales.For(s.cx), err)))
				return
			}
			s.statusInput.Set(next)
			if next == "" {
				s.app.showToast(locales.SettingsStatusCleared(s.cx))
			} else {
				s.app.showToast(locales.SettingsStatusUpdated(s.cx))
			}
		})
	}()
}

func (s *settingsState) saveTimeZone(raw string) {
	if s.savingTimeZone.Get() || (s.app.matrix == nil && s.app.setOwnTimeZoneFn == nil) {
		return
	}
	next := strings.TrimSpace(raw)
	if next != "" {
		if _, ok := matrix.ParseTimeZone(next); !ok {
			s.timeZoneErr.Set(locales.ErrInvalidTimeZone(s.cx))
			return
		}
	}
	s.timeZoneErr.Set("")
	if next == s.ownTimeZone() {
		s.timeZoneInput.Set(next)
		s.timeZoneDirty = false
		return
	}
	s.savingTimeZone.Set(true)
	svc := s.app.matrix
	go func() {
		err := s.app.setOwnTimeZone(context.Background(), svc, next)
		s.cx.Post(func() {
			s.savingTimeZone.Set(false)
			if err != nil {
				s.timeZoneErr.Set(s.app.inlineMatrixError(locales.For(s.cx), err))
				return
			}
			s.timeZoneInput.Set(next)
			s.timeZoneErr.Set("")
			s.timeZoneDirty = false
			if next == "" {
				s.app.showToast(locales.SettingsTimeZoneCleared(s.cx))
			} else {
				s.app.showToast(locales.SettingsTimeZoneUpdated(s.cx))
			}
		})
	}()
}

func (s *settingsState) saveBio(raw string) {
	if s.savingBio.Get() || (s.app.matrix == nil && s.app.setOwnBioFn == nil) {
		return
	}
	next := strings.TrimSpace(raw)
	s.bioErr.Set("")
	if next == strings.TrimSpace(s.ownBio()) {
		s.bioInput.Set(next)
		s.bioDirty = false
		return
	}
	s.savingBio.Set(true)
	svc := s.app.matrix
	go func() {
		err := s.app.setOwnBio(context.Background(), svc, next)
		s.cx.Post(func() {
			s.savingBio.Set(false)
			if err != nil {
				s.bioErr.Set(s.app.inlineMatrixError(locales.For(s.cx), err))
				return
			}
			s.bioInput.Set(next)
			s.bioErr.Set("")
			s.bioDirty = false
			if next == "" {
				s.app.showToast(locales.SettingsBioCleared(s.cx))
			} else {
				s.app.showToast(locales.SettingsBioUpdated(s.cx))
			}
		})
	}()
}

func (s *settingsState) useSystemTimeZone() {
	sysTZ := s.app.detectSystemTimeZone()
	if sysTZ == "" {
		return
	}
	s.timeZoneDirty = true
	s.timeZoneInput.Set(sysTZ)
	s.saveTimeZone(sysTZ)
}

func (s *settingsState) presenceModeOption(label func() string, mode config.PresenceMode) adwToggleOption {
	return adwToggleOption{
		LabelFunc: label,
		Active:    func() bool { return s.app.presenceMode.Get() == mode },
		OnPress:   func() { s.app.setPresencePrefs(mode, s.app.autoAwayMinutes.Get()) },
	}
}

func (s *settingsState) pickAvatar() {
	if s.uploadingAvatar.Get() || !s.serverCaps().CanSetAvatar {
		return
	}
	pickImageFiles(s.cx, locales.SettingsChooseAvatarTitle(s.cx), locales.CommonSelect(s.cx), func(files []core.File, err error) {
		if err != nil {
			s.app.showErrorToast(err, locales.SettingsUpdateAvatarFailed(s.cx, formatMatrixError(locales.For(s.cx), err)))
			return
		}
		if len(files) == 0 || files[0].Path == "" {
			return
		}
		f := files[0]
		s.uploadingAvatar.Set(true)
		svc := s.app.matrix
		go func() {
			defer removePickedFile(f)
			uErr := svc.SetOwnAvatar(context.Background(), f.Path, f.Name, f.MIME)
			s.cx.Post(func() {
				s.uploadingAvatar.Set(false)
				if uErr != nil {
					s.app.showErrorToast(uErr, locales.SettingsUpdateAvatarFailed(s.cx, formatMatrixError(locales.For(s.cx), uErr)))
					return
				}
				s.app.showToast(locales.SettingsAvatarUpdated(s.cx))
			})
		}()
	})
}

func (s *settingsState) clearAvatar() {
	if s.uploadingAvatar.Get() || s.app.matrix == nil {
		return
	}
	s.uploadingAvatar.Set(true)
	svc := s.app.matrix
	go func() {
		err := svc.ClearOwnAvatar(context.Background())
		s.cx.Post(func() {
			s.uploadingAvatar.Set(false)
			if err != nil {
				s.app.showErrorToast(err, locales.SettingsRemoveAvatarFailed(s.cx, formatMatrixError(locales.For(s.cx), err)))
				return
			}
			s.app.showToast(locales.SettingsAvatarRemoved(s.cx))
		})
	}()
}

func (s *settingsState) formatCacheLimit(mb int) string {
	if mb == config.MediaCacheUnlimited {
		return locales.SettingsStorageNoLimit(s.cx)
	}
	if mb >= 1024 && mb%1024 == 0 {
		return fmt.Sprintf("%d GB", mb/1024)
	}
	return fmt.Sprintf("%d MB", mb)
}

type settledSliderRowConfig struct {
	testID    string
	title     func() string
	source    *core.Memo[int]
	stops     []int
	stopIndex func(int) int
	settle    time.Duration
	disabled  func() bool
	onCommit  func(int)
	onSettle  func()
}

// settledSliderRow renders a stop-based slider that shows drag changes at once,
// waits for the settle window before committing, tracks external updates to
// source, and commits only an un-superseded user drag on unmount.
func (s *settingsState) settledSliderRow(cx *core.Scope, cfg settledSliderRowConfig) core.Node {
	a := s.app
	lastCommitted := cfg.source.GetUntracked()
	pending := lastCommitted
	dirty := false
	shown := core.NewSignal(cx, pending)
	stopTimer := func() bool { return false }

	commit := func() bool {
		stopTimer()
		if !dirty {
			return false
		}
		dirty = false
		cur := cfg.source.GetUntracked()
		if cur != lastCommitted || pending == cur {
			lastCommitted = cur
			return false
		}
		lastCommitted = pending
		cfg.onCommit(pending)
		return true
	}

	cx.Effect(func() {
		v := cfg.source.Get()
		if v == lastCommitted {
			return
		}
		lastCommitted = v
		stopTimer()
		dirty = false
		pending = v
		shown.Set(v)
	})

	// Leaving the page mid-drag still keeps the last stop.
	cx.Cleanup(func() { commit() })
	label := func(v float64) string { return s.formatCacheLimit(cfg.stops[int(math.Round(v))]) }
	dim := func() core.Opacity {
		if cfg.disabled != nil && cfg.disabled() {
			return core.Alpha(0.45)
		}
		return core.Alpha(1)
	}
	return a.settingsAnchor(cx, cfg.title, core.View{
		Style: core.Style{Padding: edgesXY(uiPt(14), uiPt(8))},
		Children: []core.Node{
			core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: uiPt(6)}, Children: []core.Node{
				core.Text{ContentFunc: cfg.title, StyleFunc: func() core.Style {
					return core.Style{FlexGrow: 1, MinWidth: core.Pt(0), FontSize: uiPt(13.5), FontWeight: core.FontWeightMedium, Color: a.roles().Text, Opacity: dim()}
				}},
				core.Text{
					ContentFunc: func() string { return s.formatCacheLimit(shown.Get()) },
					StyleFunc: func() core.Style {
						return core.Style{TextAlign: core.TextAlignRight, FontSize: uiPt(13.5), FontVariant: core.FontTabularNums, Color: a.roles().TextSecondary, Opacity: dim()}
					},
				},
			}},
			nsui.Slider{
				TestID:    cfg.testID,
				Min:       0,
				Max:       float64(len(cfg.stops) - 1),
				Step:      1,
				LabelFunc: cfg.title,
				ValueText: label,
				Value:     func() float64 { return float64(cfg.stopIndex(shown.Get())) },
				Disabled:  cfg.disabled,
				OnChange: func(v float64) {
					mb := cfg.stops[int(math.Round(v))]
					if mb == pending {
						return
					}
					pending = mb
					dirty = true
					shown.Set(mb)
					stopTimer()
					stopTimer = cx.AfterFunc(cfg.settle, func() {
						if commit() && cfg.onSettle != nil {
							cfg.onSettle()
						}
					})
				},
			},
		},
	}, true)
}

func (s *settingsState) installEffects() {
	s.cx.Effect(func() {
		if !s.app.settingsOpen.Get() {
			return
		}
		// Only opening settings resets and refetches; switching tabs must not
		// discard drafts or refetch the profile.
		s.cx.Untrack(func() {
			s.editingName.Set(false)
			s.syncProfileInputs()
			s.refreshOwnTimeZone()
			s.refreshOwnBio()
			s.refreshOwnBanner()
			s.resetStorageUsage()
			s.resetSystemFonts()
		})
	})

	s.cx.Effect(func() {
		if !s.app.settingsOpen.Get() {
			s.cx.Untrack(s.clearSubpages)
			return
		}
		_, sub := s.resolveTarget(s.app.settingsTab.Get())
		s.cx.Untrack(func() {
			s.matrixEncryptionOpen.Set(false)
			s.previewPack.Set(nil)
			s.selectedLicense.Set(nil)
			switch sub {
			case "translation-service":
				s.subpages.Set([]string{"translation", "translation-service"})
			case "":
				s.subpages.Set(nil)
			default:
				s.subpages.Set([]string{sub})
			}
		})
	})

	s.cx.Effect(func() {
		if s.app.settingsOpen.Get() && s.showDevices() && s.app.ownDevices.list.GetUntracked() == nil {
			s.refreshDevices()
		}
	})

	s.cx.Effect(func() {
		if !s.app.settingsOpen.Get() {
			return
		}
		target := s.activeFontTarget()
		if target == "" {
			return
		}
		s.cx.Untrack(func() {
			if s.fonts.lastTarget != target {
				s.fonts.lastTarget = target
				s.fonts.query.Set("")
				s.fonts.monoAll.Set(false)
			}
			s.ensureSystemFonts()
		})
	})

	s.cx.Effect(func() {
		if s.app.settingsOpen.Get() && s.activeSection() == "account" && !s.showSettingsSubpage() {
			s.cx.Untrack(func() {
				if s.app.accountVia() == nil {
					s.app.refreshAccount(s.cx)
				}
			})
		}
	})

	s.cx.Effect(func() {
		if s.app.settingsOpen.Get() && s.showServer() {
			s.app.refreshServerInfo(s.cx, s.serverView)
		}
	})

	type localSecurityTrigger struct {
		open       bool
		active     bool
		hasManager bool
		hasService bool
		protection custody.LocalCredentialProtection
		accountRev uint64
		migrating  bool
	}
	localSecurityKey := core.NewMemo(s.cx, func() localSecurityTrigger {
		_ = s.app.rev.Get()
		return localSecurityTrigger{
			open:       s.app.settingsOpen.Get(),
			active:     s.activeSection() == "privacy" || s.showLocalSecuritySubpage(),
			hasManager: s.app.accounts != nil,
			hasService: s.app.matrix != nil,
			protection: s.app.localCredentialProtection(),
			accountRev: s.app.accountRev.Get(),
			migrating:  s.app.isMigratingEncryption(),
		}
	})
	s.cx.Effect(func() {
		k := localSecurityKey.Get()
		if k.open && k.active && !k.migrating {
			s.cx.Untrack(s.refreshLocalSecurity)
		}
	})
}

func (s *settingsState) buildSidebar(cx *core.Scope, compact bool) core.Node {
	syncDotColor := func(p theme.Roles) core.Color {
		switch s.accountSnapshot().SyncStatus {
		case state.SyncWaiting:
			return p.Warning
		case state.SyncErroring, state.SyncFailed:
			return p.Danger
		default:
			return p.Success
		}
	}

	mobile := func() bool { return compact && s.app.isMobileLayout() }

	navNodes := make([]core.Node, 0, len(settingsSections))
	for _, it := range settingsSections {
		if it.header {
			continue
		}
		item := it
		var nav core.Node = core.View{
			OnPress: func(core.PressEvent) { s.selectSection(item.key) },
			StyleFunc: func() core.Style {
				p := s.app.roles()
				selected := !compact && s.activeSection() == item.key
				bg := core.Transparent
				var hover *core.Style
				if selected {
					bg = p.Active
				} else {
					hover = &core.Style{Background: p.Hover}
				}
				h, gap, padX, radius := uiPt(core.Points(36)), uiPt(core.Points(10)), uiPt(core.Points(10)), uiPt(core.Points(8))
				if mobile() {
					h, gap, padX, radius = uiPt(48), uiPt(14), uiPt(14), uiPt(10)
				}
				return core.Style{
					Direction:    core.Row,
					AlignItems:   core.AlignCenter,
					Gap:          gap,
					Height:       core.Pt(h),
					Padding:      edgesXY(padX, 0),
					CornerRadius: radius,
					Background:   bg,
					Cursor:       core.CursorPointer,
					Hover:        hover,
				}
			},
			Children: []core.Node{
				core.Icon{
					SVG: item.icon(),
					StyleFunc: func() core.Style {
						p := s.app.roles()
						c := p.TextSecondary
						if !compact && s.activeSection() == item.key {
							c = p.Text
						}
						sz := uiPt(core.Points(16))
						if mobile() {
							sz = uiPt(19)
						}
						return core.Style{FontSize: sz, Color: c, FlexShrink: core.NoShrink}
					},
				},
				core.Text{
					ContentFunc: func() string { return item.label(locales.For(s.cx)) },
					MaxLines:    1,
					StyleFunc: func() core.Style {
						p := s.app.roles()
						c := p.TextSecondary
						w := core.FontWeightMedium
						sz := uiPt(core.Points(13.5))
						if mobile() {
							c = p.Text
							sz = uiPt(15)
						} else if !compact && s.activeSection() == item.key {
							c = p.Text
							w = core.FontWeightSemibold
						}
						return core.Style{
							FlexGrow:   1,
							FlexShrink: core.Shrink(1),
							FlexBasis:  core.Pt(0),
							MinWidth:   core.Pt(0),
							FontSize:   sz,
							FontWeight: w,
							Color:      c,
						}
					},
				},
				core.Show{
					When: func() bool { return compact },
					Then: func(cx *core.Scope) core.Node {
						return core.Icon{
							SVG: lucide.ChevronRight(),
							StyleFunc: func() core.Style {
								sz := uiPt(core.Points(15))
								if mobile() {
									sz = uiPt(17)
								}
								return core.Style{FontSize: sz, Color: s.app.roles().TextSubtle, FlexShrink: core.NoShrink}
							},
						}
					},
				},
			},
		}
		if item.developer {
			row := nav
			nav = core.Show{When: s.app.developerMode.Get, Then: func(*core.Scope) core.Node { return row }}
		}
		navNodes = append(navNodes, nav)
	}

	var w core.Length
	if !compact {
		w = core.Pt(uiPt(208))
	} else {
		w = core.Pct(100)
	}

	topPad := uiPt(core.Points(12))
	rightPad := uiPt(core.Points(10))
	if compact {
		topPad = uiPt(14)
		rightPad = uiPt(14)
	}

	return core.View{
		StyleFunc: func() core.Style {
			p := s.app.roles()
			st := core.Style{
				Width:      w,
				FlexShrink: core.NoShrink,
				Direction:  core.Column,
				Background: p.Sidebar,
			}
			if compact {
				st.FlexGrow = 1
				st.FlexShrink = core.Shrink(1)
			} else {
				st.Borders = core.Edges{Right: 1}
				st.BorderColor = p.Hairline
			}
			return st
		},
		Children: []core.Node{
			core.Show{
				When: func() bool { return compact && s.app.isMobileLayout() },
				Then: func(cx *core.Scope) core.Node {
					return core.View{
						StyleFunc: func() core.Style {
							return core.Style{
								Height:      core.Pt(uiPt(headerBarHeight)),
								FlexShrink:  core.NoShrink,
								Direction:   core.Row,
								AlignItems:  core.AlignCenter,
								Gap:         uiPt(6),
								Padding:     core.Edges{Left: uiPt(headerBackInset), Right: uiPt(16)},
								Borders:     core.Edges{Bottom: 1},
								BorderColor: s.app.roles().Hairline,
							}
						},
						Children: []core.Node{
							s.app.adwIconButtonFunc(cx, lucide.ArrowLeft, func() string {
								if s.compactShowPage.Get() {
									return ""
								}
								return locales.CommonBack(cx)
							}, nil, s.closePopup),
							core.Text{
								ContentFunc: func() string { return locales.SidebarAccountSettings(cx) },
								MaxLines:    1,
								StyleFunc: func() core.Style {
									return core.Style{
										FlexGrow:   1,
										MinWidth:   core.Pt(0),
										FontSize:   uiPt(15),
										FontWeight: core.FontWeightBold,
										Color:      s.app.roles().Text,
									}
								},
							},
						},
					}
				},
			},
			core.View{
				StyleFunc: func() core.Style {
					st := core.Style{
						FlexGrow:   1,
						FlexShrink: core.Shrink(1),
						MinHeight:  core.Pt(0),
						Direction:  core.Column,
						Padding:    core.Edges{Left: uiPt(10), Top: topPad, Right: rightPad, Bottom: uiPt(12)},
						Gap:        uiPt(10),
					}
					if mobile() {
						st.Padding = core.Edges{Left: uiPt(16), Top: uiPt(14), Right: uiPt(16), Bottom: uiPt(16)}
						st.Gap = uiPt(12)
					} else if compact {
						st.Padding.Left = uiPt(14)
					}
					return st
				},
				Children: []core.Node{
					// Compact user identity header
					core.View{
						OnPress: func(core.PressEvent) { s.selectSection("profile") },
						StyleFunc: func() core.Style {
							p := s.app.roles()
							padLeft, padY, padRight, gap := uiPt(core.Points(8)), uiPt(core.Points(6)), uiPt(core.Points(8)), uiPt(core.Points(10))
							if mobile() {
								padLeft, padY, padRight, gap = uiPt(12), uiPt(10), uiPt(12), uiPt(14)
							} else if compact {
								padRight = uiPt(44) // clear floating close button in narrow single-column mode
							}
							st := core.Style{
								Direction:    core.Row,
								AlignItems:   core.AlignCenter,
								Gap:          gap,
								Padding:      core.Edges{Left: padLeft, Top: padY, Right: padRight, Bottom: padY},
								CornerRadius: uiPt(10),
								Cursor:       core.CursorPointer,
							}
							if !compact && s.activeSection() == "profile" {
								st.Background = p.Active
							} else {
								st.Hover = &core.Style{Background: p.Hover}
							}
							return st
						},
						Children: []core.Node{
							core.Show{
								When: mobile,
								Then: func(cx *core.Scope) core.Node {
									return s.app.adwAvatar(
										cx,
										func() id.ContentURIString { return s.accountSnapshot().AvatarMXC },
										func() string { return state.AbbrFor(s.accountSnapshot().DisplayName) },
										func() int { return state.ColorIndexFor(string(s.accountSnapshot().UserID)) },
										uiPt(48), uiPt(999), uiPt(18),
									)
								},
								Else: func(cx *core.Scope) core.Node {
									return s.app.adwAvatar(
										cx,
										func() id.ContentURIString { return s.accountSnapshot().AvatarMXC },
										func() string { return state.AbbrFor(s.accountSnapshot().DisplayName) },
										func() int { return state.ColorIndexFor(string(s.accountSnapshot().UserID)) },
										uiPt(36), uiPt(999), uiPt(14),
									)
								},
							},
							core.View{
								Style: core.Style{FlexGrow: 1, FlexShrink: core.Shrink(1), FlexBasis: core.Pt(0), MinWidth: core.Pt(0), Gap: uiPt(2)},
								Children: []core.Node{
									core.Text{
										ContentFunc: func() string {
											if n := s.accountSnapshot().DisplayName; n != "" {
												return n
											}
											return locales.CommonUser(s.cx)
										},
										MaxLines: 1,
										StyleFunc: func() core.Style {
											sz := uiPt(core.Points(13.5))
											if mobile() {
												sz = uiPt(16)
											}
											return core.Style{FontSize: sz, FontWeight: core.FontWeightBold, Color: s.app.roles().Text}
										},
									},
									core.View{
										Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: uiPt(5), MinWidth: core.Pt(0)},
										Children: []core.Node{
											core.View{
												StyleFunc: func() core.Style {
													return core.Style{
														Width:        core.Pt(uiPt(6)),
														Height:       core.Pt(uiPt(6)),
														CornerRadius: uiPt(3),
														Background:   syncDotColor(s.app.roles()),
														FlexShrink:   core.NoShrink,
													}
												},
											},
											core.Text{
												ContentFunc: func() string {
													localpart := string(s.accountSnapshot().UserID)
													if idx := strings.IndexByte(localpart, ':'); idx > 0 {
														localpart = localpart[:idx]
													}
													return localpart
												},
												MaxLines: 1,
												StyleFunc: func() core.Style {
													sz := uiPt(core.Points(11.5))
													if mobile() {
														sz = uiPt(13)
													}
													return core.Style{FlexShrink: core.Shrink(1), MinWidth: core.Pt(0), FontFamily: s.app.effectiveMonoFontFamily(), FontSize: sz, Color: s.app.roles().TextMuted}
												},
											},
										},
									},
								},
							},
							core.Show{
								When: mobile,
								Then: func(cx *core.Scope) core.Node {
									return core.Icon{
										SVG: lucide.ChevronRight(),
										StyleFunc: func() core.Style {
											return core.Style{FontSize: uiPt(17), Color: s.app.roles().TextSubtle, FlexShrink: core.NoShrink}
										},
									}
								},
							},
						},
					},
					// Navigation categories
					core.Scroll{
						Style: core.Style{FlexGrow: 1, FlexShrink: core.Shrink(1), FlexBasis: core.Pt(0), MinHeight: core.Pt(0)},
						Children: []core.Node{
							core.View{
								StyleFunc: func() core.Style {
									gap := uiPt(core.Points(2))
									if mobile() {
										gap = uiPt(4)
									}
									return core.Style{Direction: core.Column, Gap: gap}
								},
								Children: navNodes,
							},
						},
					},
					// Bottom-left destructive Log Out
					core.View{
						Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: uiPt(6)},
						Children: []core.Node{
							core.View{
								Style: core.Style{FlexGrow: 1, FlexShrink: core.Shrink(1), FlexBasis: core.Pt(0)},
								Children: []core.Node{
									s.app.adwCompactButtonBusy(s.cx, func() string { return locales.CommonLogOut(s.cx) }, adwButtonDestructive, nil, s.app.loggingOut.Get, func() {
										s.app.logoutOpen.Set(true)
									}),
								},
							},
						},
					},
				},
			},
		},
	}
}

func (s *settingsState) refreshControl(cx *core.Scope, when func() bool, loading func() bool, label func(*core.Scope) string, refresh func()) core.Node {
	return core.Show{
		When: when,
		Then: func(cx *core.Scope) core.Node {
			return core.Show{
				When: loading,
				Then: func(cx *core.Scope) core.Node {
					return adwRowTrailingIcon(nsui.Spinner{Size: uiPt(14), LineWidth: uiPt(2), Tint: func() core.Color { return s.app.roles().Accent }})
				},
				Else: func(cx *core.Scope) core.Node {
					return s.app.adwIconButtonFunc(s.cx, lucide.RefreshCw, func() string { return label(s.cx) }, nil, refresh)
				},
			}
		},
	}
}

func (s *settingsState) buildContentPane(cx *core.Scope, compact bool) core.Node {
	settingsAnchorsKey.Provide(cx, &settingsAnchors{reveal: s.app.settingsReveal, flash: s.flash})
	return core.View{
		StyleFunc: func() core.Style {
			return core.Style{
				FlexGrow:   1,
				FlexShrink: core.Shrink(1),
				FlexBasis:  core.Pt(0),
				MinWidth:   core.Pt(0),
				MinHeight:  core.Pt(0),
				Direction:  core.Column,
				Background: s.app.roles().View,
			}
		},
		Children: []core.Node{
			// Right-pane header bar (48pt; clears floating close button on right when not in mobile mode)
			core.View{
				StyleFunc: func() core.Style {
					padLeft := uiPt(core.Points(20))
					if compact || s.showSettingsSubpage() {
						padLeft = uiPt(headerBackInset)
					}
					padRight := uiPt(core.Points(52))
					if s.app.isMobileLayout() {
						padRight = uiPt(16)
					}
					return core.Style{
						Height:         core.Pt(uiPt(headerBarHeight)),
						FlexShrink:     core.NoShrink,
						Direction:      core.Row,
						AlignItems:     core.AlignCenter,
						JustifyContent: core.JustifySpaceBetween,
						Padding:        core.Edges{Left: padLeft, Right: padRight},
						Gap:            uiPt(8),
					}
				},
				Children: []core.Node{
					core.View{
						Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: uiPt(6), FlexGrow: 1, MinWidth: core.Pt(0)},
						Children: []core.Node{
							core.Show{
								When: func() bool { return compact || s.showSettingsSubpage() },
								Then: func(cx *core.Scope) core.Node {
									return s.app.adwIconButtonFunc(cx, lucide.ArrowLeft, func() string { return locales.CommonBack(cx) }, nil, func() {
										if s.showPackPreview() {
											s.previewPack.Set(nil)
										} else if s.showMatrixEncryption() {
											s.matrixEncryptionOpen.Set(false)
										} else if s.currentSubpage() != "" {
											s.popSubpage()
										} else {
											s.compactShowPage.Set(false)
										}
									})
								},
							},
							core.Text{
								ContentFunc: func() string {
									if p := s.previewPack.Get(); s.showPackPreview() && p != nil {
										return p.Name
									}
									if s.showMatrixEncryption() {
										return locales.SettingsSecurityMatrixEncryption(cx)
									}
									if sub := s.currentSubpage(); sub != "" {
										return s.subpageTitle(cx, sub)
									}
									return s.sectionTitle(cx, s.activeSection())
								},
								MaxLines: 1,
								StyleFunc: func() core.Style {
									return core.Style{
										FlexGrow:   1,
										MinWidth:   core.Pt(0),
										FontSize:   uiPt(15),
										FontWeight: core.FontWeightBold,
										Color:      s.app.roles().Text,
									}
								},
							},
						},
					},
					s.refreshControl(s.cx, func() bool { return s.activeSection() == "account" && !s.showSettingsSubpage() }, s.accountLoading, locales.SettingsAccountRefresh, s.refreshAccountTab),
					s.refreshControl(s.cx, s.showDevices, s.app.ownDevices.loading.Get, locales.SettingsDevicesRefresh, s.refreshDevices),
					s.refreshControl(s.cx, s.showServer, s.serverView.loading.Get, locales.SettingsServerRefresh, func() {
						s.app.refreshServerInfo(s.cx, s.serverView)
					}),
					s.refreshControl(s.cx, s.showLocalSecuritySubpage, s.localSecurity.loading.Get, locales.SettingsSecurityRefresh, s.refreshLocalSecurity),
					core.Show{
						When: func() bool { return s.activeSection() == "development" },
						Then: func(cx *core.Scope) core.Node {
							btn := s.app.adwIconButtonFunc(
								cx,
								lucide.RotateCcw,
								func() string { return locales.SettingsDevReset(cx) },
								nil,
								s.app.resetDevelopmentSettings,
							)
							btn.TestID = "settings-dev-reset"
							btn.Role = core.RoleButton
							btn.Disabled = func() bool { return !s.developmentSettingsModified() }
							return btn
						},
					},
					core.Show{
						When: s.showFontPicker,
						Then: func(cx *core.Scope) core.Node {
							btn := s.app.adwIconButtonFunc(
								cx,
								lucide.RotateCcw,
								func() string { return locales.SettingsFontReset(cx) },
								nil,
								func() { s.setFontTargetValue(s.activeFontTarget(), "") },
							)
							btn.TestID = "settings-font-reset"
							btn.Role = core.RoleButton
							btn.Disabled = func() bool { return s.fontTargetValue(s.activeFontTarget()) == "" }
							return btn
						},
					},
					core.Show{
						When: s.showLicenseDetail,
						Then: func(cx *core.Scope) core.Node {
							return s.app.adwIconButtonFunc(
								cx,
								lucide.Copy,
								func() string { return locales.SettingsAboutCopyLicense(cx) },
								nil,
								func() {
									if doc := s.selectedLicense.GetUntracked(); doc != nil && doc.text != "" {
										cx.SetClipboard(doc.text)
										s.app.showToast(locales.SettingsAboutCopiedLicense(cx))
									}
								},
							)
						},
					},
				},
			},
			s.app.pushPopOverlay(
				cx,
				s.showSettingsSubpage,
				core.View{
					Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0), Direction: core.Column},
					Children: []core.Node{
						core.Dynamic(func(cx *core.Scope) core.Node {
							sec := s.activeSection()
							var page core.Node
							cx.Untrack(func() {
								for _, secDef := range settingsSections {
									if secDef.key == sec {
										if secDef.page != nil {
											page = secDef.page(s, cx)
										}
										return
									}
								}
								page = s.profilePage(cx)
							})
							if page == nil {
								return nil
							}
							return core.Scroll{
								// An ID per section keeps its scroll offset from passing to the next.
								TestID:   "settings-scroll-" + sec,
								Style:    core.Style{FlexGrow: 1, MinHeight: core.Pt(0)},
								Children: []core.Node{page},
							}
						}),
						core.Show{When: s.showStickersRoot, Then: s.stickersPage},
					},
				},
				func(cx *core.Scope) core.Node {
					return core.View{
						Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0), Direction: core.Column},
						Children: []core.Node{
							core.Show{When: s.showMatrixEncryption, Then: s.matrixEncryptionPage},
							core.Show{When: s.showCredentialStorage, Then: s.credentialStoragePage},
							core.Show{When: s.showDataEncryption, Then: s.dataEncryptionPage},
							core.Show{When: s.showTranslation, Then: func(cx *core.Scope) core.Node {
								return core.Scroll{Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0)}, Children: []core.Node{s.translationPage(cx)}}
							}},
							core.Show{When: s.showTranslationService, Then: s.translationServicePage},
							core.Show{When: s.showDevices, Then: func(cx *core.Scope) core.Node {
								return core.Scroll{Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0)}, Children: []core.Node{s.devicesPage(cx)}}
							}},
							core.Show{When: s.showServer, Then: func(cx *core.Scope) core.Node {
								return core.Scroll{Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0)}, Children: []core.Node{s.app.serverInfoPage(cx, s.serverView)}}
							}},
							core.Show{When: s.showPackPreview, Then: s.packPreviewPage},
							core.Show{When: s.showLicenses, Then: func(cx *core.Scope) core.Node {
								return core.Scroll{Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(0)}, Children: []core.Node{s.licensesPage(cx)}}
							}},
							core.Show{When: s.showFontPicker, Then: s.fontPickerPage},
							core.Show{When: s.showLicenseDetail, Then: s.licenseDetailPage},
							core.Show{When: s.showStorageChats, Then: s.storageChatsPage},
							core.Show{When: s.showStorageHistoryChats, Then: s.storageHistoryChatsPage},
							core.Show{When: s.showMediaFormats, Then: s.mediaFormatsPage},
						},
					}
				},
			),
		},
	}
}

func (s *settingsState) currentSubpage() string {
	if s.subpages == nil {
		return ""
	}
	stack := s.subpages.Get()
	if len(stack) == 0 {
		return ""
	}
	top := stack[len(stack)-1]
	sec := s.activeSection()
	switch top {
	case "translation", "translation-service":
		if sec == "general" {
			return top
		}
	case "devices", "server":
		if sec == "account" {
			return top
		}
	case "licenses", "license-detail":
		if sec == "about" {
			return top
		}
	case subpageFontInterface, subpageFontChat, subpageFontMonospace:
		if sec == "interface" {
			return top
		}
	case "storage-chats", "storage-history-chats":
		if sec == "storage" {
			return top
		}
	case subpageCredentialStorage, subpageDataEncryption:
		if sec == "privacy" {
			return top
		}
	case subpageMediaFormats:
		if sec == "development" {
			return top
		}
	}
	return ""
}

func (s *settingsState) pushSubpage(key string) {
	if s.subpages == nil || key == "" {
		return
	}
	stack := s.subpages.GetUntracked()
	if len(stack) > 0 && stack[len(stack)-1] == key {
		return
	}
	next := make([]string, len(stack)+1)
	copy(next, stack)
	next[len(stack)] = key
	s.subpages.Set(next)
}

func (s *settingsState) popSubpage() {
	if s.subpages == nil {
		return
	}
	stack := s.subpages.GetUntracked()
	if len(stack) == 0 {
		return
	}
	if stack[len(stack)-1] == "license-detail" {
		s.selectedLicense.Set(nil)
	}
	if len(stack) == 1 {
		s.subpages.Set(nil)
		return
	}
	next := make([]string, len(stack)-1)
	copy(next, stack[:len(stack)-1])
	s.subpages.Set(next)
}

func (s *settingsState) clearSubpages() {
	if s.subpages != nil {
		s.subpages.Set(nil)
	}
	s.matrixEncryptionOpen.Set(false)
	s.previewPack.Set(nil)
	s.selectedLicense.Set(nil)
}

func (s *settingsState) showTranslation() bool {
	return s.activeSection() == "general" && s.currentSubpage() == "translation"
}

func (s *settingsState) showTranslationService() bool {
	return s.activeSection() == "general" && s.currentSubpage() == "translation-service"
}

func (s *settingsState) showDevices() bool {
	return s.activeSection() == "account" && s.currentSubpage() == "devices"
}

func (s *settingsState) showServer() bool {
	return s.activeSection() == "account" && s.currentSubpage() == "server"
}

func (s *settingsState) showLicenses() bool {
	return s.activeSection() == "about" && s.currentSubpage() == "licenses"
}

func (s *settingsState) showLicenseDetail() bool {
	return s.activeSection() == "about" && s.currentSubpage() == "license-detail" && s.selectedLicense.Get() != nil
}

func (s *settingsState) subpageTitle(cx *core.Scope, key string) string {
	switch key {
	case "translation":
		return locales.TranslationTitle(cx)
	case "translation-service":
		return locales.TranslationService(cx)
	case "devices":
		return locales.SettingsTabDevices(cx)
	case "server":
		return locales.SettingsTabServer(cx)
	case "licenses":
		return locales.SettingsAboutLicense(cx)
	case "license-detail":
		return s.licenseEntryTitle(cx, s.selectedLicense.Get())
	case subpageFontInterface:
		return locales.SettingsFontInterface(cx)
	case subpageFontChat:
		return locales.SettingsFontChat(cx)
	case subpageFontMonospace:
		return locales.SettingsFontMonospace(cx)
	case "storage-chats":
		return locales.SettingsStorageChats(cx)
	case "storage-history-chats":
		return locales.SettingsStorageGroupHistory(cx)
	case subpageCredentialStorage:
		return locales.SettingsSecurityLocalCredentials(cx)
	case subpageDataEncryption:
		return locales.SettingsSecurityLocalEncryption(cx)
	case subpageMediaFormats:
		return locales.SettingsDevMediaFormats(cx)
	default:
		return s.sectionTitle(cx, s.activeSection())
	}
}

func (s *settingsState) showSettingsSubpage() bool {
	return s.showMatrixEncryption() || s.showPackPreview() || s.currentSubpage() != ""
}

func (s *settingsState) sectionTitle(cx *core.Scope, sec string) string {
	for _, def := range settingsSections {
		if def.key == sec {
			return def.label(locales.For(cx))
		}
	}
	return locales.SettingsTabProfile(cx)
}

// logOut logs out the active account (or cancels a pending add-account flow),
// then runs done and shows a toast.
func (a *App) logOut(cx *core.Scope, done func()) {
	a.logOutAccount(cx, "", done)
}

func (a *App) logOutSingle(cx *core.Scope, done func()) {
	if a.matrix == nil || a.loggingOut.Get() {
		return
	}
	a.loggingOut.Set(true)
	svc := a.matrix
	go func() {
		_ = svc.Logout(context.Background())
		cx.Post(func() {
			a.loggingOut.Set(false)
			if done != nil {
				done()
			}
			a.showToast(locales.CommonLoggedOut(cx))
		})
	}()
}

func (s *settingsState) closePopup() {
	s.editingName.Set(false)
	s.timeZoneErr.Set("")
	s.timeZoneDirty = false
	s.compactShowPage.Set(false)
	s.app.settingsOpen.Set(false)
}

// singlePaneLayout reports whether settings shows one pane at a time (mobile
// and narrow layout modes).
func (s *settingsState) singlePaneLayout() bool {
	return s.app.isSinglePane()
}

// back steps out of the settings dialog's inner pages: previews and
// subpages first, then a single-pane section's content back to the section
// list. It returns false at the dialog's root, where back closes it.
func (s *settingsState) back() bool {
	switch {
	case s.showPackPreview():
		s.previewPack.Set(nil)
	case s.showMatrixEncryption():
		s.matrixEncryptionOpen.Set(false)
	case s.currentSubpage() != "":
		s.popSubpage()
	case s.compactShowPage.GetUntracked() && s.singlePaneLayout():
		s.compactShowPage.Set(false)
	default:
		return false
	}
	return true
}

func (s *settingsState) selectSection(key string) {
	s.clearSubpages()
	s.app.settingsTab.Set(key)
	s.compactShowPage.Set(true)
}

func (a *App) settingsDialog(cx *core.Scope) core.Node {
	s := newSettingsState(cx, a)
	s.installEffects()

	singlePane := core.NewMemo(cx, s.singlePaneLayout)

	return a.adwPopup(cx, adwPopupSpec{
		Open: a.settingsOpen.Get,
		OnOpenChange: func(open bool, _ base.Reason) {
			if !open {
				s.closePopup()
				return
			}
			a.settingsOpen.Set(true)
			s.syncProfileInputs()
			s.resetStorageUsage()
			s.resetSystemFonts()
		},
		OnBack:           s.back,
		LabelFunc:        func() string { return locales.SidebarAccountSettings(cx) },
		Width:            uiPt(680),
		Height:           uiPt(520),
		Immersive:        true,
		CustomMobileBack: true,
		MobileFullScreen: true,
		Body: []core.Node{
			core.Dynamic(func(cx *core.Scope) core.Node {
				compact := singlePane.Get()
				var body core.Node
				cx.Untrack(func() {
					if compact {
						body = a.pushPopOverlay(
							cx,
							s.compactShowPage.Get,
							s.buildSidebar(cx, true),
							func(cx *core.Scope) core.Node { return s.buildContentPane(cx, true) },
						)
						return
					}
					body = core.View{
						Style: core.Style{
							FlexGrow:  1,
							MinHeight: core.Pt(0),
							Direction: core.Row,
						},
						Children: []core.Node{
							s.buildSidebar(cx, false),
							s.buildContentPane(cx, false),
						},
					}
				})
				return body
			}),
		},
	})
}

// refreshOwnBanner fetches the account's profile banner into the store.
func (s *settingsState) refreshOwnBanner() {
	if s.app.matrix == nil {
		return
	}
	uid := s.accountSnapshot().UserID
	go s.app.matrix.GetUserBanner(context.Background(), uid)
}

func (s *settingsState) pickBanner() {
	if s.uploadingBanner.Get() || s.app.matrix == nil || !s.serverCaps().CanSetBanner {
		return
	}
	pickImageFiles(s.cx, locales.SettingsChooseBannerTitle(s.cx), locales.CommonSelect(s.cx), func(files []core.File, err error) {
		if err != nil {
			s.app.showErrorToast(err, locales.SettingsUpdateBannerFailed(s.cx, formatMatrixError(locales.For(s.cx), err)))
			return
		}
		if len(files) == 0 || files[0].Path == "" {
			return
		}
		f := files[0]
		s.uploadingBanner.Set(true)
		svc := s.app.matrix
		go func() {
			defer removePickedFile(f)
			uErr := svc.SetOwnBanner(context.Background(), f.Path, f.Name, f.MIME)
			s.cx.Post(func() {
				s.uploadingBanner.Set(false)
				if uErr != nil {
					s.app.showErrorToast(uErr, locales.SettingsUpdateBannerFailed(s.cx, formatMatrixError(locales.For(s.cx), uErr)))
					return
				}
				s.app.showToast(locales.SettingsBannerUpdated(s.cx))
			})
		}()
	})
}

func (s *settingsState) clearBanner() {
	if s.uploadingBanner.Get() || s.app.matrix == nil {
		return
	}
	s.uploadingBanner.Set(true)
	svc := s.app.matrix
	go func() {
		err := svc.ClearOwnBanner(context.Background())
		s.cx.Post(func() {
			s.uploadingBanner.Set(false)
			if err != nil {
				s.app.showErrorToast(err, locales.SettingsRemoveBannerFailed(s.cx, formatMatrixError(locales.For(s.cx), err)))
				return
			}
			s.app.showToast(locales.SettingsBannerRemoved(s.cx))
		})
	}()
}
