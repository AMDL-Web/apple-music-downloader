package hooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/domain"
)

// EventRecorder persists a domain event (e.g. so hook results show up in the
// job's SSE stream) without internal/hooks importing internal/jobs.
type EventRecorder func(ctx context.Context, ev domain.Event) error

// Runner executes one hook entry against a payload. There are two: the webhook
// and exec runners.
type Runner interface {
	Run(ctx context.Context, entry Entry, payload Payload) error
}

// retryDelay is the wait between two attempts of one hook execution.
const retryDelay = time.Second

// recordTimeout bounds one hook_started/hook_succeeded/hook_failed write. The
// writes run on a context of their own, so a hook cut short by Shutdown still
// records its outcome.
const recordTimeout = 5 * time.Second

// debounceUnit is the time unit of Entry.DebounceSeconds; tests shrink it.
var debounceUnit = time.Second

type debounceBatch struct {
	entry          Entry
	version        uint64
	gen            uint64
	sourceEvent    string
	firstAt        time.Time
	coalescedCount int
	lastJob        JobPayload
	lastResource   *ResourcePayload
	timer          *time.Timer
}

type hookPool struct {
	sem        chan struct{}
	maxWaiting int
	inFlight   int // running + waiting; guarded by Dispatcher.mu
}

// Dispatcher fans a job-lifecycle event out to every enabled hook entry that
// subscribes to it. Dispatch never blocks the caller: matching hooks run in
// background goroutines bounded by separate webhook and exec concurrency pools
// with bounded waiting queues.
type Dispatcher struct {
	active     []*ActiveRun // guarded by mu, in start order
	invalidate func()
	apply      ApplyUpdates
	// cfg is swapped whole by SetConfig when Editor writes hooks.yaml; an
	// execution already dispatched keeps the entry it started with.
	cfg         atomic.Pointer[Config]
	recorder    EventRecorder
	logger      *slog.Logger
	webhookPool hookPool
	execPool    hookPool

	// runner, when set, runs every entry in place of its type's runner. Tests
	// set it; NewDispatcher leaves it nil.
	runner Runner

	// runCtx is the parent of every hook attempt; abortRuns ends them all.
	// retryCtx, its child, ends retry waits and keeps further attempts from
	// starting. Shutdown cancels retryCtx when it begins and runCtx only when
	// its wait expires, so in-flight attempts drain first and are cut last.
	runCtx      context.Context
	abortRuns   context.CancelFunc
	retryCtx    context.Context
	stopRetries context.CancelFunc

	// mu guards wg.Add against a concurrent Shutdown, pending counts, pool
	// waiting counts, satRecording, cfgVersion, and debounced batches.
	mu           sync.Mutex
	closed       bool
	cfgVersion   uint64
	batches      map[string]*debounceBatch
	satRecording int
	wg           sync.WaitGroup
	wait         sync.Once
	done         chan struct{}

	// pending counts, per job id, how many dispatched hook executions haven't
	// recorded their terminal hook_succeeded/hook_failed event yet. A caller
	// deciding whether a job's event stream still has anything left to deliver
	// cannot rely on the job's own terminal event alone: hook executions are
	// fire-and-forget goroutines that can run for as long as the hook
	// timeout, well after the job itself reached a terminal status. See
	// Pending.
	pending map[string]int
	// onIdle, set by OnIdle and guarded by mu, runs when a job's pending
	// count drops to zero.
	onIdle func(jobID string)
}

func NewDispatcher(cfg Config, recorder EventRecorder, logger *slog.Logger) *Dispatcher {
	runCtx, abortRuns := context.WithCancel(context.Background())
	retryCtx, stopRetries := context.WithCancel(runCtx)
	d := &Dispatcher{
		recorder:    recorder,
		logger:      logger,
		webhookPool: hookPool{sem: make(chan struct{}, maxConcurrent), maxWaiting: maxWebhookQueued},
		execPool:    hookPool{sem: make(chan struct{}, maxConcurrent), maxWaiting: maxExecQueued},
		runCtx:      runCtx,
		abortRuns:   abortRuns,
		retryCtx:    retryCtx,
		stopRetries: stopRetries,
		batches:     map[string]*debounceBatch{},
		pending:     map[string]int{},
		done:        make(chan struct{}),
	}
	d.cfg.Store(&cfg)
	return d
}

