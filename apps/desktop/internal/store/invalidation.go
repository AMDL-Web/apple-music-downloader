package store

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

// SystemDriftEvery is how often OS-external metrics (disk free space, uptime,
// database health) refresh while a status view or tray panel is visible.
const SystemDriftEvery = 30 * time.Second

// ServerDomain identifies individual control-plane slices of Store.Server so
// SSE push invalidation and OS-drift ticks fetch only the affected endpoint(s)
// rather than fanning out across all server endpoints.
type ServerDomain uint16

const (
	DomainHealth ServerDomain = 1 << iota
	DomainSystem
	DomainErrors
	DomainWrapper
	DomainAccounts
	DomainStats
	DomainLibrarySync
	DomainHooks
	DomainRules

	DomainAll   = DomainHealth | DomainSystem | DomainErrors | DomainWrapper | DomainAccounts | DomainStats | DomainLibrarySync | DomainHooks | DomainRules
	DomainDrift = DomainHealth | DomainSystem
	DomainSetup = DomainWrapper | DomainAccounts | DomainSystem
)

// InvSeq returns a monotonic counter bumped whenever any server domain is
// invalidated, allowing reactive UI memos to observe consecutive invalidations
// even if a previous refresh produced no visual diff.
func (sv *Server) InvSeq() uint64 { return sv.invSeq }

// DirtyDomains reports which server domains have been invalidated since they
// were last read.
func (sv *Server) DirtyDomains() ServerDomain { return sv.dirtyDomains }

// SystemStale reports whether /system has not been read yet or was invalidated.
func (sv *Server) SystemStale() bool {
	return sv.System == nil || (sv.dirtyDomains&DomainSystem != 0 && sv.readingDomains&DomainSystem == 0)
}

// AccountsInvSeq returns a monotonic counter bumped whenever the account list
// is invalidated by an SSE beacon or reconnect.
func (s *Store) AccountsInvSeq() uint64 { return s.accountsInvSeq }

// AccountsStale reports whether the account list has not been read yet or was
// invalidated by an SSE beacon or reconnect.
func (s *Store) AccountsStale() bool {
	return s.accountsRead.IsZero() || s.accountsDirty
}

func (s *Store) markAccountsDirty() {
	s.accountsDirty = true
	s.accountsInvSeq++
}

func (s *Store) markServerDomainsDirty(domains ServerDomain) {
	s.Server.dirtyDomains |= domains
	s.Server.invSeq++
}

// refreshServerDomains marks specific server domains stale for the next watch
// pass without forcing a full 8-endpoint fan-out.
func (s *Store) refreshServerDomains(domains ServerDomain) {
	if domains == 0 {
		return
	}
	s.markServerDomainsDirty(domains)
	if domains&DomainAccounts != 0 {
		s.markAccountsDirty()
	}
	s.markDirty(DirtyServer)
}

