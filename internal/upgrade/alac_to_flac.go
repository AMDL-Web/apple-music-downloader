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
	UpdateFileMigrated(ctx context.Context, key domain.FileKey, newPath, codec string, size int64, now time.Time) error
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
func (t *ALACToFLACTool) DefaultOptions() Options {
	return Options{
		Scope:            ScopeDB,
		PreserveModTime:  BoolPtr(true),
		CompressionLevel: IntPtr(5),
		CoverMode:        CoverModeOversized,
	}
}

func (t *ALACToFLACTool) collectCandidates(ctx context.Context, scope string) ([]candidateFile, error) {
	byPath := map[string]*candidateFile{}
	var order []string
	add := func(path string, key *domain.FileKey) {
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
		if key != nil {
			entry.keys = append(entry.keys, *key)
		}
	}

	if t.Store != nil {
		doneFiles, err := t.Store.DoneFiles(ctx, "", "")
		if err != nil {
			return nil, err
		}
		for _, df := range doneFiles {
			k := df.Key
			add(df.Path, &k)
		}
	}

	if scope == ScopeDir && t.DownloadsDir != nil {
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
					add(path, nil)
					return nil
				})
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
			}
		}
	}

	sort.Strings(order)
	out := make([]candidateFile, 0, len(order))
	for _, p := range order {
		out = append(out, *byPath[p])
	}
	return out, nil
}

// Probe performs a read-only header-only scan of all candidate audio files and
// reports how many ALAC .m4a tracks can be converted to FLAC (and how many
// carry embedded artwork exceeding FLAC's 16 MiB picture block limit).
func (t *ALACToFLACTool) Probe(ctx context.Context, opts Options, onProgress func(RunProgress)) (ProbeSummary, error) {
	scope := opts.EffectiveScope()
	candidates, err := t.collectCandidates(ctx, scope)
	if err != nil {
		return ProbeSummary{}, err
	}
	summary := ProbeSummary{
		Scanned: len(candidates),
		Scope:   scope,
	}
	if len(candidates) == 0 {
		return summary, nil
	}

	workers := min(alacToFLACProbeWorkers, len(candidates))
	jobsCh := make(chan candidateFile, workers*2)
	var (
		mu        sync.Mutex
		processed int
		lastEmit  time.Time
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
				mu.Lock()
				processed++
				switch {
				case perr != nil && errors.Is(perr, os.ErrNotExist):
					summary.Missing++
				case perr != nil:
					summary.Unsupported++
				case res.Status == media.ALACToFLACCompliant:
					summary.Compliant++
				case res.Status == media.ALACToFLACNeedsMigration:
					summary.Actionable++
					summary.EstimatedBytes += res.FileSize
					if res.OversizedCover {
						summary.OversizedCovers++
					}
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
		return ProbeSummary{}, err
	}
	return summary, nil
}

// Run probes candidates to discover actionable ALAC .m4a tracks and losslessly
// converts them into .flac with bounded concurrency, updating amdl.db entries
// atomically before removing each superseded .m4a file.
func (t *ALACToFLACTool) Run(ctx context.Context, opts Options, onProgress func(RunProgress)) (RunSummary, error) {
	scope := opts.EffectiveScope()
	preserveMtime := opts.EffectivePreserveModTime()
	level := opts.EffectiveCompressionLevel()
	coverMode := media.FLACCoverMode(opts.EffectiveCoverMode())

	candidates, err := t.collectCandidates(ctx, scope)
	if err != nil {
		return RunSummary{}, err
	}

	type workItem struct {
		cand candidateFile
		size int64
	}
	var (
		todo       []workItem
		skipped    int
		bytesTotal int64
	)

	if len(candidates) > 0 {
		workers := min(alacToFLACProbeWorkers, len(candidates))
		ch := make(chan candidateFile, workers*2)
		var mu sync.Mutex
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for cand := range ch {
					if ctx.Err() != nil {
						return
					}
					res, perr := media.ProbeALACToFLAC(cand.path)
					mu.Lock()
					if perr == nil && res.Status == media.ALACToFLACNeedsMigration {
						todo = append(todo, workItem{cand: cand, size: res.FileSize})
						bytesTotal += res.FileSize
					} else {
						skipped++
					}
					mu.Unlock()
				}
			}()
		}
	preLoop:
		for _, c := range candidates {
			select {
			case <-ctx.Done():
				break preLoop
			case ch <- c:
			}
		}
		close(ch)
		wg.Wait()
	}

	if ctx.Err() != nil {
		return RunSummary{Skipped: skipped, Cancelled: true}, context.Canceled
	}
	sort.Slice(todo, func(i, j int) bool { return todo[i].cand.path < todo[j].cand.path })

	summary := RunSummary{Skipped: skipped}
	if len(todo) == 0 {
		return summary, nil
	}

	conc := t.Concurrency
	if conc <= 0 {
		conc = defaultALACToFLACWorkers()
	}
	workers := min(conc, len(todo))
	workCh := make(chan workItem, workers)

	started := time.Now()
	var (
		mu          sync.Mutex
		processed   int
		bytesDone   int64
		stopOnSpace atomic.Bool
		fatalErr    error
	)

	emit := func(current string) {
		if onProgress == nil {
			return
		}
		elapsed := time.Since(started).Seconds()
		var rate int64
		if elapsed > 0.05 {
			rate = int64(float64(bytesDone) / elapsed)
		}
		onProgress(RunProgress{
			Phase:           "running",
			Processed:       processed,
			Total:           len(todo),
			Migrated:        summary.Migrated,
			Skipped:         summary.Skipped,
			Failed:          summary.Failed,
			BytesDone:       bytesDone,
			BytesTotal:      bytesTotal,
			CurrentItem:     current,
			RateBytesPerSec: rate,
		})
	}

	emit(filepath.Base(todo[0].cand.path))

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
				for _, k := range item.cand.keys {
					if k.SongID != "" {
						songID = k.SongID
						break
					}
				}
				var onCommitted func(newPath string, newSize int64) error
				if t.Store != nil && len(item.cand.keys) > 0 {
					keys := item.cand.keys
					onCommitted = func(newPath string, newSize int64) error {
						now := time.Now().UTC()
						for _, key := range keys {
							if err := t.Store.UpdateFileMigrated(ctx, key, newPath, "flac", newSize, now); err != nil {
								return err
							}
						}
						return nil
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
					summary.Migrated++
					summary.BytesWritten += res.NewSize
					bytesDone += item.size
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
	for _, item := range todo {
		if stopOnSpace.Load() {
			break
		}
		select {
		case <-ctx.Done():
			break runLoop
		case workCh <- item:
		}
	}
	close(workCh)
	wg.Wait()

	if fatalErr != nil {
		return summary, fatalErr
	}
	if ctx.Err() != nil {
		summary.Cancelled = true
		return summary, context.Canceled
	}
	return summary, nil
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
