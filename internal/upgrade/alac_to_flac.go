package upgrade

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/media"
)

const (
	alacToFLACProbeWorkers      = 24
	alacToFLACMinMigrateWorkers = 2
	alacToFLACMaxMigrateWorkers = 8
)

// defaultALACToFLACWorkers scales migration concurrency to available CPU cores
// while leaving headroom for the UI and OS and capping I/O fan-out at 8.
func defaultALACToFLACWorkers() int {
	return alacToFLACWorkersForCPUs(runtime.GOMAXPROCS(0))
}

func alacToFLACWorkersForCPUs(cpus int) int {
	n := cpus - 2
	return min(alacToFLACMaxMigrateWorkers, max(alacToFLACMinMigrateWorkers, n))
}

// MigrationFileStore is the narrow subset of *db.Store used by ALACToFLACTool.
type MigrationFileStore interface {
	DoneFiles(ctx context.Context, kind domain.ResourceKind, id string) ([]db.DoneFile, error)
	UpdateFileMigrated(ctx context.Context, file db.DoneFile, newPath, codec string, size int64, now time.Time) (bool, error)
}

// ALACToFLACTool scans and losslessly converts existing ALAC .m4a tracks into
// tagged, MD5-verified .flac files while updating amdl.db paths and codecs.
type ALACToFLACTool struct {
	Store            MigrationFileStore
	DownloadsDir     func() string
	FreeSpaceFn      func(dir string) (uint64, error)
	RefetchCoverJPEG func(ctx context.Context, songID string) ([]byte, error)
	Logger           *slog.Logger
	Concurrency      int
}

func (t *ALACToFLACTool) ID() string         { return ToolIDALACToFLAC }
func (t *ALACToFLACTool) MinVersion() string { return "2.5.0" }
func (t *ALACToFLACTool) EffectiveDownloadsDir() string {
	if t == nil || t.DownloadsDir == nil {
		return ""
	}
	return t.DownloadsDir()
}
func (t *ALACToFLACTool) DefaultOptions() Options {
	return Options{
		Scope:            ScopeDB,
		PreserveModTime:  BoolPtr(true),
		CompressionLevel: IntPtr(5),
		CoverMode:        CoverModeAllJPEG,
	}
}

func (t *ALACToFLACTool) collectCandidates(ctx context.Context, scope string) ([]candidateFile, map[string]bool, error) {
	byPath := map[string]*candidateFile{}
	dbPaths := map[string]bool{}
	var order []string
	add := func(path string, file *db.DoneFile) {
		clean := filepath.Clean(path)
		ext := strings.ToLower(filepath.Ext(clean))
		if ext != ".m4a" && ext != ".flac" {
			return
		}
		entry, ok := byPath[clean]
		if !ok {
			entry = &candidateFile{path: clean}
			byPath[clean] = entry
			order = append(order, clean)
		}
		if file == nil {
			return
		}
		entry.files = append(entry.files, *file)
		dbPaths[clean] = true
		if file.ALACDamage.HasDamage() && !entry.alacDamage.HasDamage() {
			entry.alacDamage = file.ALACDamage.Clone()
		}
		if file.SampleRate > 0 && entry.sampleRate == 0 {
			entry.sampleRate = file.SampleRate
		}
	}

	if t.Store != nil {
		doneFiles, err := t.Store.DoneFiles(ctx, "", "")
		if err != nil {
			return nil, nil, err
		}
		for _, df := range doneFiles {
			add(df.Path, &df)
		}
	}

	if scope == ScopeDir && t.DownloadsDir != nil {
		// Skip disk-only sibling .flac files that correspond to a missing DB .m4a
		// row so ScopeDir does not double-count hook-converted tracks.
		missingSiblingFLAC := map[string]bool{}
		for p, entry := range byPath {
			if len(entry.files) == 0 || !strings.EqualFold(filepath.Ext(p), ".m4a") {
				continue
			}
			if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
				dst := filepath.Clean(media.FLACDestinationPath(p))
				if !dbPaths[dst] {
					missingSiblingFLAC[dst] = true
				}
			}
		}
		root := strings.TrimSpace(t.DownloadsDir())
		if root != "" {
			if info, err := os.Stat(root); err == nil && info.IsDir() {
				_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if err != nil || d.IsDir() {
						return nil
					}
					clean := filepath.Clean(path)
					if missingSiblingFLAC[clean] {
						return nil
					}
					add(clean, nil)
					return nil
				})
				if ctx.Err() != nil {
					return nil, nil, ctx.Err()
				}
			}
		}
	}

	sort.Strings(order)
	out := make([]candidateFile, 0, len(order))
	for _, p := range order {
		out = append(out, *byPath[p])
	}
	return out, dbPaths, nil
}

