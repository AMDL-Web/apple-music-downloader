package store

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"amdl/internal/client"
)

// ServerEvery is how often the server's state is read while a view shows
// it.
const ServerEvery = 10 * time.Second

// StatsDays is the window of the server's download statistics.
const StatsDays = 14

// activeSamples is how many readings of the busy worker count the system
// screen charts.
const activeSamples = 12

// Server is what the backend reports about itself. A part the backend did
// not answer for stays nil, with its error beside it when it failed.
type Server struct {
	Health  *client.Health
	System  *client.SystemInfo
	Wrapper *client.WrapperStatus
	// Accounts are the wrapper's accounts with amdl's switches for them,
	// the default first; nil when the backend did not answer.
	Accounts []client.Account
	Stats    *client.Stats
	Sync     *client.LibrarySync
	Hooks    *client.Hooks
	// HooksErr records why GET /api/v1/hooks failed, without discarding the last
	// successfully loaded Hooks snapshot.
	HooksErr string
	// HookPresets are the services a webhook can be built for, read once
	// per connection: they change only with the backend's version.
	HookPresets []client.HookPreset
	// Rules holds the ordered built-in processing rules configured on the server.
	Rules *client.Rules
	// RulesErr records why GET /api/v1/rules failed, without discarding the last
	// successfully loaded Rules snapshot.
	RulesErr string
	// RuleCatalog lists every built-in rule processor, read once per connection.
	RuleCatalog []client.RuleProcessor
	// Startup is what the backend read only when it started, from /system.
	Startup *Startup
	// Errors are the error logs of the last day, or nil.
	Errors    *ErrorLogs
	HealthErr string
	// WrapperErr says why the wrapper's status could not be read.
	WrapperErr string
	// Per-domain transient load errors so the status board distinguishes
	// unreachable/5xx failures from genuine unsupported features.
	SystemErr string
	StatsErr  string
	SyncErr   string
	ErrorsErr string
	// FailedDomains tracks domains whose last read failed transiently so
	// periodic polling automatically recovers them once the server returns.
	FailedDomains ServerDomain
	// Read is when the last read finished.
	Read time.Time
	// Active are the last readings of System.Jobs.Active, oldest first: the
	// API keeps no history of it.
	Active []int
	// StorageProbe holds the latest on-demand POST /api/v1/system/storage-probe
	// run (or error) in this session.
	StorageProbe StorageProbeState

	reading bool
	// stale asks for a read before ServerEvery is up, after a change the
	// state shows; the last read stays on screen meanwhile.
	stale bool
	// A refresh invalidates the entire in-flight snapshot. Only a read
	// started after the latest save can consume autoProbePending.
	readSeq          uint64
	autoProbePending bool
	dirtyDomains     ServerDomain
	readingDomains   ServerDomain
	nextFetchSeq     uint64
	completedFetches uint64
	domainSeq        [16]uint64
	domainActive     [16]uint64
	fetchCancels     map[uint64]context.CancelFunc
	invSeq           uint64
	driftRead        time.Time
	systemRead       time.Time
}

// StorageProbeState tracks POST /api/v1/system/storage-probe for Settings.
type StorageProbeState struct {
	Testing bool
	Since   time.Time
	Result  *client.StorageProbeResult
	Err     string
	seq     uint64
}

// refreshServer reads the server's state again on the next WatchServer,
// keeping the last read on screen until the new one lands.
func (s *Store) refreshServer() {
	s.Server.readSeq++
	s.Server.stale = true
	s.Server.invSeq++
	s.markDirty(DirtyServer)
}

// HasFailedDomains reports whether any status domain failed transiently and
// should be retried on the faster polling cadence.
func (sv *Server) HasFailedDomains() bool {
	return sv.FailedDomains != 0
}

// RefreshServerNow marks all server domains stale, cancels older in-flight
// server fetches, and triggers an immediate full reload (used by the Status
// screen's manual Refresh/Retry action).
func (s *Store) RefreshServerNow() {
	if s.client == nil || s.Config.Restarting {
		return
	}
	sv := &s.Server
	for id, cancel := range sv.fetchCancels {
		cancel()
		delete(sv.fetchCancels, id)
	}
	sv.readSeq++
	sv.stale = false
	sv.dirtyDomains = DomainAll
	sv.invSeq++
	s.fetchServerDomainsForced(DomainAll, true, true)
	s.markDirty(DirtyServer)
}

// Stale reports whether a mutation or SSE invalidation marked server state
// stale and no refresh is currently in flight, so retained views can kick off
// WatchServer immediately instead of waiting for a drift tick.
func (sv *Server) Stale() bool {
	return (sv.stale || (sv.dirtyDomains&^sv.readingDomains) != 0) && !sv.reading
}

// AppleLibraryOn reports whether an account has amdl copy its Apple Music
// library, the one thing the Library screen shows. Before authoritative
// accounts arrive on a cold launch, it falls back to the hydrated startup
// display projection so the sidebar entry does not pop in from hidden.
func (s *Store) AppleLibraryOn() bool {
	if s.accountsConfirmed || s.Server.Accounts != nil {
		for _, a := range s.Server.Accounts {
			if a.Enabled && a.AppleLibrary {
				return true
			}
		}
		return false
	}
	return s.shellHydrated.HasAccounts && s.shellHydrated.LibraryVisible
}