func (d *Dispatcher) poolFor(entry Entry) *hookPool {
	if entry.Type == typeExec {
		return &d.execPool
	}
	return &d.webhookPool
}

// SetConfig replaces the configuration later events are dispatched with and
// cancels any pending debounced batches whose entry was removed, disabled, or
// retargeted so stale batches never deliver to a replaced destination.
func (d *Dispatcher) SetConfig(cfg Config) {
	d.mu.Lock()
	d.cfg.Store(&cfg)
	d.cfgVersion++
	for name, b := range d.batches {
		if !cfg.Enabled {
			if b.timer != nil {
				b.timer.Stop()
			}
			delete(d.batches, name)
			d.wg.Done()
			continue
		}
		idx := slices.IndexFunc(cfg.Entries, func(e Entry) bool { return e.Name == name })
		if idx < 0 || !cfg.Entries[idx].IsEnabled() || !sameDebounceEntry(b.entry, cfg.Entries[idx]) {
			if b.timer != nil {
				b.timer.Stop()
			}
			delete(d.batches, name)
			d.wg.Done()
			continue
		}
		// Keep surviving batches aligned with the new config version so later
		// events within the debounce window coalesce into this batch instead
		// of replacing the map slot and leaking its WaitGroup entry.
		b.version = d.cfgVersion
	}
	d.mu.Unlock()
}

func sameDebounceEntry(a, b Entry) bool {
	return a.Type == b.Type &&
		a.Preset == b.Preset &&
		a.URL == b.URL &&
		a.Method == b.Method &&
		a.Body == b.Body &&
		a.Secret == b.Secret &&
		a.DebounceSeconds == b.DebounceSeconds &&
		a.TimeoutSeconds == b.TimeoutSeconds &&
		a.MaxAttempts == b.MaxAttempts &&
		a.SkipEmpty == b.SkipEmpty &&
		slices.Equal(a.Events, b.Events) &&
		slices.Equal(a.JobTypes, b.JobTypes) &&
		maps.Equal(a.Headers, b.Headers)
}

// Listing is the public, sanitized view of the hooks configuration. It
// deliberately omits secret-bearing fields such as URLs, headers, commands,
// and working directories.
type Listing struct {
	ActiveRuns []domain.ActiveRun `json:"active_runs,omitempty"`
	Enabled    bool               `json:"enabled"`
	Entries    []ListedEntry      `json:"entries"`
	Warnings   []ExecWarning      `json:"warnings,omitempty"`
}

// ListedEntry is one entry of Listing. A webhook's address shows only as
// its origin (scheme and host), its headers only by name: the path, query,
// header values and body may hold tokens.
type ListedEntry struct {
	Protocol        string   `json:"protocol,omitempty"`
	Name            string   `json:"name"`
	Enabled         bool     `json:"enabled"`
	Type            string   `json:"type"`
	Events          []string `json:"events"`
	JobTypes        []string `json:"job_types"`
	SkipEmpty       bool     `json:"skip_empty,omitempty"`
	DebounceSeconds int      `json:"debounce_seconds,omitempty"`
	TimeoutSeconds  int      `json:"timeout_seconds,omitempty"`
	HasSecret       bool     `json:"has_secret,omitempty"`
	Preset          string   `json:"preset,omitempty"`
	Method          string   `json:"method,omitempty"`
	Origin          string   `json:"origin,omitempty"`
	HeaderNames     []string `json:"header_names,omitempty"`
	MaxAttempts     int      `json:"max_attempts,omitempty"`
	Revision        string   `json:"revision,omitempty"`
}

// List returns configured entries in file order. Nil-safe for deployments
// with no dispatcher configured.
func (d *Dispatcher) List() Listing {
	if d == nil {
		return listingOf(Default())
	}
	l := listingOf(*d.cfg.Load())
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, a := range d.active {
		l.ActiveRuns = append(l.ActiveRuns, *a)
	}
	return l
}

func listingOf(cfg Config) Listing {
	listing := Listing{Enabled: cfg.Enabled, Entries: make([]ListedEntry, 0, len(cfg.Entries))}
	for _, entry := range cfg.Entries {
		listing.Entries = append(listing.Entries, listedEntry(entry))
	}
	return listing
}

