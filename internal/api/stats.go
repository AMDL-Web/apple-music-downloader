package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/hooks"
	"github.com/SyngUp/amcore-hiro-go/schedule"
)

// The days query parameter of GET /stats: default and inclusive bounds.
const (
	statsDefaultDays = 14
	statsMinDays     = 1
	statsMaxDays     = 90
)

// statsCacheTTL is how long a GET /stats result is reused per days value.
// The queries scan every retained item, and dashboards poll the endpoint.
const statsCacheTTL = 30 * time.Second

// statsResponse is the Stats schema of openapi.yaml.
type statsResponse struct {
	GeneratedAt time.Time    `json:"generated_at"`
	Days        int          `json:"days"`
	Totals      statsTotals  `json:"totals"`
	Daily       []statsDay   `json:"daily"`
	Codecs      []statsCodec `json:"codecs"`
	Hooks       []statsHook  `json:"hooks"`
}

type statsTotals struct {
	Jobs            int   `json:"jobs"`
	TracksCompleted int   `json:"tracks_completed"`
	TracksSkipped   int   `json:"tracks_skipped"`
	TracksFailed    int   `json:"tracks_failed"`
	BytesWritten    int64 `json:"bytes_written"`
	DurationMS      int64 `json:"duration_ms"`
}

type statsDay struct {
	Date            string `json:"date"`
	TracksCompleted int    `json:"tracks_completed"`
	BytesWritten    int64  `json:"bytes_written"`
	JobsCompleted   int    `json:"jobs_completed"`
	JobsFailed      int    `json:"jobs_failed"`
}

type statsCodec struct {
	Codec      string `json:"codec"`
	BitDepth   int    `json:"bit_depth"`
	SampleRate int    `json:"sample_rate"`
	Tracks     int    `json:"tracks"`
}

type statsHookFailureSummary struct {
	Category     string     `json:"category"`
	ExitCode     *int       `json:"exit_code,omitempty"`
	StatusCode   *int       `json:"status_code,omitempty"`
	Failed       int        `json:"failed"`
	LastFailedAt *time.Time `json:"last_failed_at,omitempty"`
}

type statsHook struct {
	Name           string                   `json:"name"`
	Succeeded      int                      `json:"succeeded"`
	Failed         int                      `json:"failed"`
	LastFailedAt   *time.Time               `json:"last_failed_at,omitempty"`
	FailureSummary *statsHookFailureSummary `json:"failure_summary,omitempty"`
}

type statsFlightKey struct {
	days int
	rev  uint64
}

// statsCache holds the last GET /stats result per days value. The zero value
// is ready to use.
type statsCache struct {
	mu      sync.Mutex
	rev     uint64
	entries map[int]statsResponse
	flights schedule.FlightGroup[statsFlightKey, statsResponse]
}

func (c *statsCache) currentRev() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rev
}

// get returns the entry for days if it was generated less than statsCacheTTL
// before now.
func (c *statsCache) get(days int, now time.Time) (statsResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[days]
	if !ok || now.Sub(entry.GeneratedAt) >= statsCacheTTL || now.Before(entry.GeneratedAt) {
		return statsResponse{}, false
	}
	return entry, true
}

func (c *statsCache) put(ctx context.Context, entry statsResponse, rev uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Drop cancelled scans or results computed before a newer StateStats
	// invalidation cleared the cache.
	if ctx.Err() != nil || rev != c.rev {
		return
	}
	if c.entries == nil {
		c.entries = make(map[int]statsResponse, 1)
	}
	c.entries[entry.Days] = entry
}

// load shares an expensive scan across dashboards. Only the last departing
// waiter cancels it. Retain the actual scan time, including across UTC midnight.
func (c *statsCache) load(ctx context.Context, days int, now time.Time, read func(context.Context, time.Time, int) (db.Stats, error)) (statsResponse, error) {
	if hit, ok := c.get(days, now); ok {
		return hit, nil
	}
	rev := c.currentRev()
	return c.flights.Do(ctx, statsFlightKey{days: days, rev: rev}, func(fetch context.Context) (statsResponse, error) {
		if hit, ok := c.get(days, now); ok {
			return hit, nil
		}
		summary, err := read(fetch, now, days)
		if err != nil {
			return statsResponse{}, err
		}
		result := newStatsResponse(now, days, summary)
		c.put(fetch, result, rev)
		return result, nil
	})
}

// stats answers GET /stats?days=N.
func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	days := statsDefaultDays
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < statsMinDays || n > statsMaxDays {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "days must be an integer between 1 and 90")
			return
		}
		days = n
	}
	if s.hub != nil {
		s.statsCache.syncRev(s.hub.StateRev(domain.StateStats))
	}
	read := s.store.Stats
	if s.hub != nil {
		read = func(ctx context.Context, now time.Time, days int) (db.Stats, error) {
			summary, err := s.store.Stats(ctx, now, days)
			if err != nil {
				return db.Stats{}, err
			}
			// Sync again before statsCache.put so a scan that started before a
			// StateStats invalidation never populates the cache with stale data.
			s.statsCache.syncRev(s.hub.StateRev(domain.StateStats))
			return summary, nil
		}
	}
	resp, err := s.statsCache.load(r.Context(), days, s.clock().UTC(), read)
	if err != nil {
		writeStoreError(w, "read stats", err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func newStatsResponse(now time.Time, days int, summary db.Stats) statsResponse {
	t := summary.Totals
	resp := statsResponse{
		GeneratedAt: now,
		Days:        days,
		Totals: statsTotals{
			Jobs: t.Jobs, TracksCompleted: t.TracksCompleted, TracksSkipped: t.TracksSkipped,
			TracksFailed: t.TracksFailed, BytesWritten: t.BytesWritten, DurationMS: t.DurationMS,
		},
		Daily:  make([]statsDay, 0, len(summary.Daily)),
		Codecs: make([]statsCodec, 0, len(summary.Codecs)),
		Hooks:  make([]statsHook, 0, len(summary.Hooks)),
	}
	for _, d := range summary.Daily {
		resp.Daily = append(resp.Daily, statsDay{
			Date: d.Date, TracksCompleted: d.TracksCompleted, BytesWritten: d.BytesWritten,
			JobsCompleted: d.JobsCompleted, JobsFailed: d.JobsFailed,
		})
	}
	for _, c := range summary.Codecs {
		resp.Codecs = append(resp.Codecs, statsCodec{Codec: c.Codec, BitDepth: c.BitDepth, SampleRate: c.SampleRate, Tracks: c.Tracks})
	}
	for _, h := range summary.Hooks {
		sh := statsHook{Name: h.Name, Succeeded: h.Succeeded, Failed: h.Failed, LastFailedAt: h.LastFailedAt}
		if h.Failed > 0 {
			classified := hooks.ClassifyFailure(h.LastError)
			sh.FailureSummary = &statsHookFailureSummary{
				Category:     classified.Category,
				ExitCode:     classified.ExitCode,
				StatusCode:   classified.StatusCode,
				Failed:       h.Failed,
				LastFailedAt: h.LastFailedAt,
			}
		}
		resp.Hooks = append(resp.Hooks, sh)
	}
	return resp
}