// WatchAccounts reads the accounts on first load, on SSE state_invalidated
// beacons, on bounded backoff after an initial failure, or after ServerEvery
// while SSE is not live.
func (s *Store) WatchAccounts() {
	if s.client == nil || s.accountsReading || s.Server.readingDomains&DomainAccounts != 0 || s.accountOps > 0 {
		return
	}
	now := s.now()
	if !s.accountsRetryAt.IsZero() && now.Before(s.accountsRetryAt) && !s.accountsDirty {
		return
	}
	if s.Conn.Phase == client.Live {
		if !s.accountsRead.IsZero() && !s.accountsDirty && s.accountsRetryAt.IsZero() {
			return
		}
	} else if !s.accountsDirty && !s.accountsRead.IsZero() && now.Sub(s.accountsRead) < ServerEvery {
		return
	}
	s.accountsReading, s.accountsDirty = true, false
	c, ctx, version := s.client, s.ctx, s.accountsVersion
	go func() {
		v, err := c.ListAccounts(ctx)
		s.postMaybeIf(ctx, func() bool {
			s.accountsReading = false
			followUp := s.accountsDirty
			changed := false
			// A change on its way keeps the list it made; a failed read
			// keeps the last one and backs off without locking out Live retries.
			if s.accountsCurrent(version) {
				if err == nil {
					s.accountsRead = s.now()
					next := v.Accounts
					if next == nil {
						next = []client.Account{}
					}
					wasConfirmed := s.AccountsConfirmed()
					listChanged := s.Server.Accounts == nil || !slices.Equal(s.Server.Accounts, next)
					if listChanged {
						s.Server.Accounts = next
						s.accountListChanged()
						changed = true
					}
					s.confirmAccounts(next)
					if !wasConfirmed {
						s.markDirty(DirtyServer)
						changed = true
					}
				} else {
					if s.accountsRead.IsZero() || s.accountsPendingReconfirm {
						s.noteAccountsReadFailed()
						changed = true
					} else {
						s.accountsRead = s.now()
					}
				}
			}
			// An invalidation arrived while this read was in flight: coalesce
			// into a single follow-up read so the newer mutation is never lost.
			if followUp && s.client != nil && s.accountOps == 0 {
				s.WatchAccounts()
			}
			return changed
		})
	}()
}

// WatchServer reads the server's state: all domains on first load, only
// invalidated domains on SSE beacons, and only OS-drift endpoints
// (health/system) on periodic ticks while SSE is live.
func (s *Store) WatchServer() { s.WatchServerWithin(ServerEvery) }

// WatchServerWithin is WatchServer with a caller-provided periodic interval
// used for non-SSE fallback and active-download worker sampling.
func (s *Store) WatchServerWithin(every time.Duration) {
	sv := &s.Server
	now := s.now()
	if s.client == nil || s.Config.Restarting {
		return
	}
	if sv.Read.IsZero() {
		// A sidebar-only read must not suppress the first Settings load.
		// fetchServerDomains removes the slices already in flight.
		if sv.readingDomains&^DomainHooks == 0 {
			sv.stale = false
			s.fetchServerDomains(DomainAll, true)
		}
		return
	}
	if sv.stale {
		if sv.reading {
			return
		}
		domains := sv.dirtyDomains
		if domains == 0 {
			domains = DomainAll
		}
		sv.stale = false
		s.fetchServerDomains(domains, domains == DomainAll)
		return
	}
	if pending := sv.dirtyDomains &^ sv.readingDomains; pending != 0 {
		s.fetchServerDomains(pending, false)
		return
	}
	if s.Conn.Phase == client.Live {
		driftEvery := s.ServerDriftEvery()
		if sv.FailedDomains != 0 && ServerEvery < driftEvery {
			driftEvery = ServerEvery
		}
		if every > 0 && every < driftEvery && s.Counts.Running > 0 {
			driftEvery = every
		}
		if now.Sub(sv.driftRead) < driftEvery {
			return
		}
		domains := DomainDrift | sv.FailedDomains
		if sv.Wrapper != nil && sv.Wrapper.Remote != nil && sv.Wrapper.Remote.Active {
			domains |= DomainWrapper
		}
		s.fetchServerDomains(domains, false)
		return
	}
	if !sv.reading && now.Sub(sv.Read) >= every {
		s.fetchServerDomains(DomainAll, true)
	}
}

// Startup is /system's startup block: configuration the backend reads only
// when it starts, which Settings shows as facts.
type Startup struct {
	Listen              string `json:"listen"`
	DatabasePath        string `json:"database_path"`
	ConfigPath          string `json:"config_path"`
	LogBufferSize       int    `json:"log_buffer_size"`
	CatalogLanguage     string `json:"catalog_language"`
	MaxParallelRequests int    `json:"max_parallel_requests"`
}

