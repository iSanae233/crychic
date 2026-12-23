// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"

	"crychic"
	"crychic/internal/applog"
	"crychic/internal/config"
	"crychic/internal/custody"
	"crychic/internal/dbguard"
	"crychic/internal/matrix"
	"crychic/internal/netfault"
	"crychic/internal/netproxy"
	"crychic/internal/profiling"
	"crychic/internal/rtc"
	"crychic/internal/state"
	"crychic/internal/translation/offline"
	"crychic/internal/ui"
	"crychic/internal/uiprof"
	"crychic/internal/update"
)

func main() {
	logLevelFlag := flag.String("log-level", "", "log level: trace, debug, info, warn or error (or set CRYCHIC_LOG_LEVEL)")
	diagnosticFlag := flag.Bool(ui.DiagnosticFlag, false, "start in diagnostic mode: detailed logs and performance recording")
	flag.Parse()
	mobile := isMobileTarget()
	diagnostic := *diagnosticFlag && !mobile

	// nsgo names the app's directories and its one-copy lock by its ID,
	// which only the nsgo tool and the Nix build set. Without one every
	// copy would run unlocked over a directory other apps share.
	if core.App().ID == "" {
		fmt.Fprintln(os.Stderr, "crychic: built without an app ID; build with nsgo or Nix")
		os.Exit(1)
	}

	levelOverride := cmp.Or(*logLevelFlag, os.Getenv("CRYCHIC_LOG_LEVEL"))
	level, levelErr := startLogLevel(levelOverride, diagnostic)
	zerolog.TimeFieldFormat = "2006-01-02T15:04:05.000Z07:00"
	logFile := &applog.File{}
	log := zerolog.New(zerolog.MultiLevelWriter(zerolog.ConsoleWriter{Out: os.Stderr}, logFile)).
		With().
		Timestamp().
		Logger()
	// The global level, not a per-logger one, so copies already handed to
	// subsystems follow runtime changes.
	zerolog.SetGlobalLevel(level)
	// Fall back to log when callers pass a context without a logger, so
	// hicli and mautrix zerolog.Ctx(ctx) diagnostics are not dropped.
	zerolog.DefaultContextLogger = &log
	zlog.Logger = log
	applog.RouteStdlib(log)
	rtc.SetLogger(log)
	if levelErr != nil {
		log.Warn().Err(levelErr).Msg("Ignoring invalid log level")
	}

	var (
		dirs        config.Dirs
		prof        *uiprof.Recorder
		profileRec  *profiling.Recorder
		settingsDB  *config.SettingsDB
		overrides   *config.OverridesWatcher
		prefsStore  *config.PrefsStore
		app         *ui.App
		accounts    *matrix.AccountManager
		stopSignals func()
		initErr     error
		startupWG   sync.WaitGroup
		stopStartup context.CancelFunc
	)

	var updates bool
	if !mobile {
		var err error
		updates, err = update.Configure()
		if err != nil {
			log.Error().Err(err).Msg("Failed to configure updates")
		}
	}

	// nsgo.Run claims the app first (nsgo.yaml's single_instance: strict), so
	// a launch that hands off to the running copy, or quits beside it, never
	// reaches what follows, which opens the app's files.
	nsgo.Run(func(cx *core.Scope) {
		dirs = config.Dirs{Config: cx.ConfigDir(), Data: cx.DataDir(), Cache: cx.CacheDir(), Logs: cx.LogsDir()}
		if err := config.EnsureDirs(dirs); err != nil {
			initErr = fmt.Errorf("create the app's directories: %w", err)
			cx.Quit()
			return
		}

		if !mobile {
			stopSignals = quitOnSignal(cx, log)
		}

		unfinishedLogs, err := applog.Unfinished(dirs.Logs)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to read how the last launch ended")
		}
		if err := applog.Prune(dirs.Logs); err != nil {
			log.Warn().Err(err).Str("dir", dirs.Logs).Msg("Failed to remove old log files")
		}
		if path, err := logFile.Open(dirs.Logs, time.Now()); err != nil {
			log.Warn().Err(err).Str("dir", dirs.Logs).Msg("Failed to open log file")
		} else {
			log.Info().
				Str("path", path).
				Str("version", crychic.Version).
				Str("platform", runtime.GOOS+"/"+runtime.GOARCH).
				Msg("Logging to file")
		}

		blockOnDowngrade := func(err error, onContinue func()) bool {
			info, ok := ui.DowngradeInfoFromError(err, crychic.Version)
			if !ok {
				return false
			}
			log.Error().Err(err).Msg("Refusing to start with an older Crychic build")
			nsgo.SetMainView(cx, ui.DowngradeBlockedView(info, cx.Quit, onContinue))
			return true
		}

		appBuild := core.App().Build
		continued := false
		continueStartup := func() {
			if continued {
				return
			}
			continued = true

			var err error
			settingsDB, err = config.OpenSettingsDB(dirs.Data)
			if err != nil {
				if blockOnDowngrade(err, nil) {
					return
				}
				initErr = fmt.Errorf("open the settings: %w", err)
				cx.Quit()
				return
			}
			prefsStore, err = config.OpenPrefsStore(context.Background(), settingsDB, dirs.Config, func(err error) {
				log.Warn().Err(err).Msg("Ignoring saved setting")
			})
			if err != nil {
				if blockOnDowngrade(err, nil) {
					return
				}
				initErr = fmt.Errorf("read the settings: %w", err)
				cx.Quit()
				return
			}
			prefsStore.SetErrorHandler(func(err error) {
				log.Warn().Err(err).Msg("Failed to save preferences")
			})
			overrides = config.NewOverridesWatcher(dirs.Config)
			logOverrides(log, overrides.Status())
			overrides.Subscribe(func(o config.Overrides) { prefsStore.SetOverrides(o.Device) })
			prefs := prefsStore.Get()
			if levelOverride == "" && prefs.LogLevel != "" {
				if saved, err := startLogLevel(prefs.LogLevel, diagnostic); err != nil {
					log.Warn().Err(err).Msg("Ignoring invalid saved log level")
				} else {
					zerolog.SetGlobalLevel(saved)
				}
			}
			if !mobile {
				desktop.SetMainWindowFrame(cx, core.WindowFrame{
					X:      core.Points(prefs.WindowX),
					Y:      core.Points(prefs.WindowY),
					Move:   prefs.WindowPlaced,
					Width:  core.Points(prefs.WindowWidth),
					Height: core.Points(prefs.WindowHeight),
				})
				desktop.SetMainWindowMaximized(cx, prefs.WindowMaximized)
			}

			if diagnostic {
				log.Info().Msg("Starting in diagnostic mode")
				var pErr error
				prof, pErr = uiprof.Open(dirs.Cache)
				if pErr != nil {
					log.Warn().Err(pErr).Msg("Failed to open UI trace recorder")
				} else {
					log.Info().Str("path", prof.Path()).Msg("UI trace recording enabled")
				}
				profileRec, pErr = profiling.Start(profiling.Dir(dirs.Cache), profiling.AllKinds)
				if pErr != nil {
					log.Warn().Err(pErr).Msg("Failed to start profile recording")
				} else {
					log.Info().Msg("Profile recording started")
				}
			}

			if updates {
				update.SubscribeOnce(cx, prefsStore)
			}

			secrets := cx.Secrets()
			secrets.Service = "crychic.moe"
			proxyRouter := netproxy.NewRouter()
			var proxyPassword string
			if prefs.Proxy.Mode == config.ProxyModeManual && prefs.Proxy.CredentialID != "" {
				if password, _, err := secrets.Get(prefs.Proxy.CredentialID); err != nil {
					log.Warn().Err(err).Msg("Failed to read proxy password")
				} else {
					proxyPassword = password
				}
			}
			proxyRouter.Apply(prefs.Proxy, proxyPassword)
			netproxy.InstallDefault(proxyRouter)
			netfault.WrapDefaultTransport()

			store := state.NewStore()
			app = ui.NewApp(dirs, prefsStore, store)
			app.SetOverrides(overrides)
			app.SetProfiler(prof)
			if diagnostic {
				app.SetDiagnosticMode(profileRec)
			}
			if report := lastExitReport(cx, log, unfinishedLogs, mobile); shouldOfferExitReport(report, mobile) {
				app.SetExitReport(report)
			}

			app.SetProxySecrets(secrets)
			app.SetTranslationSecrets(secrets)
			offlineModelsDir := filepath.Join(dirs.Data, "translation-models")
			offlineRuntime := offline.NewRuntime(offline.RuntimeConfig{ModelsDir: offlineModelsDir})
			offlineCatalog := offline.NewCatalog(offline.CatalogConfig{
				Root:     offlineModelsDir,
				OnChange: offlineRuntime.Reset,
			})
			cx.Cleanup(offlineRuntime.Close)
			app.SetOfflineTranslation(offlineCatalog, offlineRuntime)
			startupCtx, cancelStartup := context.WithCancel(context.Background())
			stopStartup = cancelStartup
			startupWG.Go(func() { overrides.Run(startupCtx, func(st config.OverridesStatus) { logOverrides(log, st) }) })
			cx.Cleanup(cancelStartup)
			initializing := false
			initialize := func() {
				if initializing || startupCtx.Err() != nil {
					return
				}
				initializing = true
				app.SetStartupMigration(custody.PendingStartupMigration(context.Background(), settingsDB))
				startupWG.Go(func() {
					mgr := matrix.NewAccountManager(dirs, prefsStore, log, secrets)
					mgr.SetOverrides(overrides)
					err := mgr.LoadLocal(startupCtx)
					var loginErr error
					if err == nil && mgr.AccountCount() == 0 {
						_, err = mgr.EnsureLoginSession(startupCtx)
						if errors.Is(err, custody.ErrDatabaseEncryptionUnavailable) {
							// The login page can resolve this one.
							err, loginErr = nil, err
						}
					}
					if startupCtx.Err() != nil {
						mgr.FlushAndStop()
						return
					}
					downgradeInfo, isDowngrade := ui.DowngradeInfoFromError(err, crychic.Version)
					if err != nil {
						mgr.FlushAndStop()
						if isDowngrade {
							log.Error().Err(err).Msg("Refusing to open local data from a newer Crychic build")
							cancelStartup()
						} else {
							log.Warn().Err(err).Msg("Failed to unlock local data")
						}
					}
					if err == nil {
						if wmErr := config.AdvanceBuildWatermark(startupCtx, dirs.Data, settingsDB, appBuild, crychic.Version); wmErr != nil {
							log.Warn().Err(wmErr).Msg("Failed to record build high-water mark")
						}
						accounts = mgr
					}
					cx.Post(func() {
						initializing = false
						if err != nil {
							if isDowngrade {
								app.SetStartupDowngrade(downgradeInfo)
								return
							}
							app.SetStartupError()
							return
						}
						app.BindAccountManager(mgr)
						app.SetLoginSessionError(loginErr)
						app.SetStartupMigration("")
						app.SetStartupReady()
						app.NotifyStateChanged()
						prof.Record(uiprof.ActorUI, "startup.local_db_loaded", "", nil)
						mgr.Start(startupCtx)
					})
				})
			}
			app.SetStartupMigration(custody.PendingStartupMigration(context.Background(), settingsDB))
			app.SetStartupPending()
			app.SetStartupRetry(func() {
				app.SetStartupLoading()
				initialize()
			})
			nsgo.SetMainView(cx, app.Root)
			if !mobile {
				app.InstallTray(cx)
			}
			cx.Post(initialize)
		}

		if err := config.CheckBuildWatermark(context.Background(), dirs.Data, appBuild, crychic.Version); err != nil {
			var appErr *dbguard.AppDowngradeError
			var onContinue func()
			if errors.As(err, &appErr) {
				onContinue = func() {
					// Defer onto the app scope so cleanups, effects, and window handlers
					// registered by continueStartup outlive DowngradeBlockedView's button scope.
					cx.Post(func() {
						if continued {
							return
						}
						log.Warn().
							Str("current_build", appErr.CurrentBuild).
							Str("recorded_build", appErr.RecordedBuild).
							Msg("Bypassing build downgrade guard for this launch")
						continueStartup()
					})
				}
			}
			if blockOnDowngrade(err, onContinue) {
				return
			}
			initErr = fmt.Errorf("check build watermark: %w", err)
			cx.Quit()
			return
		}
		continueStartup()
	})

	if stopStartup != nil {
		stopStartup()
	}
	startupWG.Wait()
	if stopSignals != nil {
		stopSignals()
	}
	if initErr == nil && app != nil && !app.IsStartupDowngraded() {
		app.SnapshotActiveAnchor()
	}
	if accounts != nil {
		accounts.FlushAndStop()
	}
	if prefsStore != nil {
		prefsStore.Flush()
	}
	if err := settingsDB.Close(); err != nil {
		log.Warn().Err(err).Msg("Failed to close the settings")
	}
	stopProfile := profileRec.Stop
	if app != nil {
		stopProfile = app.StopProfileRecording
	}
	if err := stopProfile(); err != nil {
		log.Warn().Err(err).Msg("Failed to save profile recording")
	} else if profileRec != nil {
		log.Info().Str("path", profiling.LatestDir(profiling.Dir(dirs.Cache))).Msg("Profile recording saved")
	}
	if prof != nil {
		counts, anomalies := prof.Summary()
		_ = prof.Close()
		log.Info().
			Str("path", prof.Path()).
			Interface("counts", counts).
			Interface("anomalies", anomalies).
			Msg("UI trace saved")
	}
	if initErr != nil {
		log.Error().Err(initErr).Msg("Failed to start Crychic")
	}
	_ = logFile.Close()
	if initErr != nil {
		os.Exit(1)
	}
}