// applyStateInvalidation records a backend state_invalidated SSE beacon on the
// corresponding local slice. Views that are currently mounted react immediately
// via DirtyServer/DirtyConfig; unmounted views incur zero HTTP traffic and
// catch up the next time they open.
func (s *Store) applyStateInvalidation(inv domain.StateInvalidation) {
	switch inv.Domain {
	case domain.StateAccounts:
		s.markAccountsDirty()
		if !s.Server.Read.IsZero() || s.Server.Accounts != nil || s.Server.readingDomains&DomainAccounts != 0 {
			s.markServerDomainsDirty(DomainAccounts)
		}
		s.markDirty(DirtyServer)
	case domain.StateConfig:
		if s.Config.Values != nil || s.Config.Err != "" || s.Config.reading {
			s.Config.dirty = true
			s.Config.invSeq++
			s.markDirty(DirtyConfig)
		}
	case domain.StateWrapper:
		if !s.Server.Read.IsZero() || s.Server.Wrapper != nil || s.Server.readingDomains&DomainWrapper != 0 || s.shellHydrated.HasWrapper {
			s.markServerDomainsDirty(DomainWrapper)
			s.markDirty(DirtyServer)
			if (s.shellHydrated.HasWrapper || s.Server.Wrapper != nil) && s.client != nil && !s.Config.Restarting {
				s.fetchServerDomains(DomainWrapper, false)
			}
		}
	case domain.StateLibrarySync:
		if !s.Server.Read.IsZero() || s.Server.Sync != nil || s.Server.readingDomains&DomainLibrarySync != 0 {
			s.markServerDomainsDirty(DomainLibrarySync)
			s.markDirty(DirtyServer)
		}
	case domain.StateHooks:
		if !s.Server.Read.IsZero() || s.Server.Hooks != nil || s.Server.HooksErr != "" || s.Server.readingDomains&DomainHooks != 0 {
			s.markServerDomainsDirty(DomainHooks)
			s.markDirty(DirtyServer | DirtyHooks)
		}
	case domain.StateRules:
		if !s.Server.Read.IsZero() || s.Server.Rules != nil || s.Server.readingDomains&DomainRules != 0 {
			s.markServerDomainsDirty(DomainRules)
			s.markDirty(DirtyServer | DirtyRules)
		}
	case domain.StateStats:
		if !s.Server.Read.IsZero() || s.Server.Stats != nil || s.Server.readingDomains&DomainStats != 0 {
			s.markServerDomainsDirty(DomainStats)
			s.markDirty(DirtyServer)
		}
	case domain.StateLogs:
		if !s.Server.Read.IsZero() || s.Server.Errors != nil || s.Server.readingDomains&DomainErrors != 0 {
			s.markServerDomainsDirty(DomainErrors)
			s.markDirty(DirtyServer)
		}
	case domain.StateSystem:
		if !s.Server.Read.IsZero() || s.Server.System != nil || s.Server.readingDomains&DomainSystem != 0 || s.shellHydrated.HasSystem {
			s.markServerDomainsDirty(DomainSystem)
			s.markDirty(DirtyServer)
			if (s.shellHydrated.HasSystem || s.Server.System != nil) && s.client != nil && !s.Config.Restarting {
				s.fetchServerDomains(DomainSystem, false)
			}
		}
	case domain.StateUpgrades:
		if s.Upgrades.Loaded || s.Upgrades.Loading || s.Upgrades.attempted {
			s.Upgrades.dirty = true
			s.markDirty(DirtyServer)
		}
	case domain.StateThemes:
		s.Themes.dirty = true
		s.LoadThemes()
	case domain.StateCloudLibrary:
		s.LoadCloudActivity()
	case domain.StateDRM:
		s.DRM.dirty = true
		s.LoadDRM()
	}
}

// invalidateControlPlane marks every previously loaded or in-flight
// control-plane slice dirty after an SSE reconnect so any beacons missed
// during the outage are reconciled on demand.
func (s *Store) invalidateControlPlane() {
	s.LoadCloudActivity()
	var dirty DirtyDomain
	if !s.accountsRead.IsZero() || s.accountsReading {
		s.markAccountsDirty()
		dirty |= DirtyServer
	}
	if s.Config.Values != nil || s.Config.Err != "" || s.Config.reading {
		s.Config.dirty = true
		s.Config.invSeq++
		dirty |= DirtyConfig
	}
	if !s.Server.Read.IsZero() {
		s.markServerDomainsDirty(DomainAll)
		dirty |= DirtyServer | DirtyHooks | DirtyRules
	} else {
		var domains ServerDomain
		if s.Server.Wrapper != nil {
			domains |= DomainSetup
		} else if s.shellHydrated.HasWrapper {
			domains |= DomainWrapper
		}
		if s.Server.Hooks != nil || s.Server.HooksErr != "" {
			domains |= DomainHooks
		}
		if s.Server.System != nil || s.shellHydrated.HasSystem {
			domains |= DomainSystem
		}
		domains |= s.Server.readingDomains
		if domains != 0 {
			s.markServerDomainsDirty(domains)
			dirty |= DirtyServer
			if domains&DomainHooks != 0 {
				dirty |= DirtyHooks
			}
			if domains&DomainRules != 0 {
				dirty |= DirtyRules
			}
		}
	}
	if s.Upgrades.Loaded || s.Upgrades.Loading || s.Upgrades.attempted {
		s.Upgrades.dirty = true
		dirty |= DirtyServer
	}
	if dirty != 0 {
		s.markDirty(dirty)
	}
}