func (t *ALACToFLACTool) downloadsRoot() string {
	if t.DownloadsDir == nil {
		return ""
	}
	return strings.TrimSpace(t.DownloadsDir())
}

func displayRelPath(path, root string) string {
	if root != "" {
		if rel, err := filepath.Rel(root, path); err == nil && rel != "" && rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.Base(path)
}

func probeDamagedFileFrom(relPath string, dmg *domain.ALACDamage, sampleRate int) ProbeDamagedFile {
	var indices []int
	if len(dmg.FrameIndices) > 0 {
		limit := min(len(dmg.FrameIndices), 5)
		indices = append([]int(nil), dmg.FrameIndices[:limit]...)
	}
	return ProbeDamagedFile{
		Path:                relPath,
		DamagedEscapeFrames: dmg.DamagedEscapeFrames,
		PatchedPackets:      dmg.PatchedPackets,
		Concealed:           dmg.Concealed,
		Untouched:           dmg.Untouched(),
		SampleRate:          sampleRate,
		FrameIndices:        indices,
		SamplesPerFrame:     dmg.SamplesPerFrame,
	}
}

type alacWorkItem struct {
	cand           candidateFile
	size           int64
	oversizedCover bool
	damaged        *ProbeDamagedFile
	sharedSlots    bool
	migrated       bool
}

type alacSyncWorkItem struct {
	cand    candidateFile
	dstPath string
	relPath string
	size    int64
	synced  bool
}

// Probe performs a read-only scan of all candidate audio files and reports how
// many ALAC .m4a tracks can be converted to FLAC, which ones carry upstream
// ALAC source damage (not strictly bit-perfect lossless), which ones already
// have a sibling .flac on disk (skipped without overwriting), and which DB
// entries point to a missing .m4a whose valid sibling .flac can be synced.
func (t *ALACToFLACTool) Probe(ctx context.Context, opts Options, onProgress func(RunProgress)) (ProbeSummary, error) {
	summary, _, _, err := t.scan(ctx, opts, onProgress)
	return summary, err
}

func (t *ALACToFLACTool) scan(ctx context.Context, opts Options, onProgress func(RunProgress)) (ProbeSummary, []alacWorkItem, []alacSyncWorkItem, error) {
	scope := opts.EffectiveScope()
	candidates, dbPaths, err := t.collectCandidates(ctx, scope)
	if err != nil {
		return ProbeSummary{}, nil, nil, err
	}
	summary := ProbeSummary{
		Scanned: len(candidates),
		Scope:   scope,
	}
	if len(candidates) == 0 {
		return summary, nil, nil, nil
	}
	root := t.downloadsRoot()

	workers := min(alacToFLACProbeWorkers, len(candidates))
	jobsCh := make(chan candidateFile, workers*2)
	var (
		mu                sync.Mutex
		processed         int
		lastEmit          time.Time
		todo              []alacWorkItem
		syncTodo          []alacSyncWorkItem
		damagedFiles      []ProbeDamagedFile
		existingFLACFiles []string
		dbPathSyncFiles   []string
	)

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for cand := range jobsCh {
				if ctx.Err() != nil {
					return
				}
				res, perr := media.ProbeALACToFLAC(cand.path)
				var (
					siblingExists  bool
					syncEligible   bool
					syncTargetPath string
					syncSize       int64
				)
				switch {
				case perr != nil && errors.Is(perr, os.ErrNotExist):
					if len(cand.files) > 0 && strings.EqualFold(filepath.Ext(cand.path), ".m4a") {
						dst := filepath.Clean(media.FLACDestinationPath(cand.path))
						if !dbPaths[dst] {
							if sib, serr := media.ProbeALACToFLAC(dst); serr == nil && sib.Status == media.ALACToFLACCompliant {
								syncEligible = true
								syncTargetPath = dst
								syncSize = sib.FileSize
							}
						}
					}
				case perr == nil && res.Status == media.ALACToFLACNeedsMigration:
					dst := filepath.Clean(media.FLACDestinationPath(cand.path))
					if dst != cand.path {
						if _, statErr := os.Lstat(dst); statErr == nil {
							siblingExists = true
						}
					}
				}

				mu.Lock()
				processed++
				switch {
				case syncEligible:
					rel := displayRelPath(syncTargetPath, root)
					summary.DBPathSync++
					dbPathSyncFiles = append(dbPathSyncFiles, rel)
					syncTodo = append(syncTodo, alacSyncWorkItem{
						cand:    cand,
						dstPath: syncTargetPath,
						relPath: rel,
						size:    syncSize,
					})
				case perr != nil && errors.Is(perr, os.ErrNotExist):
					summary.Missing++
				case perr != nil:
					summary.Unsupported++
				case res.Status == media.ALACToFLACCompliant:
					summary.Compliant++
				case res.Status == media.ALACToFLACNeedsMigration && siblingExists:
					summary.ExistingFLAC++
					existingFLACFiles = append(existingFLACFiles, displayRelPath(cand.path, root))
				case res.Status == media.ALACToFLACNeedsMigration:
					summary.Actionable++
					summary.EstimatedBytes += res.FileSize
					if res.OversizedCover {
						summary.OversizedCovers++
					}
					var dmgInfo *ProbeDamagedFile
					dmg := cand.alacDamage
					if !dmg.HasDamage() {
						dmg = res.ALACDamage
					}
					if dmg.HasDamage() {
						sr := res.SampleRate
						if sr <= 0 {
							sr = cand.sampleRate
						}
						summary.DamagedSources++
						df := probeDamagedFileFrom(displayRelPath(cand.path, root), dmg, sr)
						damagedFiles = append(damagedFiles, df)
						dmgInfo = &df
					}
					todo = append(todo, alacWorkItem{
						cand:           cand,
						size:           res.FileSize,
						oversizedCover: res.OversizedCover,
						damaged:        dmgInfo,
						sharedSlots:    len(cand.files) > 1,
					})
				default:
					summary.Unsupported++
				}
				shouldEmit := onProgress != nil && (processed == len(candidates) || processed%64 == 0 || time.Since(lastEmit) >= 120*time.Millisecond)
				if shouldEmit {
					lastEmit = time.Now()
					prog := RunProgress{
						Phase:       "scanning",
						Processed:   processed,
						Total:       len(candidates),
						BytesTotal:  summary.EstimatedBytes,
						CurrentItem: filepath.Base(cand.path),
					}
					mu.Unlock()
					onProgress(prog)
				} else {
					mu.Unlock()
				}
			}
		}()
	}