// isMobileTarget reports whether this build targets a mobile platform,
// where desktop window, tray, update and signal handling do not apply.
func isMobileTarget() bool {
	return runtime.GOOS == "android" || runtime.GOOS == "ios"
}

// quitOnSignal asks nsgo to quit cleanly on termination signals so preferences,
// read positions, and the running marker flush before exit. A second signal
// restores the default handler so a hung shutdown can still be killed.
// startLogLevel parses name, "" meaning info. Diagnostic mode raises the
// level to at least debug. An invalid name yields info and the parse error.
func startLogLevel(name string, diagnostic bool) (zerolog.Level, error) {
	level, err := zerolog.ParseLevel(strings.ToLower(strings.TrimSpace(cmp.Or(name, "info"))))
	if err != nil {
		level = zerolog.InfoLevel
	}
	if diagnostic {
		level = min(level, zerolog.DebugLevel)
	}
	return level, err
}

func quitOnSignal(cx *core.Scope, log zerolog.Logger) func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		select {
		case sig := <-ch:
			signal.Stop(ch)
			log.Info().Stringer("signal", sig).Msg("Received termination signal, quitting")
			cx.Post(cx.Quit)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

// shouldOfferExitReport reports whether report should prompt the user about
// an unexpected exit. On mobile, OS background kills and task removals are
// normal and leave the running log marker behind, so only actual crash traces
// trigger the prompt (while still bundling any unfinished logs with them).
func shouldOfferExitReport(report applog.ExitReport, mobile bool) bool {
	if mobile {
		return len(report.Crashes) > 0
	}
	return len(report.Crashes) > 0 || len(report.Logs) > 0
}

// lastExitReport gathers what the last launch left when it crashed or was
// killed: its unfinished log, and the crash traces nsgo kept, which it
// acknowledges so the next launch does not offer them again. Development
// builds keep no traces.
func lastExitReport(cx *core.Scope, log zerolog.Logger, logs []string, mobile bool) applog.ExitReport {
	report := applog.ExitReport{Logs: logs}
	if !mobile && len(logs) > 0 {
		log.Warn().Strs("logs", logs).Msg("Last launch did not exit cleanly")
	}
	if core.App().Development {
		return report
	}
	crashes, err := cx.CrashReports()
	if err != nil {
		log.Warn().Err(err).Msg("Failed to list crash reports")
	}
	for _, c := range crashes {
		text, err := readCrash(c)
		if err != nil {
			log.Warn().Err(err).Time("crash_time", c.Time).Msg("Failed to read crash report")
			continue
		}
		log.Warn().Time("crash_time", c.Time).Str("kind", c.Kind).Str("crash_version", c.Version).Msg("Last launch crashed")
		report.Crashes = append(report.Crashes, applog.Crash{Time: c.Time, Text: text})
		if err := c.Acknowledge(); err != nil {
			log.Warn().Err(err).Msg("Failed to remove crash report")
		}
	}
	return report
}

// maxCrashBytes bounds a trace kept in memory; a trace of every goroutine
// stays far below it.
const maxCrashBytes = 4 << 20

func readCrash(c core.CrashReport) ([]byte, error) {
	rc, err := c.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	header := fmt.Sprintf("Version: %s\nBuild: %s\nPlatform: %s\nKind: %s\nTime: %s\n\n",
		c.Version, c.Build, c.Platform, c.Kind, c.Time.Format(time.RFC3339))
	body, err := io.ReadAll(io.LimitReader(rc, maxCrashBytes))
	return append([]byte(header), body...), err
}

// logOverrides records what settings.json sets, so a settings file that does
// not apply can be told from one that does.
func logOverrides(log zerolog.Logger, st config.OverridesStatus) {
	switch {
	case st.Err != nil:
		log.Warn().Err(st.Err).Str("path", st.Path).Msg("Ignoring settings file that cannot be read")
	case st.Found:
		ev := log.Info()
		if len(st.Skipped) > 0 {
			ev = log.Warn().Errs("skipped", st.Skipped)
		}
		ev.Str("path", st.Path).Int("applied", st.Applied).Msg("Read settings file")
	}
}
