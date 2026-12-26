// Package accounts keeps the accounts table (internal/db) in step with the
// Apple Music accounts held by the in-process native engine, and hands the
// result to the token provider (internal/usertoken).
//
// Discovery reads the native engine's accounts once at startup, retries after
// failureRetry only when a discovery fails, and re-runs immediately whenever
// Nudge asks (login, 2FA completion, logout, account deletion, or manual token
// updates). An account the engine stops reporting stays as missing, with its
// switches preserved.
//
// The first discovery that finds an account in an empty table hands it the
// library-sync anchor and the Apple library cache of a database from before
// accounts (db.AccountDiscovery.Adopt). It becomes the default with library
// sync as library_sync.enabled had it and the Apple library on, so an upgrade
// keeps syncing; every later account starts with apple_library on and
// library_sync off.
package accounts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

// Discovery timing.
const (
	failureRetry = 30 * time.Second
	// discoveryTimeout bounds one discovery.
	discoveryTimeout = 30 * time.Second
)

// Wrapper is the slice of the wrapper client discovery and deletion use.
type Wrapper interface {
	Status(ctx context.Context) (wrapper.Status, error)
	LogoutAccount(ctx context.Context, id string) error
}

// accountPrioritySyncer is optionally implemented by *wrapper.Client so the
// native engine routes region selectors in SQLite's position order and keeps
// its persisted default account in step with position 0.
type accountPrioritySyncer interface {
	SetAccountOrder(ids []string)
}

// accountSchedulingSyncer is optionally implemented by *wrapper.Client so the
// native engine excludes accounts whose Scheduling switch is off from pooled
// playback scheduling (same-region load balancing and cross-region EAFP).
type accountSchedulingSyncer interface {
	SetSchedulingExcluded(ids []string)
}

// lockedAccountLister is optionally implemented by *wrapper.Client so Load can
// synchronously seed locked account IDs before HTTP serving or background jobs
// start, preventing a startup race where locked accounts appear active.
type lockedAccountLister interface {
	LockedAccountIDs() []string
}

// errNotReady is a discovery that found the wrapper not ready; it is tried
// again soon.
var errNotReady = errors.New("the Apple Music engine is not ready; accounts will be read again shortly")

// ErrLogoutUnsupported is a delete of an active account that cannot be
// logged out via the API: the implicit account of a backend without the login API.
var ErrLogoutUnsupported = errors.New("this server cannot log this account out remotely; log it out on the host, then delete it")

// Alert describes an edge-triggered account authentication or device-limit
// transition discovered for an active Apple Music account.
type Alert struct {
	AccountID          string
	AccountName        string
	Region             string
	Reason             string
	NeedsLogin         bool
	DeviceLimitReached bool
}

// Service is the accounts table and its discovery. It is safe for concurrent
// use.
type Service struct {
	store   *db.Store
	wrapper Wrapper
	tokens  *usertoken.Provider
	cfg     func() config.Config
	logger  *slog.Logger

	nudge chan struct{}
	// mu serializes discoveries and deletes, so a delete cannot race a
	// discovery that re-adds the account it is deleting.
	mu sync.Mutex
	// listeners hear about every change to the table.
	lmu            sync.Mutex
	listeners      []func()
	alertListeners []func(Alert)
	// lastErr is the last discovery's failure, logged once per change.
	lastErr string
	// signedOut are the accounts the last discovery found listed but not
	// ready, their Apple session gone (domain.Account.NeedsLogin).
	signedOut map[string]bool
	// deviceLimited are the accounts that recently hit Apple's 10-device
	// authorization limit (3058) (domain.Account.DeviceLimitReached).
	deviceLimited map[string]bool
	// locked are the accounts whose encrypted credentials cannot be unlocked
	// with the active master key (domain.Account.Locked).
	locked map[string]bool
	// extraRegions and remoteReady track remote wrapper storefront state from
	// the last discovery so remote region changes emit SSE invalidations even
	// when the local SQLite account list is unchanged.
	extraRegions []string
	remoteReady  bool
}

// New builds the service. It does no I/O; Run runs discovery.
func New(store *db.Store, w Wrapper, tokens *usertoken.Provider, cfg func() config.Config, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default().With("component", "accounts")
	}
	return &Service{store: store, wrapper: w, tokens: tokens, cfg: cfg, logger: logger, nudge: make(chan struct{}, 1)}
}