feedLoop:
	for _, c := range candidates {
		select {
		case <-ctx.Done():
			break feedLoop
		case jobsCh <- c:
		}
	}
	close(jobsCh)
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return ProbeSummary{}, nil, nil, err
	}
	sort.Slice(todo, func(i, j int) bool { return todo[i].cand.path < todo[j].cand.path })
	sort.Slice(syncTodo, func(i, j int) bool { return syncTodo[i].dstPath < syncTodo[j].dstPath })
	if len(damagedFiles) > 0 {
		sort.Slice(damagedFiles, func(i, j int) bool { return damagedFiles[i].Path < damagedFiles[j].Path })
		if len(damagedFiles) > MaxProbePreviewFiles {
			damagedFiles = damagedFiles[:MaxProbePreviewFiles]
		}
		summary.DamagedFiles = damagedFiles
	}
	if len(existingFLACFiles) > 0 {
		sort.Strings(existingFLACFiles)
		if len(existingFLACFiles) > MaxProbePreviewFiles {
			existingFLACFiles = existingFLACFiles[:MaxProbePreviewFiles]
		}
		summary.ExistingFLACFiles = existingFLACFiles
	}
	if len(dbPathSyncFiles) > 0 {
		sort.Strings(dbPathSyncFiles)
		if len(dbPathSyncFiles) > MaxProbePreviewFiles {
			dbPathSyncFiles = dbPathSyncFiles[:MaxProbePreviewFiles]
		}
		summary.DBPathSyncFiles = dbPathSyncFiles
	}
	return summary, todo, syncTodo, nil
}

