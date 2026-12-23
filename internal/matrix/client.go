// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package matrix

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"crychic/internal/hicli/database"
	"crychic/internal/matrix/conn"
	"crychic/internal/matrix/identity"
	"crychic/internal/matrix/media"
	"crychic/internal/matrix/presence"
	"crychic/internal/matrix/roomstate"
	"crychic/internal/matrix/trust"

	"github.com/rs/zerolog"
	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix/id"

	"crychic/internal/hicli"

	"crychic/internal/cache"
	"crychic/internal/config"
	"crychic/internal/custody"
	"crychic/internal/dbguard"
	"crychic/internal/matrix/calls"
	"crychic/internal/matrix/delayed"
	"crychic/internal/matrix/sticky"
	"crychic/internal/netfault"
	"crychic/internal/netproxy"
	"crychic/internal/secretstore"
	"crychic/internal/state"
)

// Service manages Matrix synchronization, encryption, and actions for the UI state.
type Service struct {
	// scansQRCodes says this device has a camera that reads QR codes.
	scansQRCodes     bool
	dirs             config.Dirs
	prefs            *config.AccountPrefsStore
	prefsUnsub       func()
	onSessionExpired func(context.Context, id.UserID) error
	log              zerolog.Logger
	store            *state.Store
	cache            *cache.Store
	sqlDB            *sql.DB
	client           *hicli.HiClient
	secrets          secretstore.Store
	// databaseKeys loads the keys for the database that replaces the current
	// one on logout. It returns none when openClient finds the key itself.
	databaseKeys func(context.Context) (custody.Keys, error)

	identity *identity.Client
	// policyDiscovery replaces the policy server key lookup in tests.
	policyDiscovery *policyServerDiscovery

	localCredentialProtection atomic.Uint32
	conn                      *conn.Connection
	// sessionEnded is set when the server stops accepting this account's
	// token; the account keeps its data until the user signs in again.
	sessionEnded atomic.Bool
	// stopped is set by Stop and LogoutAndClose; Start refuses afterwards.
	stopped atomic.Bool
	// onRestart starts the service again after signing in again, under the
	// lifecycle of whoever owns it. Guarded by mu.
	onRestart func()

	media *media.Manager

	onChange        func()
	onSessionState  func(raw any)
	onSessionReload func(ctx context.Context)
	onSessionStart  func(ctx context.Context) error
	notifications   *notificationQueue

	// pushRulesMu serializes multi-request push rule writes so that two quick
	// changes to one room cannot interleave into a mixed rule set.
	pushRulesMu         sync.Mutex
	invitePermMu        sync.Mutex
	ignoreMu            sync.Mutex
	ignored             ignoredSet
	mediaPreviews       mediaPreviews
	imagePackWatchMu    sync.Mutex
	personalImagePackMu sync.Mutex

	imagePackDiscoveryRevision atomic.Uint64
	imagePackWatchConfirmed    atomic.Pointer[jsontext.Value]

	// pollRefreshMu keeps a recount that read older votes from replacing a newer one.
	pollRefreshMu sync.Mutex
	// spaceOrderMu serializes rail reorders; spaceOrders holds each space's
	// MSC3230 orders by event type and is guarded by the store lock.
	spaceOrderMu sync.Mutex
	spaceOrders  map[id.RoomID]spaceOrderPrefs

	// lastNeverSendUnverified tracks the applied key-sharing preference so
	// outbound session rotation runs only on change, not on every Save.
	lastNeverSendUnverified atomic.Bool

	scheduled scheduledCheck

	recentEmoji recentEmoji

	// loggingOut makes Logout single-flight. A second caller returns at once
	// instead of waiting, because hicli calls Logout via LogoutFunc from inside
	// the sync that the running Logout is stopping.
	loggingOut atomic.Bool

	// sticky holds the rooms' MSC4354 sticky events.
	sticky    *sticky.Tracker
	calls     *calls.Calls
	roomState *roomstate.Cache
	view      viewState
	trust     *trust.Trust
	presence  *presence.Presence
	timeline  timeline

	mu                     sync.Mutex
	initialLoaded          bool
	plMutMu                sync.Mutex
	spaceHierarchyFetched  map[id.RoomID]time.Time
	spaceHierarchyInflight map[id.RoomID]bool
	caps                   capabilities
	profiles               profileCache
	linkPreviews           linkPreviews
	imagePacks             imagePackCache
}