// ErrorLogs are the backend's error logs of the last day.
type ErrorLogs struct {
	// Times are when each error was logged, oldest first; Full means there
	// were more than errorLimit.
	Times []time.Time
	Full  bool
	// Last is the newest one's message.
	Last string
	// Off means the backend keeps no log history (logging.buffer_size 0).
	Off bool
}

// errorLimit bounds the errors one read lists.
const errorLimit = 200

func readErrors(ctx context.Context, c *client.Client, now time.Time) (*ErrorLogs, error) {
	q := url.Values{"level": {"error"}, "since": {now.Add(-24 * time.Hour).UTC().Format(time.RFC3339)}, "limit": {strconv.Itoa(errorLimit)}}
	raw, err := c.Call(ctx, http.MethodGet, "/api/v1/logs", q, nil)
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Code == "feature_unavailable" {
		return &ErrorLogs{Off: true}, nil
	}
	if err != nil {
		return nil, err
	}
	var v struct {
		Logs []struct {
			Time    time.Time `json:"time"`
			Message string    `json:"message"`
		} `json:"logs"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	e := &ErrorLogs{Full: len(v.Logs) >= errorLimit}
	for _, l := range v.Logs {
		e.Times = append(e.Times, l.Time)
		e.Last = l.Message
	}
	return e, nil
}

// DownloadsStorage is the free space of the backend's downloads folder,
// or nil.
func (sv *Server) DownloadsStorage() *client.Storage { return sv.storage("downloads_dir") }

// TempStorage is the free space of the backend's temporary folder, or nil.
func (sv *Server) TempStorage() *client.Storage { return sv.storage("temp_dir") }

// SameVolume reports whether downloads_dir and temp_dir live on the same
// volume/mount. It prefers storage_relation.same_volume and volume_id from
// newer backends and falls back to matching byte counts on older ones.
func (sv *Server) SameVolume() (same, known bool) {
	if sv.System != nil && sv.System.StorageRelation != nil && sv.System.StorageRelation.SameVolume != nil {
		return *sv.System.StorageRelation.SameVolume, true
	}
	dl, tmp := sv.DownloadsStorage(), sv.TempStorage()
	if dl == nil || tmp == nil || dl.Error != "" || tmp.Error != "" {
		return false, false
	}
	if dl.VolumeID != "" && tmp.VolumeID != "" {
		return dl.VolumeID == tmp.VolumeID, true
	}
	if dl.TotalBytes > 0 && tmp.TotalBytes > 0 {
		return dl.TotalBytes == tmp.TotalBytes && dl.FreeBytes == tmp.FreeBytes, true
	}
	return false, false
}

func storageMoved(old, next *client.Storage) bool {
	return old != nil && (next == nil || old.Path != next.Path ||
		(old.VolumeID != "" && next.VolumeID != "" && old.VolumeID != next.VolumeID))
}

func (sv *Server) invalidateStorageProbe() {
	sv.StorageProbe = StorageProbeState{seq: sv.StorageProbe.seq + 1}
}

// ProbeStorage runs POST /api/v1/system/storage-probe off the UI thread and
// refreshes /system once it finishes.
func (s *Store) ProbeStorage(refresh bool) {
	sv := &s.Server
	if s.client == nil || sv.StorageProbe.Testing {
		return
	}
	seq := sv.StorageProbe.seq + 1
	sv.StorageProbe.Testing = true
	sv.StorageProbe.Since = s.now()
	sv.StorageProbe.Err = ""
	sv.StorageProbe.seq = seq
	s.markDirty(DirtyServer)
	c, ctx := s.client, s.ctx
	go func() {
		res, err := c.ProbeStorage(ctx, refresh)
		s.postIf(ctx, func() {
			if sv.StorageProbe.seq != seq {
				return
			}
			sv.StorageProbe.Testing = false
			if err != nil {
				sv.StorageProbe.Err = Reason(err)
				s.markDirty(DirtyServer)
				return
			}
			cp := res
			sv.StorageProbe.Result = &cp
			sv.StorageProbe.Err = ""
			s.refreshServerDomains(DomainSystem)
		})
	}()
}

func probeMatchesStorage(p *client.StorageProbeResult, dl, tmp *client.Storage) bool {
	if p == nil || dl == nil || tmp == nil {
		return false
	}
	if p.Downloads.Path != dl.Path || p.Temp.Path != tmp.Path {
		return false
	}
	if p.Downloads.VolumeID != "" && dl.VolumeID != "" && p.Downloads.VolumeID != dl.VolumeID {
		return false
	}
	if p.Temp.VolumeID != "" && tmp.VolumeID != "" && p.Temp.VolumeID != tmp.VolumeID {
		return false
	}
	return true
}

func (sv *Server) storage(name string) *client.Storage {
	if sv.System == nil {
		return nil
	}
	for i := range sv.System.Storage {
		if sv.System.Storage[i].Name == name {
			return &sv.System.Storage[i]
		}
	}
	return nil
}