func listedEntry(entry Entry) ListedEntry {
	out := ListedEntry{
		Protocol:        entry.Protocol,
		Name:            entry.Name,
		Enabled:         entry.IsEnabled(),
		Type:            entry.Type,
		Events:          append([]string{}, entry.Events...),
		JobTypes:        append([]string{}, entry.JobTypes...),
		SkipEmpty:       entry.SkipEmpty,
		DebounceSeconds: entry.DebounceSeconds,
		TimeoutSeconds:  entry.TimeoutSeconds,
		HasSecret:       entry.Secret != "",
	}
	if entry.Type != typeWebhook {
		return out
	}
	out.Preset, out.Method, out.MaxAttempts = entry.Preset, entry.Method, entry.MaxAttempts
	if out.Method == "" {
		out.Method = http.MethodPost
	}
	if out.MaxAttempts < 1 {
		out.MaxAttempts = 1
	}
	if u, err := url.Parse(entry.URL); err == nil && u.Host != "" {
		out.Origin = u.Scheme + "://" + u.Host
	}
	for name := range entry.Headers {
		out.HeaderNames = append(out.HeaderNames, name)
	}
	sort.Strings(out.HeaderNames)
	out.Revision = EntryRevision(entry)
	return out
}

// EntryRevision computes a deterministic SHA-256 hex digest over every stored
// field of a webhook Entry (including URL, Headers, Body, and Secret). It never
// discloses credentials while letting clients enforce atomic optimistic
// concurrency via HTTP If-Match.
func EntryRevision(entry Entry) string {
	if entry.Type != typeWebhook {
		return ""
	}
	cp := entry
	cp.Events = slices.Clone(entry.Events)
	cp.JobTypes = slices.Clone(entry.JobTypes)
	if cp.Method == "" {
		cp.Method = http.MethodPost
	}
	if cp.MaxAttempts < 1 {
		cp.MaxAttempts = 1
	}
	enabled := entry.IsEnabled()
	cp.Enabled = &enabled
	raw, err := json.Marshal(cp)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// WouldDispatch reports whether any enabled hook entry could match event for
// job. Callers can check it before loading job items or record context when
// hooks are disabled or no entry subscribes to event/job type. Nil-safe.
func (d *Dispatcher) WouldDispatch(event string, job domain.Job) bool {
	if d == nil {
		return false
	}
	cfg := d.cfg.Load()
	if !cfg.Enabled || len(cfg.Entries) == 0 {
		return false
	}
	jobTypes := make([]string, 0, 3)
	jobTypes = append(jobTypes, job.Type)
	// Album records whose tracks were added individually also match "song"
	// hooks; include "song" conservatively so WouldDispatch never skips a match.
	if job.ResourceKind == domain.ResourceAlbum || job.Type == string(domain.ResourceAlbum) {
		jobTypes = append(jobTypes, "song")
	}
	if job.Trigger == domain.TriggerArtist {
		jobTypes = append(jobTypes, "artist")
	}
	emptyFinished := event == string(domain.EventJobFinished) && job.CompletedItems == 0
	for _, e := range cfg.Entries {
		if e.IsEnabled() && e.MatchesEvent(event) && slices.ContainsFunc(jobTypes, e.MatchesJobType) {
			if emptyFinished && e.SkipEmpty {
				continue
			}
			return true
		}
	}
	return false
}

// Dispatch is DispatchRun for a run with no record.
func (d *Dispatcher) Dispatch(event string, job domain.Job, items []domain.JobItem) {
	d.DispatchRun(event, job, items, RunContext{})
}

// DispatchRun evaluates every entry against the event and the run's job
// types, then launches the enabled matches asynchronously. A run's job types
// are its type (album, playlist, station or a 1.x type), plus song for an
// album record whose tracks were added one by one and artist for a run an
// artist link started. A notification preset skips a job_failed that will be
// retried. Safe to call with a no-op Dispatcher (nil-safe) so callers don't
// need to branch when hooks are disabled.
func (d *Dispatcher) DispatchRun(event string, job domain.Job, items []domain.JobItem, run RunContext) {
	if d == nil {
		return
	}
	cfg := d.cfg.Load()
	if !cfg.Enabled {
		return
	}
	jobTypes := []string{job.Type}
	if run.Resource != nil && run.Resource.Kind == string(domain.ResourceAlbum) && !run.WantedAll {
		jobTypes = append(jobTypes, "song")
	}
	if job.Trigger == domain.TriggerArtist {
		jobTypes = append(jobTypes, "artist")
	}
	willRetry := run.WillRetry && event == string(domain.EventJobFailed)
	emptyFinished := event == string(domain.EventJobFinished) && job.CompletedItems == 0
	matchEntries := func(c *Config) []Entry {
		if c == nil || !c.Enabled {
			return nil
		}
		var out []Entry
		for _, e := range c.Entries {
			if !e.IsEnabled() || !e.MatchesEvent(event) || !slices.ContainsFunc(jobTypes, e.MatchesJobType) {
				continue
			}
			if willRetry && e.skipsRetries() {
				continue
			}
			if emptyFinished && e.SkipEmpty {
				continue
			}
			out = append(out, e)
		}
		return out
	}
	if len(matchEntries(cfg)) == 0 {
		return
	}

	payload := BuildPayload(event, job, items, run)

	var accepted []Entry
	var debounced []Entry
	var saturated []Entry
	var dropped int
	now := time.Now()
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		// Only a worker that outlived its shutdown step gets here; the store
		// may already be closed, so the log is the only record.
		d.logger.Warn("hooks not run: the dispatcher has shut down", "job_id", job.ID, "hook_event", event)
		return
	}
	// Re-match under d.mu against the authoritative config snapshot so a
	// concurrent SetConfig cannot race a deleted or disabled hook into the
	// execution pools or debounce map.
	matched := matchEntries(d.cfg.Load())
	if len(matched) == 0 {
		d.mu.Unlock()
		return
	}
	for _, entry := range matched {
		if event == string(domain.EventJobFinished) && entry.DebounceSeconds > 0 && entry.isLibraryPreset() {
			debounced = append(debounced, entry)
			continue
		}
		pool := d.poolFor(entry)
		if pool.inFlight >= cap(pool.sem)+pool.maxWaiting {
			if d.satRecording < maxSatRecordActive {
				d.satRecording++
				d.wg.Add(1)
				d.pending[job.ID]++
				saturated = append(saturated, entry)
			} else {
				dropped++
			}
			continue
		}
		pool.inFlight++
		d.wg.Add(1)
		d.pending[job.ID]++
		accepted = append(accepted, entry)
	}
	for _, entry := range debounced {
		d.enqueueDebounceLocked(entry, payload, now)
	}
	d.mu.Unlock()

	if dropped > 0 {
		d.logger.Warn("hooks dropped: hook queue saturated", "job_id", job.ID, "hook_event", event, "dropped", dropped)
	}
	for _, entry := range saturated {
		go d.recordSaturated(entry, payload, payload.Job.ID, nil)
	}
	for _, entry := range accepted {
		go d.execute(entry, payload, payload.Job.ID, nil)
	}
}

