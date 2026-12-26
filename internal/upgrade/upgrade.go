// Package upgrade hosts pluggable, non-mandatory major-upgrade migration tools
// (such as lossless Faststart M4A container migration) with serialized
// execution, cancellation, progress reporting, and config_meta persistence.
package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"amdl/internal/domain"
)

const (
	// ToolIDFaststartM4A is the stable identifier of the lossless faststart
	// M4A container migration tool introduced alongside PR #344.
	ToolIDFaststartM4A = "faststart-m4a-v1"
	// ToolIDALACToFLAC is the stable identifier of the lossless ALAC-to-FLAC
	// library migration tool introduced alongside #360.
	ToolIDALACToFLAC = "alac-to-flac-v1"
	// ToolIDALACRepair is the stable identifier of the remote v2 exact lossless
	// ALAC escape-frame repair maintenance tool.
	ToolIDALACRepair = "alac-remote-repair-v1"

	// ScopeDB scans only files recorded as done in amdl.db.
	ScopeDB = "db"
	// ScopeDir scans all matching audio files under download.downloads_dir (and
	// syncs DB metadata for any DB-tracked entries encountered).
	ScopeDir = "dir"

	// CoverModeAllJPEG converts or re-fetches all non-JPEG embedded covers as
	// JPEG (default).
	CoverModeAllJPEG = "all_jpeg"
	// CoverModeOversized replaces only embedded covers exceeding FLAC's 16 MiB
	// picture block limit with JPEG.
	CoverModeOversized = "oversized"
	// CoverModeNone never replaces embedded covers; tracks exceeding 16 MiB
	// fail with an error and are skipped without modifying the source .m4a.
	CoverModeNone = "none"
)

// Tool lifecycle states.
const (
	StateIdle      = "idle"
	StateScanning  = "scanning"
	StateRunning   = "running"
	StateDone      = "done"
	StateCancelled = "cancelled"
	StateFailed    = "failed"
)

// Sentinel errors mapped by HTTP handlers.
var (
	ErrUnknownTool = errors.New("unknown upgrade tool")
	ErrBusy        = errors.New("another upgrade task is already running")
	ErrNotRunning  = errors.New("upgrade tool is not running")
)

// Options configures a scan or run of an upgrade tool.
type Options struct {
	confirmedPlan string
	// Scope selects "db" (default) or "dir" for file-scanning tools.
	Scope string `json:"scope,omitempty"`
	// Dir optionally selects a custom directory to scan when Scope is "dir"
	// (defaults to download.downloads_dir when empty).
	Dir string `json:"dir,omitempty"`
	// PreserveModTime keeps source file modification times when rewriting files.
	// Nil defaults to true.
	PreserveModTime *bool `json:"preserve_mtime,omitempty"`
	// CompressionLevel selects FLAC encoder effort (0..8) for alac-to-flac-v1.
	// Nil defaults to 5.
	CompressionLevel *int `json:"flac_compression_level,omitempty"`
	// CoverMode controls embedded cover handling during alac-to-flac-v1:
	// "all_jpeg" (default, convert all non-JPEG covers to JPEG), "oversized"
	// (replace only covers > 16 MiB with JPEG), or "none" (keep original
	// covers; fail and skip tracks exceeding 16 MiB).
	CoverMode string `json:"cover_mode,omitempty"`
}

// EffectiveScope returns Scope normalized to ScopeDB or ScopeDir.
func (o Options) EffectiveScope() string {
	if o.Scope == ScopeDir {
		return ScopeDir
	}
	return ScopeDB
}

// EffectivePreserveModTime returns true unless PreserveModTime is explicitly false.
func (o Options) EffectivePreserveModTime() bool {
	if o.PreserveModTime == nil {
		return true
	}
	return *o.PreserveModTime
}

// EffectiveCompressionLevel returns CompressionLevel clamped to 0..8, defaulting to 5.
func (o Options) EffectiveCompressionLevel() int {
	if o.CompressionLevel == nil {
		return 5
	}
	return min(8, max(0, *o.CompressionLevel))
}

// EffectiveCoverMode returns CoverMode normalized to one of the valid modes,
// defaulting to CoverModeAllJPEG.
func (o Options) EffectiveCoverMode() string {
	switch o.CoverMode {
	case CoverModeAllJPEG, CoverModeOversized, CoverModeNone:
		return o.CoverMode
	default:
		return CoverModeAllJPEG
	}
}

// BoolPtr returns a pointer to b.
func BoolPtr(b bool) *bool { return &b }

// IntPtr returns a pointer to n.
func IntPtr(n int) *int { return &n }

// MaxProbePreviewFiles caps per-category preview file lists in ProbeSummary so
// persisted config_meta JSON and API snapshots stay compact on large libraries.
// Counters (DamagedSources, ExistingFLAC, DBPathSync) always hold exact totals.
const MaxProbePreviewFiles = 200