// OnChange registers f to run after every change to the accounts table.
func (s *Service) OnChange(f func()) {
	s.lmu.Lock()
	s.listeners = append(s.listeners, f)
	s.lmu.Unlock()
}

// OnAlert registers f to run once when an account transitions into a
// needs-login or 10-device-limit state (merged per account per discovery).
func (s *Service) OnAlert(f func(Alert)) {
	s.lmu.Lock()
	s.alertListeners = append(s.alertListeners, f)
	s.lmu.Unlock()
}

func (s *Service) emitAlerts(alerts []Alert) {
	if len(alerts) == 0 {
		return
	}
	s.lmu.Lock()
	listeners := append([]func(Alert){}, s.alertListeners...)
	s.lmu.Unlock()
	for _, a := range alerts {
		for _, f := range listeners {
			f(a)
		}
	}
}

func (s *Service) changed() {
	s.lmu.Lock()
	listeners := append([]func(){}, s.listeners...)
	s.lmu.Unlock()
	for _, f := range listeners {
		f()
	}
}

// Load hands the stored accounts to the token provider and native engine, so
// tokens, storefronts and default-account priority are known before the first
// discovery answers. Locked local account IDs are seeded synchronously from
// the native engine so locked accounts never transiently appear unlocked or
// active before the first async discovery completes.
func (s *Service) Load(ctx context.Context) error {
	if lister, ok := s.wrapper.(lockedAccountLister); ok && lister != nil {
		ids := lister.LockedAccountIDs()
		s.lmu.Lock()
		seeded := make(map[string]bool, len(ids))
		for _, id := range ids {
			if id != "" {
				seeded[id] = true
			}
		}
		s.locked = seeded
		s.lmu.Unlock()
	}
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	if len(accounts) > 0 {
		locked := s.lockedSnapshot()
		s.tokens.SetAccounts(providerAccountsWithLocked(accounts, locked))
		s.syncWrapperOrder(accounts, locked)
	}
	return nil
}

// Run syncs accounts once on startup and then re-runs on Nudge (or after
// failureRetry if a discovery failed) until ctx ends.
func (s *Service) Run(ctx context.Context) {
	if err := s.Load(ctx); err != nil && ctx.Err() == nil {
		s.logger.Warn("read the stored accounts", "error", err)
	}
	for {
		err := s.Discover(ctx)
		if err != nil {
			timer := time.NewTimer(failureRetry)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			case <-s.nudge:
				timer.Stop()
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-s.nudge:
		}
	}
}

// Nudge asks Run to discover now, without waiting for it.
func (s *Service) Nudge() {
	select {
	case s.nudge <- struct{}{}:
	default: // one is already pending
	}
}

// Discover reads the wrapper's accounts once and applies them. A wrapper that
// does not answer leaves every account as it is.
func (s *Service) Discover(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.discoverLocked(ctx)
	s.noteErr(err)
	return err
}