// WatchSystem reads only GET /api/v1/system (used by the tray panel for live
// disk free space) when it has not been read yet, was invalidated, or is older
// than every. It intentionally leaves Server.Read zero when Settings has not
// performed a full server load yet.
func (s *Store) WatchSystem(every time.Duration) {
	sv := &s.Server
	now := s.now()
	if s.client == nil || s.Config.Restarting || sv.readingDomains&DomainSystem != 0 {
		return
	}
	due := sv.System == nil || sv.dirtyDomains&DomainSystem != 0 || now.Sub(sv.systemRead) >= every
	if !due {
		return
	}
	s.fetchServerDomains(DomainSystem, false)
}

// WatchSetup reads only the minimal setup domains (wrapper, accounts, system)
// while onboarding waits for the local engine to become ready, and switches to
// push-only once ready and SSE is live.
func (s *Store) WatchSetup(every time.Duration) {
	sv := &s.Server
	now := s.now()
	if s.client == nil || s.Config.Restarting {
		return
	}
	ready := sv.Wrapper != nil && sv.Wrapper.Ready && sv.System != nil
	var domains ServerDomain
	switch {
	case sv.stale:
		domains = DomainSetup
		sv.stale = false
	case sv.dirtyDomains&DomainSetup != 0:
		domains = sv.dirtyDomains & DomainSetup
	case !ready && (sv.systemRead.IsZero() || now.Sub(sv.systemRead) >= every):
		domains = DomainSetup
	case ready && s.Conn.Phase != client.Live && now.Sub(sv.systemRead) >= every:
		domains = DomainSetup
	}
	if s.accountsDirty {
		domains |= DomainAccounts
	}
	domains &^= sv.readingDomains
	if domains == 0 {
		return
	}
	s.fetchServerDomains(domains, false)
}

// ServerDriftEvery returns the low-frequency refresh cadence for OS-external
// drift metrics while Settings is open: faster while downloads are actively
// running so the worker activity sparkline stays current, slower when idle.
func (s *Store) ServerDriftEvery() time.Duration {
	if s.Counts.Running > 0 {
		return ServerEvery
	}
	return SystemDriftEvery
}

// fetchServerDomains fetches the requested subset of server endpoints in
// parallel and merges only those fields back into Store.Server on the UI thread.
// When markFull is true (initial Settings load or full non-SSE fallback),
// Server.Read is stamped on completion.
func (s *Store) fetchServerDomains(domains ServerDomain, markFull bool) {
	s.fetchServerDomainsForced(domains, markFull, false)
}

