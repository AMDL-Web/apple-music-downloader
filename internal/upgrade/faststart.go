package upgrade

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/media"
)

const (
	faststartProbeWorkers   = 24
	faststartMigrateWorkers = 2
)

// FileStore is the narrow subset of *db.Store used by FaststartTool.
type FileStore interface {
	DoneFiles(ctx context.Context, kind domain.ResourceKind, id string) ([]db.DoneFile, error)
	UpdateFileSize(ctx context.Context, key domain.FileKey, size int64, now time.Time) error
}

// FaststartTool scans and losslessly migrates tail-moov M4A files to AMDL's
// golden faststart layout (ftyp -> moov -> free(16 KiB) -> mdat).
type FaststartTool struct {
	Store        FileStore
	DownloadsDir func() string
	FreeSpaceFn  func(dir string) (uint64, error)
	Concurrency  int
}

func (t *FaststartTool) ID() string         { return ToolIDFaststartM4A }
func (t *FaststartTool) MinVersion() string { return "2.5.0" }
func (t *FaststartTool) DefaultOptions() Options {
	return Options{
		Scope:           ScopeDB,
		PreserveModTime: BoolPtr(true),
	}
}

type candidateFile struct {
	path       string
	keys       []domain.FileKey
	alacDamage *domain.ALACDamage
	sampleRate int
}

func (t *FaststartTool) collectCandidates(ctx context.Context, scope string) ([]candidateFile, error) {
	byPath := map[string]*candidateFile{}
	var order []string
	add := func(path string, key *domain.FileKey) {
		clean := filepath.Clean(path)
		if !strings.EqualFold(filepath.Ext(clean), ".m4a") {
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

// Probe performs a read-only header-only scan of all candidate .m4a files.
func (t *FaststartTool) Probe(ctx context.Context, opts Options, onProgress func(RunProgress)) (ProbeSummary, error) {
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

	workers := min(faststartProbeWorkers, len(candidates))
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
				res, perr := media.ProbeFaststart(cand.path)
				mu.Lock()
				processed++
				switch {
				case perr != nil && errors.Is(perr, os.ErrNotExist):
					summary.Missing++
				case perr != nil:
					summary.Unsupported++
				case res.Status == media.FaststartCompliant:
					summary.Compliant++
				case res.Status == media.FaststartNeedsMigration:
					summary.Actionable++
					summary.EstimatedBytes += res.FileSize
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

// Run probes candidates to discover actionable tail-moov files and losslessly
// rewrites them into golden faststart layout with bounded concurrency.
func (t *FaststartTool) Run(ctx context.Context, opts Options, onProgress func(RunProgress)) (RunSummary, error) {
	scope := opts.EffectiveScope()
	preserveMtime := opts.EffectivePreserveModTime()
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

	// Fast header-only pre-filter so progress totals reflect exact actionable work.
	if len(candidates) > 0 {
		workers := min(faststartProbeWorkers, len(candidates))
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
					res, perr := media.ProbeFaststart(cand.path)
					mu.Lock()
					if perr == nil && res.Status == media.FaststartNeedsMigration {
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
		conc = faststartMigrateWorkers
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

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range workCh {
				if ctx.Err() != nil || stopOnSpace.Load() {
					return
				}
				res, merr := media.MigrateFileToFaststart(ctx, item.cand.path, media.FaststartMigrateOptions{
					PreserveModTime: preserveMtime,
					FreeSpaceFn:     t.FreeSpaceFn,
				})
				if merr == nil && res.Migrated && t.Store != nil && len(item.cand.keys) > 0 {
					now := time.Now().UTC()
					for _, key := range item.cand.keys {
						_ = t.Store.UpdateFileSize(ctx, key, res.NewSize, now)
					}
				}
				mu.Lock()
				processed++
				switch {
				case merr != nil && errors.Is(merr, context.Canceled):
					// Cancelled mid-file; do not count as failed.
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