// NewService opens the local database and initializes the Matrix client.
func NewService(dirs config.Dirs, log zerolog.Logger, store *state.Store, cacheStore *cache.Store, onChange func(), secrets ...secretstore.Store) (*Service, error) {
	var vault secretstore.Store
	if len(secrets) > 0 {
		vault = secrets[0]
	}
	return newService(custody.Keys{}, dirs, log, store, cacheStore, onChange, vault, false)
}

func newService(keys custody.Keys, dirs config.Dirs, log zerolog.Logger, store *state.Store, cacheStore *cache.Store, onChange func(), secrets secretstore.Store, scansQRCodes bool) (*Service, error) {
	svc := &Service{
		scansQRCodes:           scansQRCodes,
		dirs:                   dirs,
		log:                    log,
		store:                  store,
		cache:                  cacheStore,
		onChange:               onChange,
		notifications:          newNotificationQueue(),
		spaceHierarchyFetched:  make(map[id.RoomID]time.Time),
		spaceHierarchyInflight: make(map[id.RoomID]bool),
		caps:                   capabilities{value: defaultServerCapabilities()},
	}
	svc.initFeatures()
	svc.recentEmoji.debouncer = newDebouncer(&svc.recentEmoji.mu)
	svc.onSessionState = svc.handleEvent
	svc.onSessionReload = svc.reloadSession
	svc.onSessionStart = svc.Start
	svc.secrets = secrets
	svc.databaseKeys = svc.systemKeys
	if err := svc.openClient(context.Background(), keys); err != nil {
		return nil, err
	}
	return svc, nil
}

// NewLocalService returns a client-less Service sharing store, for local
// view-state writes (read position, scroll anchor, focused timeline, failed
// send dismissal) when no homeserver service is bound.
func NewLocalService(store *state.Store) *Service {
	svc := &Service{store: store}
	svc.initFeatures()
	return svc
}

// initFeatures builds the features that outlive a session. They look the client
// up on each use, because Logout replaces it.
func (s *Service) initFeatures() {
	client := func() *hicli.HiClient { return s.client }
	prefs := func() *config.AccountPrefsStore { return s.prefs }
	s.caps.client = client
	s.caps.log = s.log
	s.caps.onForcedForget = s.purgeArchivedRooms
	s.caps.onChanged = func(c ServerCapabilities) {
		s.media.SetUploadSizeLimit(c.UploadSizeLimit)
		if c.Loaded {
			s.notify()
		}
	}
	s.roomState = roomstate.New(client)
	s.conn = conn.New(connHost{s}, client, s.store, s.log)
	s.trust = trust.New(trustHost{s}, client, s.store, s.log)
	s.presence = presence.New(presenceHost{s}, client, s.store, prefs, s.log)
	s.identity = identity.New(identityHost{s}, client, s.store, s.log)
	s.sticky = sticky.New(client, s.ignored.has)
	s.calls = calls.New(callHost{s}, client, s.store, prefs, s.log, s.sticky, s.roomState)
}

func (s *Service) Conn() *conn.Connection {
	if s == nil {
		return nil
	}
	return s.conn
}

type connHost struct{ *Service }

func (h connHost) Notify()    { h.notify() }
func (h connHost) Recovered() { h.media.ClearTransientFailures() }
func (h connHost) Started(ctx context.Context) {
	go h.presence.Start(ctx)
	go h.caps.Fetch(ctx)
}
func (h connHost) SessionExpired(ctx context.Context) { _ = h.handleSessionExpired(ctx) }
func (h connHost) AwaitingSecrets(ctx context.Context) bool {
	return h.client != nil && h.client.IsAwaitingVerificationSecrets(ctx)
}

// Trust returns the account's verification and encryption identity.
func (s *Service) Trust() *trust.Trust { return s.trust }

// Presence returns the account's presence and typing.
func (s *Service) Presence() *presence.Presence {
	if s == nil {
		return nil
	}
	return s.presence
}

type presenceHost struct{ s *Service }