func (s *Store) fetchServerDomainsForced(domains ServerDomain, markFull, force bool) {
	sv := &s.Server
	if !force {
		domains &^= sv.readingDomains
	}
	if s.client == nil || domains == 0 {
		return
	}
	now := s.now()
	sv.nextFetchSeq++
	reqID := sv.nextFetchSeq
	for bit := uint(0); bit < 16; bit++ {
		if domains&(ServerDomain(1)<<bit) != 0 {
			sv.domainSeq[bit] = reqID
			sv.domainActive[bit] = reqID
		}
	}
	sv.readingDomains |= domains
	sv.reading = sv.readingDomains != 0
	sv.dirtyDomains &^= domains
	if domains&DomainAccounts != 0 {
		s.accountsDirty = false
	}
	mySeq := sv.readSeq
	hooksRev, readHooks := s.hookRevision, domains&DomainHooks != 0 && len(s.hookWrites) == 0
	rulesRev, readRules := s.ruleRevision, domains&DomainRules != 0 && len(s.ruleWrites) == 0
	if domains&DomainRules != 0 && len(s.ruleWrites) > 0 {
		// Preserve SSE/external invalidations arriving during an in-flight write
		// so the store reconciles once the last rule write finishes.
		s.rulesStaleWrites = true
	}
	readAccounts, accountsVer := domains&DomainAccounts != 0 && !s.accountsReading && s.accountOps == 0, s.accountsVersion
	c, parentCtx := s.client, s.ctx
	reqCtx, cancel := context.WithCancel(parentCtx)
	if sv.fetchCancels == nil {
		sv.fetchCancels = map[uint64]context.CancelFunc{}
	}
	sv.fetchCancels[reqID] = cancel
	needPresets := domains&DomainHooks != 0 && sv.HookPresets == nil
	needRuleCatalog := domains&DomainRules != 0 && sv.RuleCatalog == nil

	go func() {
		defer cancel()
		var (
			gotHealth      *client.Health
			gotHealthEr    string
			gotSystem      *client.SystemInfo
			gotSystemErr   string
			gotStartup     *Startup
			gotErrors      *ErrorLogs
			gotErrorsErr   string
			gotWrapper     *client.WrapperStatus
			gotWrapErr     string
			gotAccounts    []client.Account
			gotAccountsErr bool
			gotStats       *client.Stats
			gotStatsErr    string
			gotSync        *client.LibrarySync
			gotSyncErr     string
			gotHooks       *client.Hooks
			gotHooksErr    string
			gotHooksFail   bool
			gotPresets     []client.HookPreset
			gotRules       *client.Rules
			gotRulesErr    string
			gotRulesFail   bool
			gotRuleCatalog []client.RuleProcessor
		)
		var wg sync.WaitGroup
		read := func(fn func(context.Context)) {
			wg.Add(1)
			go func() { defer wg.Done(); fn(reqCtx) }()
		}
		if domains&DomainHealth != 0 {
			read(func(ctx context.Context) {
				if h, err := c.Health(ctx); err == nil {
					gotHealth = &h
				} else {
					gotHealthEr = Reason(err)
				}
			})
		}
		if domains&DomainSystem != 0 {
			read(func(ctx context.Context) {
				var v struct {
					client.SystemInfo
					Startup *Startup `json:"startup"`
				}
				raw, err := c.Call(ctx, http.MethodGet, "/api/v1/system", nil, nil)
				if err != nil {
					if !isFeatureAbsentErr(err) {
						gotSystemErr = Reason(err)
					}
					return
				}
				if uerr := json.Unmarshal(raw, &v); uerr != nil {
					gotSystemErr = Reason(uerr)
					return
				}
				gotSystem, gotStartup = &v.SystemInfo, v.Startup
			})
		}
		if domains&DomainErrors != 0 {
			read(func(ctx context.Context) {
				e, err := readErrors(ctx, c, now)
				if err != nil {
					if !isFeatureAbsentErr(err) {
						gotErrorsErr = Reason(err)
					}
					return
				}
				gotErrors = e
			})
		}
		if domains&DomainWrapper != 0 {
			read(func(ctx context.Context) {
				if v, err := c.WrapperStatus(ctx); err == nil {
					gotWrapper = &v
				} else {
					gotWrapErr = Reason(err)
				}
			})
		}
		if readAccounts {
			read(func(ctx context.Context) {
				if v, err := c.ListAccounts(ctx); err == nil {
					gotAccounts = v.Accounts
					if gotAccounts == nil {
						gotAccounts = []client.Account{}
					}
				} else if !isFeatureAbsentErr(err) {
					gotAccountsErr = true
				}
			})
		}
		if domains&DomainStats != 0 {
			read(func(ctx context.Context) {
				if v, err := c.Stats(ctx, StatsDays); err == nil {
					gotStats = &v
				} else if !isFeatureAbsentErr(err) {
					gotStatsErr = Reason(err)
				}
			})
		}
		if domains&DomainLibrarySync != 0 {
			read(func(ctx context.Context) {
				if v, err := c.LibrarySync(ctx); err == nil {
					gotSync = &v
				} else if !isFeatureAbsentErr(err) {
					gotSyncErr = Reason(err)
				}
			})
		}
		if readHooks {
			read(func(ctx context.Context) {
				if v, err := c.Hooks(ctx); err == nil {
					gotHooks = &v
				} else {
					gotHooksErr = Reason(err)
					gotHooksFail = !isFeatureAbsentErr(err)
				}
			})
		}
		if needPresets {
			read(func(ctx context.Context) {
				if v, err := c.HookPresets(ctx); err == nil {
					gotPresets = v
				}
			})
		}
		if readRules {
			read(func(ctx context.Context) {
				if v, err := c.Rules(ctx); err == nil {
					gotRules = &v
				} else {
					gotRulesErr = Reason(err)
					gotRulesFail = !isFeatureAbsentErr(err)
				}
			})
		}
		if needRuleCatalog {
			read(func(ctx context.Context) {
				if v, err := c.RuleCatalog(ctx); err == nil {
					gotRuleCatalog = v
				}
			})
		}
		wg.Wait()

		s.postIf(parentCtx, func() {
			delete(sv.fetchCancels, reqID)
			sv.completedFetches++
			var live ServerDomain
			var activeMask ServerDomain
			for bit := uint(0); bit < 16; bit++ {
				mask := ServerDomain(1) << bit
				if domains&mask != 0 {
					if sv.domainActive[bit] == reqID {
						sv.domainActive[bit] = 0
					}
					if sv.domainSeq[bit] == reqID {
						live |= mask
					}
				}
				if sv.domainActive[bit] != 0 {
					activeMask |= mask
				}
			}
			sv.readingDomains = activeMask
			sv.reading = activeMask != 0
			if mySeq != sv.readSeq || live == 0 {
				// Stale is actionable again. Wake settings without publishing this read.
				s.markDirty(DirtyServer)
				return
			}
			domains = live
			readAccounts = readAccounts && domains&DomainAccounts != 0
			readHooks = readHooks && domains&DomainHooks != 0
			readRules = readRules && domains&DomainRules != 0

			// Drop transient disconnect snapshots that raced with an in-place
			// backend restart so the status board never flashes "Unable to
			// connect" while the embedded server is coming right back up.
			if domains&(DomainHealth|DomainSystem) == DomainHealth|DomainSystem &&
				gotHealth == nil && gotSystem == nil && sv.Health != nil &&
				(s.Config.Restarting || (!s.Config.restartSince.IsZero() && s.now().Sub(s.Config.restartSince) < restartWithin)) {
				sv.dirtyDomains |= domains
				if markFull {
					sv.stale = true
				}
				return
			}

			finished := s.now()
			if markFull {
				sv.Read = finished
			}
			if domains&DomainDrift == DomainDrift {
				sv.driftRead = finished
			}
			if domains&DomainHealth != 0 {
				sv.Health, sv.HealthErr = gotHealth, gotHealthEr
				if gotHealth == nil && gotHealthEr != "" {
					sv.FailedDomains |= DomainHealth
				} else {
					sv.FailedDomains &^= DomainHealth
				}
			}
			shouldAutoProbe := false
			if domains&DomainSystem != 0 {
				oldDL, oldTmp := sv.DownloadsStorage(), sv.TempStorage()
				sv.systemRead = finished
				sv.SystemErr = gotSystemErr
				if gotSystem == nil && gotSystemErr != "" {
					// Preserve the last confirmed System/Startup snapshot on
					// transient errors while reporting the failure explicitly.
					sv.FailedDomains |= DomainSystem
				} else {
					sv.System, sv.Startup = gotSystem, gotStartup
					sv.FailedDomains &^= DomainSystem
					s.confirmSystem(gotSystem)
				}
				// A remount can also retire a probe that hasn't answered yet.
				if sv.System != nil {
					dl, tmp := sv.DownloadsStorage(), sv.TempStorage()
					if storageMoved(oldDL, dl) || storageMoved(oldTmp, tmp) ||
						(sv.StorageProbe.Result != nil && !probeMatchesStorage(sv.StorageProbe.Result, dl, tmp)) {
						sv.invalidateStorageProbe()
					}
					sv.Active = append(sv.Active, sv.System.Jobs.Active)
					if len(sv.Active) > activeSamples {
						sv.Active = sv.Active[len(sv.Active)-activeSamples:]
					}
				}
				if sv.autoProbePending && sv.System != nil && !sv.StorageProbe.Testing {
					sv.autoProbePending = false
					dl, tmp := sv.DownloadsStorage(), sv.TempStorage()
					hasNetwork := (dl != nil && dl.IsNetwork != nil && *dl.IsNetwork) || (tmp != nil && tmp.IsNetwork != nil && *tmp.IsNetwork)
					if rel := sv.System.StorageRelation; rel != nil && rel.Recommendation == "cross_volume_untested" && !rel.ProbeCached && !hasNetwork {
						shouldAutoProbe = true
					}
				}
			}
			if domains&DomainErrors != 0 {
				sv.Errors, sv.ErrorsErr = gotErrors, gotErrorsErr
				if gotErrors == nil && gotErrorsErr != "" {
					sv.FailedDomains |= DomainErrors
				} else {
					sv.FailedDomains &^= DomainErrors
				}
			}
			if domains&DomainWrapper != 0 {
				sv.WrapperErr = gotWrapErr
				if gotWrapper == nil && gotWrapErr != "" {
					// Preserve the last confirmed Wrapper snapshot on transient
					// errors; only clear on an authoritative empty response.
					sv.FailedDomains |= DomainWrapper
				} else {
					sv.Wrapper = gotWrapper
					sv.FailedDomains &^= DomainWrapper
					s.confirmWrapper(gotWrapper)
				}
			}
			accountsUpdated := false
			if readAccounts && s.accountsCurrent(accountsVer) {
				if gotAccounts != nil {
					sv.Accounts = gotAccounts
					s.accountsRead = finished
					sv.FailedDomains &^= DomainAccounts
					s.confirmAccounts(gotAccounts)
					accountsUpdated = true
				} else if gotAccountsErr {
					sv.FailedDomains |= DomainAccounts
				}
			}
			if domains&DomainStats != 0 {
				sv.StatsErr = gotStatsErr
				if gotStats != nil {
					sv.Stats = gotStats
					sv.FailedDomains &^= DomainStats
				} else if gotStatsErr != "" {
					sv.FailedDomains |= DomainStats
				} else {
					sv.Stats = nil
					sv.FailedDomains &^= DomainStats
				}
			}
			if domains&DomainLibrarySync != 0 {
				sv.SyncErr = gotSyncErr
				if gotSync != nil {
					sv.Sync = gotSync
					sv.FailedDomains &^= DomainLibrarySync
				} else if gotSyncErr != "" {
					sv.FailedDomains |= DomainLibrarySync
				} else {
					sv.Sync = nil
					sv.FailedDomains &^= DomainLibrarySync
				}
			}
			if readHooks && hooksRev == s.hookRevision {
				if gotHooks != nil {
					sv.Hooks = gotHooks
					sv.HooksErr = ""
					sv.FailedDomains &^= DomainHooks
				} else if gotHooksErr != "" {
					// Preserve last known Hooks on transient failure and surface the error.
					sv.HooksErr = gotHooksErr
					if gotHooksFail {
						sv.FailedDomains |= DomainHooks
					} else {
						sv.FailedDomains &^= DomainHooks
					}
				}
			}
			if needPresets && gotPresets != nil {
				sv.HookPresets = gotPresets
			}
			if readRules && rulesRev == s.ruleRevision {
				if gotRules != nil {
					sv.Rules = gotRules
					sv.RulesErr = ""
					sv.FailedDomains &^= DomainRules
				} else if gotRulesErr != "" {
					// Preserve last known Rules on transient failure and surface the error.
					sv.RulesErr = gotRulesErr
					if gotRulesFail {
						sv.FailedDomains |= DomainRules
					} else {
						sv.FailedDomains &^= DomainRules
					}
				}
			}
			if needRuleCatalog && gotRuleCatalog != nil {
				sv.RuleCatalog = gotRuleCatalog
			}

			dirty := DirtyServer
			if domains&DomainHooks != 0 {
				dirty |= DirtyHooks
			}
			if domains&DomainRules != 0 {
				dirty |= DirtyRules
			}
			s.markDirty(dirty)
			if accountsUpdated {
				s.accountListChanged()
			} else if domains&DomainWrapper != 0 && gotWrapper != nil {
				// A remote wrapper can change served regions without a local login.
				s.refreshArtistLinks()
			}
			if shouldAutoProbe {
				s.ProbeStorage(false)
			}
			// Re-fetch any domain from this batch that received a fresh
			// invalidation while the request was in flight (coalesced to one
			// follow-up read per affected domain).
			if followUp := (sv.dirtyDomains & domains) &^ sv.readingDomains; followUp != 0 && s.client != nil && !s.Config.Restarting {
				s.fetchServerDomains(followUp, false)
			}
		})
	}()
}