func (s *Service) discoverLocked(ctx context.Context) error {
	status, err := s.wrapper.Status(ctx)
	if err != nil {
		return fmt.Errorf("read Apple Music accounts: %w", err)
	}
	if !status.Ready {
		// A wrapper still restoring its accounts (or a managed guest still
		// booting) does not list them all yet.
		return errNotReady
	}
	cfg := s.cfg()
	d := db.AccountDiscovery{Complete: true, AdoptLibrarySync: cfg.LibrarySync.Enabled}
	signedOut := map[string]bool{}
	deviceLimited := map[string]bool{}
	locked := map[string]bool{}
	switch {
	case status.Listed:
		for _, in := range status.Instances {
			d.Seen = append(d.Seen, db.SeenAccount{ID: in.ID, Name: in.Name, Region: in.Region})
			if in.Locked {
				locked[in.ID] = true
				continue
			}
			// Mark an account as needing login if the engine reports an expired
			// session or if a wrapper-manager dropped its region.
			if in.NeedsLogin || (!in.Ready && in.Region == "") {
				signedOut[in.ID] = true
			}
			if in.DeviceLimitReached {
				deviceLimited[in.ID] = true
			}
		}
	case len(status.Regions) > 0:
		d.Seen = []db.SeenAccount{{ID: domain.ImplicitAccountID, Name: status.Name, Region: status.Regions[0]}}
	}
	before, err := s.store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	res, err := s.store.SyncAccounts(ctx, d)
	if err != nil {
		return fmt.Errorf("store Apple Music accounts: %w", err)
	}
	after, err := s.store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	s.tokens.SetAccounts(providerAccountsWithLocked(after, locked))
	s.syncWrapperOrder(after, locked)
	var extraRegions []string
	remoteReady := status.Remote != nil && status.Remote.Active && status.Remote.Ready
	if remoteReady {
		extraRegions = status.Remote.Regions
	} else if !status.Listed && len(status.Regions) > 1 {
		extraRegions = status.Regions[1:]
	}
	s.tokens.SetExtraRegions(extraRegions)
	if res.Adopted != "" {
		s.logger.Info("account took over the library state from before accounts", "account", res.Adopted)
	}
	for _, id := range res.Added {
		s.logger.Info("new account", "account", id)
	}
	s.lmu.Lock()
	was := s.signedOut
	wasLimited := s.deviceLimited
	wasLocked := s.locked
	wasRegions := s.extraRegions
	wasRemoteReady := s.remoteReady
	s.signedOut = signedOut
	s.deviceLimited = deviceLimited
	s.locked = locked
	s.extraRegions = slices.Clone(extraRegions)
	s.remoteReady = remoteReady
	s.lmu.Unlock()
	accountByID := make(map[string]domain.Account, len(after))
	for _, a := range after {
		accountByID[a.ID] = a
	}
	alertIDs := map[string]bool{}
	for id := range signedOut {
		if !was[id] {
			s.logger.Warn("account needs to log in again: its Apple session expired", "account", id)
			alertIDs[id] = true
		}
	}
	for id := range deviceLimited {
		if !wasLimited[id] {
			s.logger.Warn("account hit Apple's 10-device authorization limit (3058); unbind an unused device to recover", "account", id)
			alertIDs[id] = true
		}
	}
	var alerts []Alert
	for id := range alertIDs {
		needLogin := signedOut[id]
		devLimit := deviceLimited[id]
		reason := "session_expired"
		switch {
		case needLogin && devLimit:
			reason = "session_expired_and_device_limit"
		case devLimit:
			reason = "device_limit_reached"
		}
		acc := accountByID[id]
		alerts = append(alerts, Alert{
			AccountID:          id,
			AccountName:        acc.Name,
			Region:             acc.Region,
			Reason:             reason,
			NeedsLogin:         needLogin,
			DeviceLimitReached: devLimit,
		})
	}
	if !sameAccounts(before, after) || !maps.Equal(was, signedOut) || !maps.Equal(wasLimited, deviceLimited) || !maps.Equal(wasLocked, locked) || wasRemoteReady != remoteReady || !slices.Equal(wasRegions, extraRegions) {
		s.changed()
	}
	s.emitAlerts(alerts)
	return nil
}

func (s *Service) noteErr(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	s.lmu.Lock()
	repeat := msg == s.lastErr
	s.lastErr = msg
	s.lmu.Unlock()
	if msg != "" && !repeat {
		s.logger.Warn("account discovery failed; the stored accounts stay", "error", msg)
	}
}

// List returns every account, the default first, each with NeedsLogin as
// the last discovery found it.
func (s *Service) List(ctx context.Context) ([]domain.Account, error) {
	list, err := s.store.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i] = s.withLogin(list[i])
	}
	return list, nil
}

// withLogin attaches live Locked, NeedsLogin, and DeviceLimitReached flags from
// the last discovery.
func (s *Service) withLogin(a domain.Account) domain.Account {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	a.Locked = a.State == domain.AccountActive && s.locked[a.ID]
	a.NeedsLogin = a.State == domain.AccountActive && !a.Locked && s.signedOut[a.ID]
	a.DeviceLimitReached = a.State == domain.AccountActive && !a.Locked && s.deviceLimited[a.ID]
	return a
}

func (s *Service) lockedSnapshot() map[string]bool {
	s.lmu.Lock()
	defer s.lmu.Unlock()
	if len(s.locked) == 0 {
		return nil
	}
	return maps.Clone(s.locked)
}