func (h presenceHost) Notify()               { h.s.notify() }
func (h presenceHost) Offline() bool         { return h.s.conn.Offline() }
func (h presenceHost) SessionEnded() bool    { return h.s.sessionEnded.Load() }
func (h presenceHost) ActiveRoom() id.RoomID { return h.s.ActiveRoom() }

type trustHost struct{ s *Service }

func (h trustHost) Notify()                                 { h.s.notify() }
func (h trustHost) StoreLocalAccount(acc *database.Account) { h.s.storeLocalAccount(acc) }
func (h trustHost) LoggingOut() bool                        { return h.s.loggingOut.Load() }
func (h trustHost) ScansQRCodes() bool                      { return h.s.scansQRCodes }
func (h trustHost) IsIgnored(userID id.UserID) bool         { return h.s.ignored.has(userID) }
func (h trustHost) Reload(ctx context.Context) {
	if h.s.onSessionReload != nil {
		h.s.onSessionReload(ctx)
	}
}

func (h trustHost) UpdateAccountData(ctx context.Context, typ string, build func(jsontext.Value) (any, bool, error)) error {
	return h.s.updateAccountData(ctx, typ, build)
}

func (s *Service) Identity() *identity.Client { return s.identity }

type identityHost struct{ s *Service }

func (h identityHost) SelfUserID() id.UserID    { return h.s.selfUserID() }
func (h identityHost) Notify()                  { h.s.notify() }
func (h identityHost) IsWebURL(raw string) bool { return IsWebURL(raw) }
func (h identityHost) UpdateAccountData(ctx context.Context, typ string, build func(jsontext.Value) (any, bool, error)) error {
	return h.s.updateAccountData(ctx, typ, build)
}

// RoomState returns what is known of the current state of the rooms.
func (s *Service) RoomState() *roomstate.Cache { return s.roomState }

// Calls returns the account's calls.
func (s *Service) Calls() *calls.Calls { return s.calls }

// callHost gives calls the parts of the service they need.
type callHost struct{ s *Service }

func (h callHost) IsIgnored(userID id.UserID) bool { return h.s.ignored.has(userID) }

func (h callHost) DelayedEvents() delayed.Support { return h.s.ServerCapabilities().DelayedEvents }

func (h callHost) Notify() { h.s.notify() }

func (h callHost) IncomingCall(in state.IncomingCall) {
	h.s.notifications.show(Notification{
		RoomID:    in.RoomID,
		RoomName:  in.RoomName,
		IsDM:      in.IsDM,
		IsCall:    true,
		Sender:    in.Name,
		AvatarMXC: in.AvatarMXC,
		Sound:     in.Ring,
	})
}

func (h callHost) IncomingCallEnded(roomID id.RoomID) { h.s.notifications.dismiss(roomID) }

func initialDeviceDisplayName() string {
	switch runtime.GOOS {
	case "android":
		return "Crychic Android"
	case "ios":
		return "Crychic iOS"
	default:
		return "Crychic Desktop"
	}
}