func buildRemainingALACProbe(base ProbeSummary, todo []alacWorkItem, syncTodo []alacSyncWorkItem, migrated, synced int) *ProbeSummary {
	rem := base
	rem.Actionable = 0
	rem.EstimatedBytes = 0
	rem.OversizedCovers = 0
	rem.DamagedSources = 0
	rem.DamagedFiles = nil
	rem.DBPathSync = 0
	rem.DBPathSyncFiles = nil
	rem.Compliant = base.Compliant + migrated + synced
	for _, item := range todo {
		if item.migrated {
			continue
		}
		rem.Actionable++
		rem.EstimatedBytes += item.size
		if item.oversizedCover {
			rem.OversizedCovers++
		}
		if item.damaged != nil {
			rem.DamagedSources++
			if len(rem.DamagedFiles) < MaxProbePreviewFiles {
				cp := *item.damaged
				if len(item.damaged.FrameIndices) > 0 {
					cp.FrameIndices = append([]int(nil), item.damaged.FrameIndices...)
				}
				rem.DamagedFiles = append(rem.DamagedFiles, cp)
			}
		}
	}
	for _, item := range syncTodo {
		if item.synced {
			continue
		}
		rem.DBPathSync++
		if len(rem.DBPathSyncFiles) < MaxProbePreviewFiles {
			rem.DBPathSyncFiles = append(rem.DBPathSyncFiles, item.relPath)
		}
	}
	return &rem
}

// Run probes candidates to discover actionable ALAC .m4a tracks and hook-converted
// DB path sync candidates, syncs stale DB paths to existing valid .flac files, and
// losslessly converts remaining ALAC tracks into .flac with bounded concurrency.
func (t *ALACToFLACTool) Run(ctx context.Context, opts Options, onProgress func(RunProgress)) (RunSummary, error) {
	preserveMtime := opts.EffectivePreserveModTime()
	level := opts.EffectiveCompressionLevel()
	coverMode := media.FLACCoverMode(opts.EffectiveCoverMode())

	probe, scannedTodo, syncTodo, err := t.scan(ctx, opts, nil)
	if err != nil {
		return RunSummary{Cancelled: errors.Is(err, context.Canceled)}, err
	}

	skipped := probe.Scanned - len(scannedTodo) - len(syncTodo)
	todo := make([]alacWorkItem, 0, len(scannedTodo))
	var bytesTotal int64
	for _, item := range scannedTodo {
		if item.sharedSlots {
			if t.Logger != nil {
				t.Logger.Warn("skipping ALAC-to-FLAC candidate shared by multiple DB slots",
					"path", item.cand.path, "slots", len(item.cand.files))
			}
			skipped++
			continue
		}
		todo = append(todo, item)
		bytesTotal += item.size
	}

	summary := RunSummary{Skipped: skipped}
	totalWork := len(syncTodo) + len(todo)
	if totalWork == 0 {
		summary.remaining = buildRemainingALACProbe(probe, todo, syncTodo, 0, 0)
		return summary, nil
	}

	started := time.Now()
	var (
		mu          sync.Mutex
		processed   int
		bytesDone   int64
		stopOnSpace atomic.Bool
		fatalErr    error
		seenRefs    = map[domain.ResourceRef]bool{}
	)
	recordAffected := func(cand candidateFile) {
		for _, f := range cand.files {
			ref := domain.ResourceRef{Kind: f.Key.OwnerKind, ID: f.Key.OwnerID}
			if ref.Kind == "" || ref.ID == "" || seenRefs[ref] {
				continue
			}
			seenRefs[ref] = true
			summary.affectedRefs = append(summary.affectedRefs, ref)
		}
	}

	emit := func(current string) {
		if onProgress == nil {
			return
		}
		elapsed := time.Since(started).Seconds()
		var rate int64
		if elapsed > 0.05 && bytesDone > 0 {
			rate = int64(float64(bytesDone) / elapsed)
		}
		onProgress(RunProgress{
			Phase:           "running",
			Processed:       processed,
			Total:           totalWork,
			Migrated:        summary.Migrated + summary.Synced,
			Skipped:         summary.Skipped,
			Failed:          summary.Failed,
			BytesDone:       bytesDone,
			BytesTotal:      bytesTotal,
			CurrentItem:     current,
			RateBytesPerSec: rate,
		})
	}

	if len(syncTodo) > 0 {
		emit(filepath.Base(syncTodo[0].dstPath))
		now := time.Now().UTC()
		for i := range syncTodo {
			item := &syncTodo[i]
			if ctx.Err() != nil {
				summary.Cancelled = true
				summary.remaining = buildRemainingALACProbe(probe, todo, syncTodo, summary.Migrated, summary.Synced)
				return summary, context.Canceled
			}
			ok, syncErr := t.commitFLAC(ctx, item.cand, item.dstPath, item.size, now)
			processed++
			if syncErr != nil {
				summary.Failed++
				summary.LastError = syncErr.Error()
				if t.Logger != nil {
					t.Logger.Warn("alac-to-flac db path sync failed", "path", item.dstPath, "error", syncErr)
				}
			} else if ok {
				item.synced = true
				summary.Synced++
				recordAffected(item.cand)
			} else {
				summary.Skipped++
			}
			emit(filepath.Base(item.dstPath))
		}
	}

	if len(todo) == 0 {
		summary.remaining = buildRemainingALACProbe(probe, todo, syncTodo, summary.Migrated, summary.Synced)
		return summary, nil
	}

	conc := t.Concurrency
	if conc <= 0 {
		conc = defaultALACToFLACWorkers()
	}
	workers := min(conc, len(todo))
	workCh := make(chan *alacWorkItem, workers)

	if len(syncTodo) == 0 {
		emit(filepath.Base(todo[0].cand.path))
	}

	var refetchFn func(ctx context.Context, songID string) ([]byte, error)
	if coverMode != media.FLACCoverModeNone && t.RefetchCoverJPEG != nil {
		refetchFn = t.RefetchCoverJPEG
	}

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range workCh {
				if ctx.Err() != nil || stopOnSpace.Load() {
					return
				}
				songID := ""
				var onCommitted func(newPath string, newSize int64) error
				if len(item.cand.files) > 0 {
					songID = item.cand.files[0].Key.SongID
					onCommitted = func(newPath string, newSize int64) error {
						ok, err := t.commitFLAC(ctx, item.cand, newPath, newSize, time.Now().UTC())
						if err == nil && !ok {
							// The media layer must roll back this conversion
							// instead of deleting a newly downloaded source.
							return errStaleConversion
						}
						return err
					}
				}
				res, merr := media.MigrateALACToFLAC(ctx, item.cand.path, media.ALACToFLACMigrateOptions{
					CompressionLevel: level,
					PreserveModTime:  preserveMtime,
					FreeSpaceFn:      t.FreeSpaceFn,
					CoverMode:        coverMode,
					RefetchCoverJPEG: refetchFn,
					SongID:           songID,
					OnCommitted:      onCommitted,
				})
				mu.Lock()
				processed++
				switch {
				case errors.Is(merr, errStaleConversion):
					summary.Skipped++
					bytesDone += item.size
				case merr != nil && errors.Is(merr, context.Canceled):
					processed--
				case merr != nil && isDiskFullError(merr):
					summary.Failed++
					summary.LastError = merr.Error()
					if fatalErr == nil {
						fatalErr = merr
					}
					stopOnSpace.Store(true)
				case merr != nil:
					summary.Failed++
					summary.LastError = merr.Error()
					if t.Logger != nil {
						t.Logger.Warn("alac-to-flac track failed and skipped", "path", item.cand.path, "error", merr)
					}
				case res.Migrated:
					item.migrated = true
					summary.Migrated++
					summary.migratedSourceBytes += item.size
					summary.BytesWritten += res.NewSize
					bytesDone += item.size
					recordAffected(item.cand)
				default:
					summary.Skipped++
					bytesDone += item.size
				}
				emit(filepath.Base(item.cand.path))
				mu.Unlock()
			}
		}()
	}