// DispatchSystem fans out a non-job operational alert event
// (account_auth_failed, library_sync_failed, disk_check_issues) to every
// enabled entry that explicitly subscribes to event. job_types does not filter
// system events, and hook audit rows are recorded with an empty job_id.
func (d *Dispatcher) DispatchSystem(event string, sys SystemPayload) {
	if d == nil || !IsSystemEvent(event) {
		return
	}
	cfg := d.cfg.Load()
	if !cfg.Enabled {
		return
	}
	matchSystem := func(c *Config) []Entry {
		if c == nil || !c.Enabled {
			return nil
		}
		var out []Entry
		for _, e := range c.Entries {
			if e.IsEnabled() && e.MatchesEvent(event) {
				out = append(out, e)
			}
		}
		return out
	}
	if len(matchSystem(cfg)) == 0 {
		return
	}

	sysCopy := sys
	payload := Payload{
		Event:     event,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		System:    &sysCopy,
	}
	extra := map[string]any{"source_event": event}

	var accepted []Entry
	var saturated []Entry
	var dropped int
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		d.logger.Warn("system hooks not run: the dispatcher has shut down", "hook_event", event)
		return
	}
	matched := matchSystem(d.cfg.Load())
	if len(matched) == 0 {
		d.mu.Unlock()
		return
	}
	for _, entry := range matched {
		pool := d.poolFor(entry)
		if pool.inFlight >= cap(pool.sem)+pool.maxWaiting {
			if d.satRecording < maxSatRecordActive {
				d.satRecording++
				d.wg.Add(1)
				saturated = append(saturated, entry)
			} else {
				dropped++
			}
			continue
		}
		pool.inFlight++
		d.wg.Add(1)
		accepted = append(accepted, entry)
	}
	d.mu.Unlock()

	if dropped > 0 {
		d.logger.Warn("system hooks dropped: hook queue saturated", "hook_event", event, "dropped", dropped)
	}
	for _, entry := range saturated {
		go d.recordSaturated(entry, payload, "", extra)
	}
	for _, entry := range accepted {
		go d.execute(entry, payload, "", extra)
	}
}