// Update changes an account's switches or position (db.AccountPatch).
func (s *Service) Update(ctx context.Context, id string, p db.AccountPatch) (domain.Account, error) {
	s.mu.Lock()
	var prevEnabled bool
	if before, berr := s.store.GetAccount(ctx, id); berr == nil {
		prevEnabled = before.Enabled
	}
	a, err := s.store.UpdateAccount(ctx, id, p)
	if err == nil {
		err = s.pushLocked(ctx)
	}
	s.mu.Unlock()
	if err != nil {
		return domain.Account{}, err
	}
	withLogin := s.withLogin(a)
	if !prevEnabled && withLogin.Enabled && withLogin.State == domain.AccountActive && !withLogin.Locked {
		s.tokens.WarmAccountNotify(withLogin.ID, s.changed)
	}
	s.changed()
	return withLogin, nil
}

// Delete logs an account out of the wrapper and forgets what amdl keeps for
// it: its row, library-sync anchor, Apple library cache and stored token.
// Downloaded files and records stay. A missing account is not logged out;
// an account the wrapper no longer knows is deleted all the same. The
// implicit account of a wrapper without the login API cannot be logged out
// while active (ErrLogoutUnsupported).
func (s *Service) Delete(ctx context.Context, id string) (loggedOut bool, err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if err == nil {
			s.changed()
			s.Nudge()
		}
	}()
	a, err := s.store.GetAccount(ctx, id)
	if err != nil {
		return false, err
	}
	if a.State == domain.AccountActive {
		if id == domain.ImplicitAccountID {
			return false, ErrLogoutUnsupported
		}
		switch err := s.wrapper.LogoutAccount(ctx, id); {
		case err == nil:
			loggedOut = true
		case errors.Is(err, wrapper.ErrAccountNotFound):
		default:
			return false, err
		}
	}
	if err := s.tokens.Forget(id); err != nil {
		s.logger.Warn("could not remove the stored copy of a deleted account's token", "account", id, "error", err)
	}
	if err := s.store.DeleteAccount(ctx, id); err != nil {
		return loggedOut, err
	}
	s.logger.Info("account deleted", "account", id, "logged_out", loggedOut)
	return loggedOut, s.pushLocked(ctx)
}

// pushLocked hands the stored accounts to the token provider and wrapper client.
func (s *Service) pushLocked(ctx context.Context) error {
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	locked := s.lockedSnapshot()
	s.tokens.SetAccounts(providerAccountsWithLocked(accounts, locked))
	s.syncWrapperOrder(accounts, locked)
	return nil
}

func (s *Service) syncWrapperOrder(accounts []domain.Account, locked map[string]bool) {
	if syncer, ok := s.wrapper.(accountPrioritySyncer); ok && syncer != nil {
		ids := make([]string, 0, len(accounts))
		for _, a := range accounts {
			if a.State == domain.AccountActive && a.Enabled && a.ID != "" && !locked[a.ID] {
				ids = append(ids, a.ID)
			}
		}
		syncer.SetAccountOrder(ids)
	}
	if syncer, ok := s.wrapper.(accountSchedulingSyncer); ok && syncer != nil {
		excluded := make([]string, 0, len(accounts))
		for _, a := range accounts {
			if a.State == domain.AccountActive && !a.Enabled && a.ID != "" {
				excluded = append(excluded, a.ID)
			}
		}
		syncer.SetSchedulingExcluded(excluded)
	}
}

func providerAccounts(accounts []domain.Account) []usertoken.Account {
	return providerAccountsWithLocked(accounts, nil)
}

func providerAccountsWithLocked(accounts []domain.Account, locked map[string]bool) []usertoken.Account {
	out := make([]usertoken.Account, 0, len(accounts))
	for _, a := range accounts {
		isLocked := a.Locked || locked[a.ID]
		out = append(out, usertoken.Account{
			ID:       a.ID,
			Region:   a.Region,
			Position: a.Position,
			Active:   a.State == domain.AccountActive && a.Enabled && !isLocked,
			Disabled: !a.Enabled || isLocked,
		})
	}
	return out
}

// sameAccounts reports whether two listings differ in anything but seen_at.
func sameAccounts(a, b []domain.Account) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		x.SeenAt, y.SeenAt = nil, nil
		if x != y {
			return false
		}
	}
	return true
}