// ProbeDamagedFile describes one actionable ALAC .m4a file whose upstream Apple
// Music source has recorded or detected ALAC escape-frame damage, meaning the
// transcoded FLAC preserves the current decoded audio rather than strictly
// bit-perfect lossless audio.
type ProbeDamagedFile struct {
	Path                string `json:"path"`
	DamagedEscapeFrames int    `json:"damaged_escape_frames,omitempty"`
	PatchedPackets      int    `json:"patched_packets,omitempty"`
	Concealed           bool   `json:"concealed,omitempty"`
	Untouched           bool   `json:"untouched,omitempty"`
	SampleRate          int    `json:"sample_rate,omitempty"`
	FrameIndices        []int  `json:"frame_indices,omitempty"`
	SamplesPerFrame     uint32 `json:"samples_per_frame,omitempty"`
}

// ProbeSummary is the result of a read-only dry-run scan.
type ProbeSummary struct {
	plan              string
	Scanned           int                `json:"scanned"`
	Actionable        int                `json:"actionable"`
	MetadataPadding   int                `json:"metadata_padding,omitempty"`
	PaddingChecked    bool               `json:"padding_checked,omitempty"`
	Compliant         int                `json:"compliant"`
	Unsupported       int                `json:"unsupported"`
	Missing           int                `json:"missing"`
	EstimatedBytes    int64              `json:"estimated_bytes"`
	OversizedCovers   int                `json:"oversized_covers,omitempty"`
	DamagedSources    int                `json:"damaged_sources,omitempty"`
	DamagedFiles      []ProbeDamagedFile `json:"damaged_files,omitempty"`
	ExistingFLAC      int                `json:"existing_flac,omitempty"`
	ExistingFLACFiles []string           `json:"existing_flac_files,omitempty"`
	DBPathSync        int                `json:"db_path_sync,omitempty"`
	DBPathSyncFiles   []string           `json:"db_path_sync_files,omitempty"`
	Scope             string             `json:"scope"`
	CompletedAt       *time.Time         `json:"completed_at,omitempty"`
}

