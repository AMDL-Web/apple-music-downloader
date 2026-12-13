package store

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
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
	// HookPresets are the services a webhook can be built for, read once
	// per connection: they change only with the backend's version.
	HookPresets []client.HookPreset
	// Startup is what the backend read only when it started, from /system.
	Startup *Startup
	// Errors are the error logs of the last day, or nil.
	Errors    *ErrorLogs
	HealthErr string
	// WrapperErr says why the wrapper's status could not be read.
	WrapperErr string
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
	s.markDirty(DirtyServer)
}

// Stale reports whether a mutation marked the server snapshot stale and no
// refresh is currently in flight, so retained views can kick off WatchServer
// immediately instead of waiting for the next ServerEvery poll tick.
func (sv *Server) Stale() bool { return sv.stale && !sv.reading }

// AppleLibraryOn reports whether an account has amdl copy its Apple Music
// library, the one thing the Library screen shows.
func (s *Store) AppleLibraryOn() bool {
	for _, a := range s.Server.Accounts {
		if a.Enabled && a.AppleLibrary {
			return true
		}
	}
	return false
}

// WatchAccounts reads the accounts when the last read of them is older than
// ServerEvery, whichever screen shows: the sidebar's Library follows the
// accounts' Apple library switches, which another client may change. The
// main window calls it every frame and redraws after ServerEvery.
func (s *Store) WatchAccounts() {
	if s.client == nil || s.accountsReading || s.Server.reading || s.accountOps > 0 || s.now().Sub(s.accountsRead) < ServerEvery {
		return
	}
	s.accountsReading = true
	c, ctx, version := s.client, s.ctx, s.accountsVersion
	go func() {
		v, err := c.ListAccounts(ctx)
		s.postMaybeIf(ctx, func() bool {
			s.accountsReading = false
			if !s.accountsCurrent(version) {
				return false
			}
			s.accountsRead = s.now()
			if err != nil {
				return false
			}
			next := v.Accounts
			if next == nil {
				next = []client.Account{}
			}
			if s.Server.Accounts != nil && slices.Equal(s.Server.Accounts, next) {
				return false
			}
			s.Server.Accounts = next
			s.accountListChanged()
			return true
		})
	}()
}

// WatchServer reads the server's state when the last read is older than
// ServerEvery. Views that show it call it every frame and redraw after
// ServerEvery, so it reads only while one of them is on screen.
func (s *Store) WatchServer() { s.WatchServerWithin(ServerEvery) }