runLoop:
	for i := range todo {
		if stopOnSpace.Load() {
			break
		}
		select {
		case <-ctx.Done():
			break runLoop
		case workCh <- &todo[i]:
		}
	}
	close(workCh)
	wg.Wait()

	summary.remaining = buildRemainingALACProbe(probe, todo, syncTodo, summary.Migrated, summary.Synced)
	if fatalErr != nil {
		return summary, fatalErr
	}
	if ctx.Err() != nil {
		summary.Cancelled = true
		return summary, context.Canceled
	}
	return summary, nil
}

var errStaleConversion = errors.New("source slot changed during FLAC conversion")

func (t *ALACToFLACTool) commitFLAC(ctx context.Context, cand candidateFile, path string, size int64, now time.Time) (bool, error) {
	// SQLite enforces a unique destination. If two stored paths resolve
	// to this same source, never commit one and then roll its file back
	// because the second slot could not claim it.
	if len(cand.files) != 1 {
		return false, nil
	}
	return t.Store.UpdateFileMigrated(ctx, cand.files[0], path, "flac", size, now)
}

// isDiskFullError reports whether err indicates an exhausted target volume
// (pre-flight guard or OS ENOSPC / Windows ERROR_DISK_FULL).
func isDiskFullError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, media.ErrInsufficientDiskSpace) ||
		errors.Is(err, syscall.ENOSPC) ||
		errors.Is(err, syscall.Errno(112))
}