func (d *Dispatcher) enqueueDebounceLocked(entry Entry, payload Payload, now time.Time) {
	debounce := time.Duration(entry.DebounceSeconds) * debounceUnit
	maxWait := min(4*debounce, time.Duration(maxDebounceSeconds)*debounceUnit)
	if b, ok := d.batches[entry.Name]; ok && b.version == d.cfgVersion {
		b.coalescedCount++
		b.lastJob = payload.Job
		b.lastResource = payload.Resource
		deadline := b.firstAt.Add(maxWait)
		next := now.Add(debounce)
		if next.After(deadline) {
			next = deadline
		}
		delay := time.Until(next)
		if delay < 0 {
			delay = 0
		}
		// Stop the old timer and bump the generation with a fresh AfterFunc
		// callback so an already-fired callback waiting for d.mu cannot flush
		// the rescheduled batch early.
		if b.timer != nil {
			b.timer.Stop()
		}
		b.gen++
		gen := b.gen
		b.timer = time.AfterFunc(delay, func() {
			d.fireBatch(entry.Name, b, gen)
		})
		return
	}
	b := &debounceBatch{
		entry:          entry,
		version:        d.cfgVersion,
		gen:            1,
		sourceEvent:    payload.Event,
		firstAt:        now,
		coalescedCount: 1,
		lastJob:        payload.Job,
		lastResource:   payload.Resource,
	}
	d.wg.Add(1)
	d.batches[entry.Name] = b
	b.timer = time.AfterFunc(debounce, func() {
		d.fireBatch(entry.Name, b, 1)
	})
}

func (d *Dispatcher) fireBatch(name string, batch *debounceBatch, gen uint64) {
	d.mu.Lock()
	if d.batches[name] != batch || batch.gen != gen {
		d.mu.Unlock()
		return
	}
	delete(d.batches, name)
	d.mu.Unlock()
	d.executeBatch(batch)
}

func (d *Dispatcher) executeBatch(batch *debounceBatch) {
	payload := Payload{
		Event:          batch.sourceEvent,
		Timestamp:      time.Now().UTC().Format(time.RFC3339),
		Job:            batch.lastJob,
		Resource:       batch.lastResource,
		CoalescedCount: batch.coalescedCount,
	}
	extra := map[string]any{
		"source_event":    batch.sourceEvent,
		"coalesced_count": batch.coalescedCount,
		"last_job_id":     batch.lastJob.ID,
	}

	pool := d.poolFor(batch.entry)
	d.mu.Lock()
	if pool.inFlight >= cap(pool.sem)+pool.maxWaiting {
		if d.satRecording < maxSatRecordActive {
			d.satRecording++
			d.mu.Unlock()
			d.recordSaturated(batch.entry, payload, "", extra)
			return
		}
		d.mu.Unlock()
		d.logger.Error("debounced hook dropped: hook queue saturated", "hook", SanitizeHookName(batch.entry.Name), "hook_event", batch.sourceEvent, "coalesced_count", batch.coalescedCount)
		d.wg.Done()
		return
	}
	pool.inFlight++
	d.mu.Unlock()

	d.execute(batch.entry, payload, "", extra)
}

func mergeExtra(base, add map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(add))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range add {
		out[k] = v
	}
	return out
}