// WatchServerWithin is WatchServer for a view that follows a change, such as
// a booting wrapper, and reads when the last read is older than every.
func (s *Store) WatchServerWithin(every time.Duration) {
	sv := &s.Server
	now := s.now()
	if s.client == nil || sv.reading || s.Config.Restarting || (!sv.stale && now.Sub(sv.Read) < every) {
		return
	}
	sv.reading, sv.stale = true, false
	sv.readSeq++
	mySeq := sv.readSeq
	hooksRev, readHooks := s.hookRevision, len(s.hookWrites) == 0
	c, ctx := s.client, s.ctx
	presets := sv.HookPresets
	// The sidebar may already be fetching the same list this frame.
	readAccounts, version := !s.accountsReading && s.accountOps == 0, s.accountsVersion
	go func() {
		next := Server{HookPresets: presets}
		var wg sync.WaitGroup
		read := func(fn func(context.Context)) {
			wg.Add(1)
			go func() { defer wg.Done(); fn(ctx) }()
		}
		read(func(ctx context.Context) {
			if h, err := c.Health(ctx); err == nil {
				next.Health = &h
			} else {
				next.HealthErr = err.Error()
			}
		})
		read(func(ctx context.Context) {
			var v struct {
				client.SystemInfo
				Startup *Startup `json:"startup"`
			}
			if raw, err := c.Call(ctx, http.MethodGet, "/api/v1/system", nil, nil); err == nil && json.Unmarshal(raw, &v) == nil {
				next.System, next.Startup = &v.SystemInfo, v.Startup
			}
		})
		read(func(ctx context.Context) { next.Errors = readErrors(ctx, c, now) })
		read(func(ctx context.Context) {
			if v, err := c.WrapperStatus(ctx); err == nil {
				next.Wrapper = &v
			} else {
				next.WrapperErr = err.Error()
			}
		})
		if readAccounts {
			read(func(ctx context.Context) {
				if v, err := c.ListAccounts(ctx); err == nil {
					next.Accounts = v.Accounts
					if next.Accounts == nil {
						next.Accounts = []client.Account{}
					}
				}
			})
		}
		// Backends older than these endpoints answer 404; their cards then
		// say nothing rather than fail the screen.
		read(func(ctx context.Context) {
			if v, err := c.Stats(ctx, StatsDays); err == nil {
				next.Stats = &v
			}
		})
		read(func(ctx context.Context) {
			if v, err := c.LibrarySync(ctx); err == nil {
				next.Sync = &v
			}
		})
		if readHooks {
			read(func(ctx context.Context) {
				if v, err := c.Hooks(ctx); err == nil {
					next.Hooks = &v
				}
			})
		}
		if presets == nil {
			read(func(ctx context.Context) {
				if v, err := c.HookPresets(ctx); err == nil {
					next.HookPresets = v
				}
			})
		}
		wg.Wait()
		s.postIf(ctx, func() {
			if mySeq != sv.readSeq {
				sv.reading = false
				// Stale is actionable again. Wake settings without publishing this read.
				s.markDirty(DirtyServer)
				return
			}
			// Drop transient disconnect snapshots that raced with an in-place
			// backend restart so the status board never flashes "Unable to
			// connect" while the embedded server is coming right back up.
			if next.Health == nil && next.System == nil && sv.Health != nil &&
				(s.Config.Restarting || (!s.Config.restartSince.IsZero() && s.now().Sub(s.Config.restartSince) < restartWithin)) {
				sv.reading = false
				sv.stale = true
				return
			}
			next.Read, next.Active = s.now(), sv.Active
			if !readHooks || hooksRev != s.hookRevision {
				next.Hooks = sv.Hooks
			}
			next.StorageProbe = sv.StorageProbe
			next.readSeq, next.autoProbePending = mySeq, sv.autoProbePending
			// A remount can also retire a probe that hasn't answered yet.
			if next.System != nil {
				dl, tmp := next.DownloadsStorage(), next.TempStorage()
				if storageMoved(sv.DownloadsStorage(), dl) || storageMoved(sv.TempStorage(), tmp) ||
					(next.StorageProbe.Result != nil && !probeMatchesStorage(next.StorageProbe.Result, dl, tmp)) {
					next.invalidateStorageProbe()
				}
			}
			if !readAccounts || !s.accountsCurrent(version) || next.Accounts == nil {
				next.Accounts = sv.Accounts
			} else {
				s.accountsRead = s.now()
			}
			if next.System != nil {
				next.Active = append(next.Active, next.System.Jobs.Active)
				if len(next.Active) > activeSamples {
					next.Active = next.Active[len(next.Active)-activeSamples:]
				}
			}
			shouldAutoProbe := false
			if next.autoProbePending && next.System != nil && !next.StorageProbe.Testing {
				next.autoProbePending = false
				dl, tmp := next.DownloadsStorage(), next.TempStorage()
				hasNetwork := (dl != nil && dl.IsNetwork != nil && *dl.IsNetwork) || (tmp != nil && tmp.IsNetwork != nil && *tmp.IsNetwork)
				if rel := next.System.StorageRelation; rel != nil && rel.Recommendation == "cross_volume_untested" && !rel.ProbeCached && !hasNetwork {
					shouldAutoProbe = true
				}
			}
			*sv = next
			s.markDirty(DirtyHooks)
			s.accountListChanged()
			if shouldAutoProbe {
				s.ProbeStorage(false)
			}
		})
	}()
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

func readErrors(ctx context.Context, c *client.Client, now time.Time) *ErrorLogs {
	q := url.Values{"level": {"error"}, "since": {now.Add(-24 * time.Hour).UTC().Format(time.RFC3339)}, "limit": {strconv.Itoa(errorLimit)}}
	raw, err := c.Call(ctx, http.MethodGet, "/api/v1/logs", q, nil)
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Code == "feature_unavailable" {
		return &ErrorLogs{Off: true}
	}
	var v struct {
		Logs []struct {
			Time    time.Time `json:"time"`
			Message string    `json:"message"`
		} `json:"logs"`
	}
	if err != nil || json.Unmarshal(raw, &v) != nil {
		return nil
	}
	e := &ErrorLogs{Full: len(v.Logs) >= errorLimit}
	for _, l := range v.Logs {
		e.Times = append(e.Times, l.Time)
		e.Last = l.Message
	}
	return e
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
			s.refreshServer()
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