func (s *Service) openClient(ctx context.Context, keys custody.Keys) error {
	s.localCredentialProtection.Store(uint32(custody.LocalCredentialProtectionUnknown))
	s.conn.ResetTLS()
	pickleKey, secure := keys.Root, keys.Root != nil
	var err error
	if !secure {
		pickleKey, secure, err = custody.LoadOrCreatePickleKey(filepath.Join(s.dirs.Data, "pickle.key"), s.secrets, s.log)
	} else {
		pickleKey = append([]byte(nil), pickleKey...)
	}
	if err != nil {
		return fmt.Errorf("pickle key: %w", err)
	}
	dbPath := filepath.Join(s.dirs.Data, "matrix.db")
	if err := dbguard.CheckFileWithKey(ctx, dbPath, keys.Matrix, hicli.DatabaseVersionChecks()...); err != nil {
		return err
	}
	dsn := dbguard.FileURI(dbPath, "_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)&_pragma=journal_size_limit(67108864)")
	sqlDB, err := custody.OpenMatrixDB(dsn, keys.Matrix)
	if err != nil {
		return fmt.Errorf("open matrix sqlite db: %w", err)
	}

	rawDB, err := dbutil.NewWithDB(sqlDB, "sqlite3")
	if err != nil {
		_ = sqlDB.Close()
		return fmt.Errorf("wrap dbutil db: %w", err)
	}
	rawDB.Log = dbutil.ZeroLogger(s.log.With().Str("component", "db").Logger())

	s.sqlDB = sqlDB
	s.timeline.search.open()
	s.timeline.prune.open()
	s.linkPreviews.prefetch.open()

	s.client = hicli.New(
		rawDB,
		nil,
		s.log.With().Str("component", "matrix").Logger(),
		pickleKey,
		s.handleEvent,
	)
	netproxy.BindClientProxy(s.client.Client.Client, netproxy.Default().Proxy)
	s.client.InitialDeviceDisplayName = initialDeviceDisplayName()
	s.trust.ApplySendKeysTrust(s.prefs.Get().NeverSendToUnverifiedDevices)
	s.client.LogoutFunc = s.handleSessionExpired
	s.client.Client.UserAgent = media.UserAgent()
	s.conn.ObserveHomeserverTLS(s.client.Client)
	s.conn.StartMeter()
	// Wrap after the meter, so the fault dial stays outermost and survives
	// the transport clone that ResetNetworkConnections makes.
	netfault.WrapClient(s.client.Client.Client)
	s.presence.Seed()
	s.client.SetKeyBackupUploadEnabled(false)
	s.client.SyncHooks = hicli.SyncHooks{
		DesiredPresence:   s.presence.Desired,
		BeginBatch:        s.conn.BeginBatch,
		EndBatch:          s.conn.EndBatch,
		Failed:            s.conn.SyncFailed,
		Committed:         trust.ResumeKeyBackupUploads(s.client),
		Presence:          s.presence.Ingest,
		PresencePublished: s.presence.Published,
		DevicesChanged: func(users []id.UserID) {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				s.trust.RefreshSenders(ctx, users)
			}()
		},
	}
	if err := s.trust.Init(ctx); err != nil {
		_ = sqlDB.Close()
		s.sqlDB = nil
		return err
	}
	s.media = media.NewWithRouter(&hicliSession{svc: s}, s.cache, netproxy.Default())
	for _, c := range s.media.Clients() {
		s.conn.MeterClient(c)
	}
	if err := s.client.UpgradeDatabases(ctx); err != nil {
		_ = sqlDB.Close()
		s.sqlDB = nil
		return err
	}
	protection := custody.LocalCredentialProtectionDisabled
	if secure {
		if err := s.client.EncryptAccountTokens(ctx, pickleKey); err != nil {
			_ = sqlDB.Close()
			s.sqlDB = nil
			return fmt.Errorf("protect account tokens: %w", err)
		}
		protection = keys.Protection
		if protection == custody.LocalCredentialProtectionUnknown {
			protection = custody.LocalCredentialProtectionSystemStorage
		}
	}
	s.localCredentialProtection.Store(uint32(protection))
	return nil
}

func (s *Service) AccountPrefs() *config.AccountPrefsStore { return s.prefs }
func (s *Service) Cache() *cache.Store                     { return s.cache }
func (s *Service) Store() *state.Store                     { return s.store }
func (s *Service) Dirs() config.Dirs                       { return s.dirs }
func (s *Service) SetSessionExpiredHandler(fn func(context.Context, id.UserID) error) {
	s.mu.Lock()
	s.onSessionExpired = fn
	s.mu.Unlock()
}

// SetRestartHandler sets how the service starts again after signing in
// again, so the start runs under its owner's lifecycle.
func (s *Service) SetRestartHandler(fn func()) {
	s.mu.Lock()
	s.onRestart = fn
	s.mu.Unlock()
}

func (s *Service) handleSessionExpired(ctx context.Context) error {
	var userID id.UserID
	if s.client != nil && s.client.Account != nil {
		userID = s.client.Account.UserID
	} else {
		userID = s.selfUserID()
	}
	s.mu.Lock()
	fn := s.onSessionExpired
	s.mu.Unlock()
	if fn == nil {
		// A sign-in still in progress has nothing worth keeping.
		return s.Logout(ctx)
	}
	if !s.sessionEnded.CompareAndSwap(false, true) {
		return nil
	}
	s.log.Warn().Msg("Server ended the session, keeping local data until the user signs in again")
	s.presence.Pause()
	s.notify()
	return fn(ctx, userID)
}