func (d *Dispatcher) recordSaturated(entry Entry, payload Payload, recordJobID string, extra map[string]any) {
	defer func() {
		d.mu.Lock()
		d.satRecording--
		d.mu.Unlock()
		if recordJobID != "" {
			d.donePending(recordJobID)
		}
		d.wg.Done()
	}()
	logger := d.logger.With("job_id", recordJobID, "hook", SanitizeHookName(entry.Name), "hook_event", payload.Event)
	logger.Error("hook not run: execution queue saturated", "type", entry.Type)
	d.record(logger, entry, recordJobID, domain.EventHookFailed, "not run: hook queue saturated", mergeExtra(extra, map[string]any{"attempts": 0}))
}

// Pending reports whether jobID has any dispatched hook execution that
// hasn't recorded its terminal hook_succeeded/hook_failed event yet.
// Nil-safe so callers don't need to branch when hooks are disabled.
func (d *Dispatcher) Pending(jobID string) bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pending[jobID] > 0
}

func (d *Dispatcher) execute(entry Entry, payload Payload, recordJobID string, extra map[string]any) {
	pool := d.poolFor(entry)
	defer func() {
		d.mu.Lock()
		pool.inFlight--
		d.mu.Unlock()
		if recordJobID != "" {
			d.donePending(recordJobID)
		}
		d.wg.Done()
	}()
	logger := d.logger.With("job_id", recordJobID, "hook", SanitizeHookName(entry.Name), "hook_event", payload.Event)

	select {
	case pool.sem <- struct{}{}:
	case <-d.runCtx.Done():
		d.record(logger, entry, recordJobID, domain.EventHookFailed, "not run: the backend shut down first", mergeExtra(extra, map[string]any{"attempts": 0}))
		return
	}
	defer func() { <-pool.sem }()

	runner := d.runnerFor(entry)
	cmd, _ := runner.(*execRunner)
	if cmd != nil && entry.Protocol == ProtocolJSONL {
		defer d.track(cmd, entry.Name, recordJobID)()
	}

	d.record(logger, entry, recordJobID, domain.EventHookStarted, "", extra)
	logger.Debug("hook execution started")

	// max_attempts counts total attempts including the first; 0 (unset)
	// behaves as a single attempt.
	maxAttempts := entry.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	attemptTimeout := entry.Timeout()
	var lastErr error
	attempt := 0
	for attempt < maxAttempts {
		attempt++
		runCtx, cancel := context.WithTimeout(d.runCtx, attemptTimeout)
		start := time.Now()
		err := runner.Run(runCtx, entry, payload)
		duration := time.Since(start)
		cancel()
		if err == nil {
			summary := ""
			if cmd != nil && entry.Protocol == ProtocolJSONL {
				d.acceptResult(logger, entry, recordJobID, cmd.result)
				summary = cmd.result.Summary
			}
			d.record(logger, entry, recordJobID, domain.EventHookSucceeded, summary, mergeExtra(extra, map[string]any{
				"attempt": attempt, "duration_ms": duration.Milliseconds(),
			}))
			logger.Info("hook execution succeeded", "attempt", attempt, "duration_ms", duration.Milliseconds())
			return
		}
		lastErr = err
		logErr := any(err)
		if entry.Type == typeExec {
			// Exec errors may carry raw stderr tails with user flags or secrets;
			// emit only structured classification in process/diagnostic logs.
			logErr = ClassifyFailure(err.Error()).FormatDiagnostic()
		}
		if attempt < maxAttempts {
			logger.Warn("hook execution failed", "attempt", attempt, "max_attempts", maxAttempts, "duration_ms", duration.Milliseconds(), "error", logErr)
			if !d.waitRetry() {
				lastErr = fmt.Errorf("%w (not retried: the backend is shutting down)", lastErr)
				if entry.Type == typeExec {
					logErr = ClassifyFailure(lastErr.Error()).FormatDiagnostic()
				} else {
					logErr = lastErr
				}
				logger.Error("hook execution failed", "attempt", attempt, "max_attempts", maxAttempts, "duration_ms", duration.Milliseconds(), "error", logErr)
				break
			}
			continue
		}
		logger.Error("hook execution failed", "attempt", attempt, "max_attempts", maxAttempts, "duration_ms", duration.Milliseconds(), "error", logErr)
	}
	d.record(logger, entry, recordJobID, domain.EventHookFailed, lastErr.Error(), mergeExtra(extra, map[string]any{"attempts": attempt}))
}