// RunProgress captures live progress while scanning or migrating.
type RunProgress struct {
	Phase           string     `json:"phase"`
	Processed       int        `json:"processed"`
	Total           int        `json:"total"`
	Migrated        int        `json:"migrated"`
	Skipped         int        `json:"skipped"`
	Failed          int        `json:"failed"`
	BytesDone       int64      `json:"bytes_done"`
	BytesTotal      int64      `json:"bytes_total"`
	CurrentItem     string     `json:"current_item,omitempty"`
	RateBytesPerSec int64      `json:"rate_bytes_per_sec,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
}

// RunSummary captures the final outcome of a migration run.
type RunSummary struct {
	remaining            *ProbeSummary
	migratedSourceBytes  int64
	affectedRefs         []domain.ResourceRef
	recordChangesEmitted bool
	Migrated             int        `json:"migrated"`
	Synced               int        `json:"synced,omitempty"`
	Skipped              int        `json:"skipped"`
	Failed               int        `json:"failed"`
	BytesWritten         int64      `json:"bytes_written"`
	DurationMS           int64      `json:"duration_ms"`
	LastError            string     `json:"last_error,omitempty"`
	Cancelled            bool       `json:"cancelled,omitempty"`
	CompletedAt          *time.Time `json:"completed_at,omitempty"`
}

// AffectedRefs returns a copy of the library records modified by the run.
func (s RunSummary) AffectedRefs() []domain.ResourceRef {
	if len(s.affectedRefs) == 0 {
		return nil
	}
	return append([]domain.ResourceRef(nil), s.affectedRefs...)
}

// RecordChangesEmitted reports whether the tool already emitted per-record
// record_changed events via its own callback (such as ALACRepairTool.OnRepaired),
// letting listeners avoid duplicate broadcasts while still invalidating views.
func (s RunSummary) RecordChangesEmitted() bool {
	return s.recordChangesEmitted
}

// ToolSnapshot is the read-only state returned by List and API endpoints.
type ToolSnapshot struct {
	SupportsTagPadding bool          `json:"supports_tag_padding,omitempty"`
	ID                 string        `json:"id"`
	MinVersion         string        `json:"min_version"`
	State              string        `json:"state"`
	Dismissed          bool          `json:"dismissed"`
	DismissedAt        *time.Time    `json:"dismissed_at,omitempty"`
	Options            Options       `json:"options"`
	Probe              *ProbeSummary `json:"probe,omitempty"`
	Progress           *RunProgress  `json:"progress,omitempty"`
	LastRun            *RunSummary   `json:"last_run,omitempty"`
	LastError          string        `json:"last_error,omitempty"`
}

// Tool is a pluggable post-backend migration tool.
type Tool interface {
	ID() string
	MinVersion() string
	DefaultOptions() Options
	Probe(ctx context.Context, opts Options, onProgress func(RunProgress)) (ProbeSummary, error)
	Run(ctx context.Context, opts Options, onProgress func(RunProgress)) (RunSummary, error)
}

// MetaStore persists per-tool upgrade state in amdl.db's config_meta table.
type MetaStore interface {
	GetConfigMeta(ctx context.Context, key string) (string, bool, error)
	SetConfigMeta(ctx context.Context, key, value string) error
}

// FilesVersioner is optionally implemented by MetaStore (such as *db.Store) to
// provide O(1) lock-free done-file revision counters that distinguish external
// library mutations (downloads, resets, deletions, disk checks) from upgrade
// tool writes (faststart, FLAC migration, ALAC repair).
type FilesVersioner interface {
	FilesVersion() (external, upgrade uint64)
}

// FilesFingerprinter is optionally implemented by MetaStore (such as *db.Store
// or test stubs) to let Manager detect library file changes and hide stale
// cached probe summaries without blocking readers.
type FilesFingerprinter interface {
	FilesFingerprint(ctx context.Context) (string, error)
}

// staleConfirmedPlan is a non-empty plan digest sentinel that can never match
// any real hex SHA-256 pendingPlan digest. Retaining it after an external file
// mutation forces plan-checked tools (such as FaststartTool) to require a fresh
// scan review instead of bypassing confirmation with an empty confirmedPlan.
const staleConfirmedPlan = "stale:rescan-required"

type persistedToolState struct {
	Plan             string        `json:"plan,omitempty"`
	ConfirmedPlan    string        `json:"confirmed_plan,omitempty"`
	FilesFingerprint string        `json:"files_fingerprint,omitempty"`
	Dismissed        bool          `json:"dismissed,omitempty"`
	DismissedAt      *time.Time    `json:"dismissed_at,omitempty"`
	Options          Options       `json:"options,omitempty"`
	Probe            *ProbeSummary `json:"probe,omitempty"`
	LastRun          *RunSummary   `json:"last_run,omitempty"`
}

type toolEntry struct {
	tool          Tool
	state         string
	dismissed     bool
	dismissedAt   *time.Time
	options       Options
	probe         *ProbeSummary
	probeFilesFP  string
	confirmedPlan string
	progress      *RunProgress
	lastRun       *RunSummary
	lastError     string
}

// Manager coordinates registered upgrade tools, ensuring at most one scan or
// migration runs at a time while keeping status snapshots lock-free for readers.
type Manager struct {
	mu            sync.Mutex
	persistSem    chan struct{}
	order         []string
	tools         map[string]*toolEntry
	meta          MetaStore
	logger        *slog.Logger
	onChange      func()
	onTransition  func()
	onRunFinished []func(id string, summary RunSummary)
	now           func() time.Time

	activeID     string
	activeCancel context.CancelFunc
	wg           sync.WaitGroup
	closed       bool
}

// NewManager constructs a Manager with the provided tools and optional MetaStore.
func NewManager(meta MetaStore, logger *slog.Logger, tools ...Tool) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	m := &Manager{
		persistSem: make(chan struct{}, 1),
		tools:      make(map[string]*toolEntry, len(tools)),
		meta:       meta,
		logger:     logger,
		now:        func() time.Time { return time.Now().UTC() },
	}
	ctx := context.Background()
	for _, t := range tools {
		if t == nil || t.ID() == "" {
			continue
		}
		id := t.ID()
		if _, exists := m.tools[id]; exists {
			continue
		}
		entry := &toolEntry{
			tool:    t,
			state:   StateIdle,
			options: t.DefaultOptions(),
		}
		if meta != nil {
			if raw, ok, err := meta.GetConfigMeta(ctx, metaKey(id)); err == nil && ok && raw != "" {
				var ps persistedToolState
				if json.Unmarshal([]byte(raw), &ps) == nil {
					entry.dismissed = ps.Dismissed
					entry.dismissedAt = ps.DismissedAt
					if ps.Options.Scope != "" || ps.Options.Dir != "" || ps.Options.PreserveModTime != nil || ps.Options.CompressionLevel != nil || ps.Options.CoverMode != "" {
						entry.options = mergeOptions(entry.options, ps.Options)
					}
					entry.probe = ps.Probe
					entry.probeFilesFP = ps.FilesFingerprint
					entry.confirmedPlan = ps.ConfirmedPlan
					if entry.confirmedPlan == "" && ps.Plan != "" {
						entry.confirmedPlan = ps.Plan
					}
					// Older scans classified all head-moov files as compliant.
					// Keep the user's dismissal and options, not the stale counts.
					if id == ToolIDFaststartM4A && ps.Probe != nil {
						if !ps.Probe.PaddingChecked || ps.Plan == "" {
							entry.probe = nil
							entry.probeFilesFP = ""
						} else {
							entry.probe.plan = ps.Plan
						}
					}
					// Expire persisted display probe snapshots whenever the
					// library's done-file revision or downloads_dir changed,
					// while keeping confirmedPlan intact so a stale StartRun
					// can never bypass plan confirmation.
					curState := m.sampleToolFilesState(ctx, t)
					if entry.probe != nil && curState.hasFP && entry.probeFilesFP != curState.fp {
						entry.probe = nil
						entry.probeFilesFP = ""
					}
					entry.lastRun = ps.LastRun
				}
			}
		}
		m.order = append(m.order, id)
		m.tools[id] = entry
	}
	return m
}

// SetOnChange registers a callback fired whenever tool state or progress updates.
func (m *Manager) SetOnChange(fn func()) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

// SetOnTransition registers a callback fired only on discrete lifecycle
// transitions (scan/run start, completion, failure, cancellation, dismissal),
// skipping high-frequency per-file progress ticks.
func (m *Manager) SetOnTransition(fn func()) {
	m.mu.Lock()
	m.onTransition = fn
	m.mu.Unlock()
}

// AddOnRunFinished appends a callback fired after a migration run completes
// (including partial, failed, or cancelled runs) and its state has been saved.
func (m *Manager) AddOnRunFinished(fn func(id string, summary RunSummary)) {
	if fn == nil {
		return
	}
	m.mu.Lock()
	m.onRunFinished = append(m.onRunFinished, fn)
	m.mu.Unlock()
}

type downloadsDirProvider interface {
	DownloadsDir() string
}

type toolDownloadsDirProvider interface {
	EffectiveDownloadsDir() string
}

type filesStateSample struct {
	ext    uint64
	upg    uint64
	hasVer bool
	dir    string
	fp     string
	hasFP  bool
}

func normalizeDownloadsDir(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return filepath.Clean(domain.AbsolutePath(trimmed))
}

func (m *Manager) effectiveDownloadsDir(t Tool) string {
	if p, ok := t.(toolDownloadsDirProvider); ok && p != nil {
		if dir := normalizeDownloadsDir(p.EffectiveDownloadsDir()); dir != "" {
			return dir
		}
	}
	if p, ok := m.meta.(downloadsDirProvider); ok && p != nil {
		return normalizeDownloadsDir(p.DownloadsDir())
	}
	return ""
}

// sampleToolFilesState captures a single consistent snapshot of both done-file
// revision counters and the effective normalized downloads root so comparison
// and cache tagging never split across two separate reads.
func (m *Manager) sampleToolFilesState(ctx context.Context, t Tool) filesStateSample {
	dir := m.effectiveDownloadsDir(t)
	if v, ok := m.meta.(FilesVersioner); ok && v != nil {
		ext, upg := v.FilesVersion()
		return filesStateSample{
			ext:    ext,
			upg:    upg,
			hasVer: true,
			dir:    dir,
			fp:     fmt.Sprintf("v3:%d:%d:%s", ext, upg, dir),
			hasFP:  true,
		}
	}
	if fp, ok := m.meta.(FilesFingerprinter); ok && fp != nil {
		if val, err := fp.FilesFingerprint(ctx); err == nil {
			if dir != "" {
				val = val + "|" + dir
			}
			return filesStateSample{
				dir:   dir,
				fp:    val,
				hasFP: true,
			}
		}
	}
	if dir != "" {
		return filesStateSample{
			dir:   dir,
			fp:    "v3:0:0:" + dir,
			hasFP: true,
		}
	}
	return filesStateSample{}
}

// InvalidateProbes clears cached display probe summaries for all idle tools so
// the next view or explicit rescan starts from fresh disk/DB state, while
// retaining each tool's confirmedPlan so StartRun cannot bypass plan review.
func (m *Manager) InvalidateProbes() {
	type pendingSave struct {
		id string
		ps persistedToolState
	}
	_ = m.lockPersist(context.Background())
	m.mu.Lock()
	var toSave []pendingSave
	for _, id := range m.order {
		e := m.tools[id]
		if e.probe == nil || e.state == StateScanning || e.state == StateRunning {
			continue
		}
		if e.confirmedPlan == "" && e.probe.plan != "" {
			e.confirmedPlan = e.probe.plan
		}
		e.probe = nil
		e.probeFilesFP = ""
		toSave = append(toSave, pendingSave{id: id, ps: persistedFromEntry(e)})
	}
	cb, tr := m.onChange, m.onTransition
	m.mu.Unlock()
	if len(toSave) == 0 {
		m.unlockPersist()
		return
	}
	for _, item := range toSave {
		m.saveState(item.id, item.ps)
	}
	m.unlockPersist()
	if cb != nil {
		cb()
	}
	if tr != nil {
		tr()
	}
}

// List returns memory-only snapshots of every registered tool in deterministic
// order without acquiring persistSem or blocking on metadata writes.
func (m *Manager) List() []ToolSnapshot {
	ctx := context.Background()
	states := make([]filesStateSample, len(m.order))
	for i, id := range m.order {
		states[i] = m.sampleToolFilesState(ctx, m.tools[id].tool)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ToolSnapshot, 0, len(m.order))
	for i, id := range m.order {
		out = append(out, snapshotOfWithFP(m.tools[id], states[i].fp, states[i].hasFP))
	}
	return out
}

// Get returns one tool's memory-only snapshot or ErrUnknownTool without
// acquiring persistSem or blocking on metadata writes.
func (m *Manager) Get(id string) (ToolSnapshot, error) {
	e, ok := m.tools[id]
	if !ok {
		return ToolSnapshot{}, fmt.Errorf("%w: %s", ErrUnknownTool, id)
	}
	st := m.sampleToolFilesState(context.Background(), e.tool)
	m.mu.Lock()
	defer m.mu.Unlock()
	return snapshotOfWithFP(e, st.fp, st.hasFP), nil
}

// StartScan begins an asynchronous read-only probe for tool id.
func (m *Manager) StartScan(id string, opts Options) (ToolSnapshot, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ToolSnapshot{}, context.Canceled
	}
	e, ok := m.tools[id]
	if !ok {
		m.mu.Unlock()
		return ToolSnapshot{}, fmt.Errorf("%w: %s", ErrUnknownTool, id)
	}
	if m.activeID != "" {
		m.mu.Unlock()
		return ToolSnapshot{}, ErrBusy
	}
	merged := mergeOptions(e.options, opts)
	e.options = merged
	e.state = StateScanning
	e.lastError = ""
	started := m.now()
	e.progress = &RunProgress{Phase: "scanning", StartedAt: &started}
	ctx, cancel := context.WithCancel(context.Background())
	m.activeID = id
	m.activeCancel = cancel
	snap := snapshotOf(e)
	m.wg.Add(1)
	cb, tr := m.onChange, m.onTransition
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	if tr != nil {
		tr()
	}

	go func() {
		defer m.wg.Done()
		defer cancel()
		preState := m.sampleToolFilesState(ctx, e.tool)
		summary, err := e.tool.Probe(ctx, merged, func(p RunProgress) {
			p.Phase = "scanning"
			p.StartedAt = &started
			m.mu.Lock()
			if m.activeID == id {
				cp := p
				e.progress = &cp
			}
			cb := m.onChange
			m.mu.Unlock()
			if cb != nil {
				cb()
			}
		})

		doneAt := m.now()
		_ = m.lockPersist(context.Background())
		m.mu.Lock()
		if m.activeID == id {
			m.activeID = ""
			m.activeCancel = nil
		}
		e.progress = nil
		switch {
		case err == nil:
			summary.CompletedAt = &doneAt
			cp := summary
			e.probe = &cp
			e.probeFilesFP = preState.fp
			e.confirmedPlan = summary.plan
			e.state = StateIdle
			e.lastError = ""
		case errors.Is(err, context.Canceled):
			e.state = StateCancelled
			e.lastError = ""
		default:
			e.state = StateFailed
			e.lastError = err.Error()
		}
		ps := persistedFromEntry(e)
		cb, tr := m.onChange, m.onTransition
		m.mu.Unlock()

		m.saveState(id, ps)
		m.unlockPersist()
		if cb != nil {
			cb()
		}
		if tr != nil {
			tr()
		}
	}()

	return snap, nil
}

// StartRun begins an asynchronous migration run for tool id.
func (m *Manager) StartRun(id string, opts Options) (ToolSnapshot, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ToolSnapshot{}, context.Canceled
	}
	e, ok := m.tools[id]
	if !ok {
		m.mu.Unlock()
		return ToolSnapshot{}, fmt.Errorf("%w: %s", ErrUnknownTool, id)
	}
	if m.activeID != "" {
		m.mu.Unlock()
		return ToolSnapshot{}, ErrBusy
	}
	merged := mergeOptions(e.options, opts)
	e.options = merged
	if e.confirmedPlan != "" {
		merged.confirmedPlan = e.confirmedPlan
	} else if e.probe != nil && e.probe.plan != "" {
		merged.confirmedPlan = e.probe.plan
	}
	e.state = StateRunning
	e.lastError = ""
	started := m.now()
	e.progress = &RunProgress{Phase: "running", StartedAt: &started}
	ctx, cancel := context.WithCancel(context.Background())
	m.activeID = id
	m.activeCancel = cancel
	snap := snapshotOf(e)
	m.wg.Add(1)
	cb, tr := m.onChange, m.onTransition
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
	if tr != nil {
		tr()
	}

	go func() {
		defer m.wg.Done()
		defer cancel()
		startState := m.sampleToolFilesState(ctx, e.tool)
		summary, err := e.tool.Run(ctx, merged, func(p RunProgress) {
			if p.Phase == "" {
				p.Phase = "running"
			}
			p.StartedAt = &started
			m.mu.Lock()
			if m.activeID == id {
				cp := p
				e.progress = &cp
			}
			cb := m.onChange
			m.mu.Unlock()
			if cb != nil {
				cb()
			}
		})

		doneAt := m.now()
		_ = m.lockPersist(context.Background())
		// Sample once so externalChanged comparison and post-run cache tagging
		// always come from the exact same atomic state snapshot.
		endState := m.sampleToolFilesState(context.Background(), e.tool)
		type pendingSave struct {
			id string
			ps persistedToolState
		}
		var otherSaves []pendingSave
		mutated := summary.Migrated > 0 || summary.Synced > 0 || len(summary.affectedRefs) > 0
		dirChanged := startState.dir != endState.dir
		externalChanged := dirChanged ||
			(startState.hasVer && endState.hasVer && endState.ext != startState.ext) ||
			(!startState.hasVer && startState.hasFP && endState.hasFP && !mutated && endState.fp != startState.fp)
		m.mu.Lock()
		if m.activeID == id {
			m.activeID = ""
			m.activeCancel = nil
		}
		e.progress = nil
		summary.CompletedAt = &doneAt
		summary.DurationMS = doneAt.Sub(started).Milliseconds()
		if externalChanged {
			// External writes (e.g. new downloads, resets, or downloads_dir
			// switches) landed while this run was executing, so any pre-run
			// remaining snapshot is stale. Discard the display probe and pin a
			// non-matching confirmedPlan so plan-checked tools cannot bypass a
			// fresh review.
			hadPlan := e.confirmedPlan != "" || (summary.remaining != nil && summary.remaining.plan != "")
			e.probe = nil
			e.probeFilesFP = ""
			if hadPlan {
				e.confirmedPlan = staleConfirmedPlan
			}
			summary.remaining = nil
		} else if summary.remaining != nil {
			e.probe = summary.remaining
			e.probe.CompletedAt = &doneAt
			e.probeFilesFP = endState.fp
			if summary.remaining.plan != "" {
				e.confirmedPlan = summary.remaining.plan
			}
			summary.remaining = nil
		} else if e.probe != nil && (summary.Migrated > 0 || summary.Synced > 0) {
			if startState.hasFP && e.probeFilesFP != startState.fp {
				// Pre-run probe was already stale before StartRun began; do not
				// extrapolate counts or re-stamp it to endState.fp.
				e.probe = nil
				e.probeFilesFP = ""
			} else {
				p := cloneProbeSummary(e.probe)
				p.Actionable = max(0, p.Actionable-summary.Migrated)
				p.DBPathSync = max(0, p.DBPathSync-summary.Synced)
				p.Compliant += summary.Migrated + summary.Synced
				if summary.migratedSourceBytes > 0 {
					p.EstimatedBytes = max(0, p.EstimatedBytes-summary.migratedSourceBytes)
				}
				if p.Actionable == 0 {
					p.EstimatedBytes = 0
					p.DamagedSources = 0
					p.DamagedFiles = nil
				}
				if p.DBPathSync == 0 {
					p.DBPathSyncFiles = nil
				}
				e.probe = p
				e.probeFilesFP = endState.fp
			}
		} else if e.probe != nil && len(summary.affectedRefs) > 0 {
			// DB state was reconciled without Migrated/Synced counters (e.g.
			// already-clean ALAC files); drop the pre-run probe so the next
			// view rescans fresh counts.
			e.probe = nil
			e.probeFilesFP = ""
		}
		// Other tools' cached display probes may now be stale because files on
		// disk/DB changed; keep their confirmedPlan intact so they never bypass
		// confirmation on a subsequent StartRun.
		if mutated {
			for _, otherID := range m.order {
				oe := m.tools[otherID]
				if otherID == id || oe.probe == nil || oe.state == StateScanning || oe.state == StateRunning {
					continue
				}
				if oe.confirmedPlan == "" && oe.probe.plan != "" {
					oe.confirmedPlan = oe.probe.plan
				}
				oe.probe = nil
				oe.probeFilesFP = ""
				otherSaves = append(otherSaves, pendingSave{id: otherID, ps: persistedFromEntry(oe)})
			}
		}
		switch {
		case err == nil && !summary.Cancelled && summary.Failed == 0:
			cp := summary
			e.lastRun = &cp
			e.state = StateDone
			e.lastError = summary.LastError
		case err == nil && !summary.Cancelled && summary.Failed > 0:
			cp := summary
			e.lastRun = &cp
			e.state = StateFailed
			e.lastError = summary.LastError
			if e.lastError == "" {
				e.lastError = fmt.Sprintf("%d file(s) failed to migrate", summary.Failed)
			}
		case errors.Is(err, context.Canceled) || summary.Cancelled:
			summary.Cancelled = true
			cp := summary
			e.lastRun = &cp
			e.state = StateCancelled
			e.lastError = ""
		default:
			summary.LastError = err.Error()
			cp := summary
			e.lastRun = &cp
			e.state = StateFailed
			e.lastError = err.Error()
		}
		ps := persistedFromEntry(e)
		finalSummary := summary
		cb, tr := m.onChange, m.onTransition
		finishedHooks := make([]func(string, RunSummary), len(m.onRunFinished))
		copy(finishedHooks, m.onRunFinished)
		m.mu.Unlock()

		m.saveState(id, ps)
		for _, item := range otherSaves {
			m.saveState(item.id, item.ps)
		}
		m.unlockPersist()
		for _, fn := range finishedHooks {
			fn(id, finalSummary)
		}
		if cb != nil {
			cb()
		}
		if tr != nil {
			tr()
		}
	}()

	return snap, nil
}

// Cancel requests cancellation of tool id if it is currently scanning or running.
func (m *Manager) Cancel(id string) (ToolSnapshot, error) {
	m.mu.Lock()
	e, ok := m.tools[id]
	if !ok {
		m.mu.Unlock()
		return ToolSnapshot{}, fmt.Errorf("%w: %s", ErrUnknownTool, id)
	}
	if m.activeID != id || m.activeCancel == nil {
		snap := snapshotOf(e)
		m.mu.Unlock()
		return snap, ErrNotRunning
	}
	cancel := m.activeCancel
	snap := snapshotOf(e)
	m.mu.Unlock()
	cancel()
	return snap, nil
}

// AcquireExclusive claims the manager's exclusive active slot for an inline
// library mutation (such as per-record ALAC repair), returning ErrBusy if any
// upgrade scan, run, or other exclusive operation is already active. The
// returned context is cancelled if Close is called; callers must invoke the
// returned release function when finished.
func (m *Manager) AcquireExclusive(ctx context.Context, id string) (context.Context, func(), error) {
	if id == "" {
		id = "external"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, nil, context.Canceled
	}
	if m.activeID != "" {
		m.mu.Unlock()
		return nil, nil, ErrBusy
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.activeID = id
	m.activeCancel = cancel
	m.wg.Add(1)
	m.mu.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() {
			cancel()
			m.mu.Lock()
			if m.activeID == id {
				m.activeID = ""
				m.activeCancel = nil
			}
			m.mu.Unlock()
			m.wg.Done()
		})
	}
	return runCtx, release, nil
}

// Dismiss persists whether tool id's first-run upgrade guide has been dismissed.
func (m *Manager) Dismiss(ctx context.Context, id string, dismissed bool) (ToolSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := m.lockPersist(ctx); err != nil {
		return ToolSnapshot{}, err
	}

	m.mu.Lock()
	e, ok := m.tools[id]
	if !ok {
		m.mu.Unlock()
		m.unlockPersist()
		return ToolSnapshot{}, fmt.Errorf("%w: %s", ErrUnknownTool, id)
	}
	var dismissedAt *time.Time
	if dismissed {
		now := m.now()
		dismissedAt = &now
	}
	ps := persistedFromEntry(e)
	ps.Dismissed = dismissed
	if dismissedAt != nil {
		t := *dismissedAt
		ps.DismissedAt = &t
	} else {
		ps.DismissedAt = nil
	}
	m.mu.Unlock()

	if m.meta != nil {
		raw, err := json.Marshal(ps)
		if err != nil {
			m.mu.Lock()
			snap := snapshotOf(e)
			m.mu.Unlock()
			m.unlockPersist()
			return snap, err
		}
		if err := m.meta.SetConfigMeta(ctx, metaKey(id), string(raw)); err != nil {
			m.mu.Lock()
			snap := snapshotOf(e)
			m.mu.Unlock()
			m.unlockPersist()
			return snap, err
		}
	}

	m.mu.Lock()
	e.dismissed = dismissed
	e.dismissedAt = dismissedAt
	snap := snapshotOf(e)
	cb, tr := m.onChange, m.onTransition
	m.mu.Unlock()
	m.unlockPersist()

	if cb != nil {
		cb()
	}
	if tr != nil {
		tr()
	}
	return snap, nil
}

func (m *Manager) lockPersist(ctx context.Context) error {
	if m.persistSem == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case m.persistSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) unlockPersist() {
	if m.persistSem != nil {
		<-m.persistSem
	}
}

// Close cancels any in-flight scan or migration and waits for background
// goroutines to exit cleanly.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	cancel := m.activeCancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

func (m *Manager) saveState(id string, ps persistedToolState) {
	if m.meta == nil {
		return
	}
	raw, err := json.Marshal(ps)
	if err != nil {
		m.logger.Warn("marshal upgrade state", "tool", id, "error", err)
		return
	}
	if err := m.meta.SetConfigMeta(context.Background(), metaKey(id), string(raw)); err != nil {
		m.logger.Warn("persist upgrade state", "tool", id, "error", err)
	}
}

func metaKey(id string) string { return "upgrade.tool." + id }

func mergeOptions(base, override Options) Options {
	out := base
	if override.Scope != "" {
		out.Scope = override.EffectiveScope()
		// When the caller supplies an explicit scope (e.g. from API/UI), take
		// its Dir verbatim so switching back to blank downloads_dir clears any
		// previously persisted custom folder.
		out.Dir = strings.TrimSpace(override.Dir)
	} else if override.Dir != "" {
		out.Dir = strings.TrimSpace(override.Dir)
	}
	if override.PreserveModTime != nil {
		out.PreserveModTime = BoolPtr(*override.PreserveModTime)
	}
	if override.CompressionLevel != nil {
		out.CompressionLevel = IntPtr(min(8, max(0, *override.CompressionLevel)))
	}
	if override.CoverMode != "" {
		out.CoverMode = override.CoverMode
	}
	if out.Scope == "" {
		out.Scope = ScopeDB
	}
	if out.PreserveModTime == nil {
		out.PreserveModTime = BoolPtr(true)
	}
	return out
}

func persistedFromEntry(e *toolEntry) persistedToolState {
	ps := persistedToolState{
		ConfirmedPlan: e.confirmedPlan,
		Dismissed:     e.dismissed,
		Options:       e.options,
	}
	if e.dismissedAt != nil {
		t := *e.dismissedAt
		ps.DismissedAt = &t
	}
	if e.probe != nil {
		ps.Probe = cloneProbeSummary(e.probe)
		ps.Plan = e.probe.plan
		ps.FilesFingerprint = e.probeFilesFP
	}
	if e.lastRun != nil {
		r := *e.lastRun
		ps.LastRun = &r
	}
	return ps
}

func cloneProbeSummary(src *ProbeSummary) *ProbeSummary {
	if src == nil {
		return nil
	}
	cp := *src
	if src.CompletedAt != nil {
		t := *src.CompletedAt
		cp.CompletedAt = &t
	}
	if len(src.DamagedFiles) > 0 {
		cp.DamagedFiles = make([]ProbeDamagedFile, len(src.DamagedFiles))
		for i, df := range src.DamagedFiles {
			cp.DamagedFiles[i] = df
			if len(df.FrameIndices) > 0 {
				cp.DamagedFiles[i].FrameIndices = append([]int(nil), df.FrameIndices...)
			}
		}
	}
	if len(src.ExistingFLACFiles) > 0 {
		cp.ExistingFLACFiles = append([]string(nil), src.ExistingFLACFiles...)
	}
	if len(src.DBPathSyncFiles) > 0 {
		cp.DBPathSyncFiles = append([]string(nil), src.DBPathSyncFiles...)
	}
	return &cp
}

func snapshotOf(e *toolEntry) ToolSnapshot {
	return snapshotOfWithFP(e, "", false)
}

func snapshotOfWithFP(e *toolEntry, curFP string, hasFP bool) ToolSnapshot {
	snap := ToolSnapshot{
		SupportsTagPadding: e.tool.ID() == ToolIDFaststartM4A,
		ID:                 e.tool.ID(),
		MinVersion:         e.tool.MinVersion(),
		State:              e.state,
		Dismissed:          e.dismissed,
		Options:            e.options,
		LastError:          e.lastError,
	}
	if e.dismissedAt != nil {
		t := *e.dismissedAt
		snap.DismissedAt = &t
	}
	if e.probe != nil {
		stale := hasFP && e.state != StateScanning && e.state != StateRunning && e.probeFilesFP != curFP
		if !stale {
			snap.Probe = cloneProbeSummary(e.probe)
		}
	}
	if e.progress != nil {
		p := *e.progress
		snap.Progress = &p
	}
	if e.lastRun != nil {
		r := *e.lastRun
		snap.LastRun = &r
	}
	return snap
}