// runnerFor picks the runner for an entry's type. validate has already
// rejected any other type.
func (d *Dispatcher) runnerFor(entry Entry) Runner {
	if d.runner != nil {
		return d.runner
	}
	if entry.Type == typeWebhook {
		return &webhookRunner{client: webhookClient}
	}
	return &execRunner{}
}

// waitRetry waits retryDelay before another attempt and reports whether to
// make it: false as soon as Shutdown has begun.
func (d *Dispatcher) waitRetry() bool {
	timer := time.NewTimer(retryDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return d.retryCtx.Err() == nil
	case <-d.retryCtx.Done():
		return false
	}
}

// donePending runs after this execution's terminal hook_succeeded/hook_failed
// event has already been recorded (record is called synchronously earlier in
// execute, before its deferred calls unwind), so Pending only ever drops to
// false once every dispatched execution's outcome is durably visible.
//
// When the last pending execution of a job ends, the idle callback runs, so a
// stream that saw the last hook event while the hook still counted as pending
// can end now instead of at its next re-drain.
func (d *Dispatcher) donePending(jobID string) {
	d.mu.Lock()
	d.pending[jobID]--
	idle := d.pending[jobID] <= 0
	if idle {
		delete(d.pending, jobID)
	}
	onIdle := d.onIdle
	d.mu.Unlock()
	if idle && onIdle != nil {
		onIdle(jobID)
	}
}

// OnIdle sets the function called with a job's id when its last pending hook
// execution ends.
func (d *Dispatcher) OnIdle(f func(jobID string)) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.onIdle = f
	d.mu.Unlock()
}

// record persists one hook lifecycle event through the recorder. It runs on
// its own bounded context, detached from the attempt that may just have been
// cut short. A failure is logged: the outcome then shows only in the logs.
func (d *Dispatcher) record(logger *slog.Logger, entry Entry, jobID string, eventType domain.EventType, message string, extra map[string]any) {
	d.recordItem(logger, entry, jobID, "", eventType, message, extra)
}

func (d *Dispatcher) recordItem(logger *slog.Logger, entry Entry, jobID, itemID string, eventType domain.EventType, message string, extra map[string]any) {
	if d.recorder == nil {
		return
	}
	fields := map[string]any{"hook": entry.Name}
	for k, v := range extra {
		fields[k] = v
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		logger.Error("encode hook event payload", "event_type", string(eventType), "error", err)
		raw = nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), recordTimeout)
	defer cancel()
	if err := d.recorder(ctx, domain.Event{
		JobID: jobID, ItemID: itemID, Type: eventType, Phase: entry.Name, Message: message, Payload: raw,
	}); err != nil {
		logger.Error("record hook event", "event_type", string(eventType), "error", err)
	}
}

// Shutdown stops accepting new hook work, stops retries, and waits for
// in-flight attempts to finish, up to ctx's deadline, so the process doesn't
// exit mid-webhook on SIGTERM. When the deadline expires it cancels every
// remaining attempt (each then records hook_failed) and returns ctx's error;
// call Wait to see them exit. Any Dispatch call after Shutdown has begun is
// silently dropped instead of racing wg.Add against wg.Wait.
func (d *Dispatcher) Shutdown(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	d.closed = true
	var toFlush []*debounceBatch
	for name, b := range d.batches {
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(d.batches, name)
		toFlush = append(toFlush, b)
	}
	d.mu.Unlock()
	d.stopRetries()
	for _, b := range toFlush {
		go d.executeBatch(b)
	}
	if err := d.Wait(ctx); err != nil {
		d.abortRuns()
		return err
	}
	return nil
}

// Wait waits for hook executions after Shutdown has stopped new dispatches.
// It can be called again with a longer-lived context after a bounded shutdown
// wait expires, ensuring dependencies are not closed under active hooks.
func (d *Dispatcher) Wait(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.wait.Do(func() {
		go func() {
			d.wg.Wait()
			close(d.done)
		}()
	})
	select {
	case <-d.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
