package upgrade

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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
	UpdateFileSize(ctx context.Context, file db.DoneFile, size int64, now time.Time) error
}

// FaststartTool handles both tail-moov files and legacy head padding.
type FaststartTool struct {
	Store        FileStore
	DownloadsDir func() string
	FreeSpaceFn  func(dir string) (uint64, error)
	Concurrency  int
}

func (t *FaststartTool) ID() string         { return ToolIDFaststartM4A }
func (t *FaststartTool) MinVersion() string { return "2.5.0" }
func (t *FaststartTool) EffectiveDownloadsDir() string {
	if t == nil || t.DownloadsDir == nil {
		return ""
	}
	return t.DownloadsDir()
}
func (t *FaststartTool) DefaultOptions() Options {
	return Options{
		Scope:           ScopeDB,
		PreserveModTime: BoolPtr(true),
	}
}

type candidateFile struct {
	path       string
	files      []db.DoneFile
	alacDamage *domain.ALACDamage
	sampleRate int
}

func (t *FaststartTool) collectCandidates(ctx context.Context, scope string) ([]candidateFile, error) {
	byPath := map[string]*candidateFile{}
	var order []string
	add := func(path string, file *db.DoneFile) {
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
		if file != nil {
			entry.files = append(entry.files, *file)
		}
	}

	if t.Store != nil {
		doneFiles, err := t.Store.DoneFiles(ctx, "", "")
		if err != nil {
			return nil, err
		}
		for _, df := range doneFiles {
			add(df.Path, &df)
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

type faststartItem struct {
	cand        candidateFile
	size        int64
	paddingOnly bool
	migrated    bool
}

// Bind the confirmation to the actual pending paths, sizes and operation,
// without persisting a second copy of the user's library.
func pendingPlan(items []faststartItem) string {
	h := sha256.New()
	for _, item := range items {
		if !item.migrated {
			fmt.Fprintf(h, "%s\x00%d:%t\n", item.cand.path, item.size, item.paddingOnly)
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (t *FaststartTool) Probe(ctx context.Context, opts Options, onProgress func(RunProgress)) (ProbeSummary, error) {
	p, _, err := t.scan(ctx, opts, onProgress)
	return p, err
}

func (t *FaststartTool) scan(ctx context.Context, opts Options, onProgress func(RunProgress)) (ProbeSummary, []faststartItem, error) {
	scope := opts.EffectiveScope()
	candidates, err := t.collectCandidates(ctx, scope)
	if err != nil {
		return ProbeSummary{}, nil, err
	}
	summary := ProbeSummary{
		PaddingChecked: true,
		Scanned:        len(candidates),
		Scope:          scope,
	}
	var todo []faststartItem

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
					paddingOnly := res.Reason == "legacy_metadata_padding"
					todo = append(todo, faststartItem{cand: cand, size: res.FileSize, paddingOnly: paddingOnly})
					if paddingOnly {
						summary.MetadataPadding++
					}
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
		return ProbeSummary{}, nil, err
	}
	sort.Slice(todo, func(i, j int) bool { return todo[i].cand.path < todo[j].cand.path })
	summary.plan = pendingPlan(todo)
	return summary, todo, nil
}

// Run rechecks the plan before touching any file. The same scan also provides
// accurate remaining work after a cancellation or a disk-space failure.
func (t *FaststartTool) Run(ctx context.Context, opts Options, onProgress func(RunProgress)) (RunSummary, error) {
	preserveMtime := opts.EffectivePreserveModTime()
	probe, todo, err := t.scan(ctx, opts, nil)
	if err != nil {
		return RunSummary{Cancelled: errors.Is(err, context.Canceled)}, err
	}
	bytesTotal := probe.EstimatedBytes
	summary := RunSummary{Skipped: probe.Scanned - len(todo), remaining: &probe}
	if opts.confirmedPlan != "" && opts.confirmedPlan != probe.plan {
		return summary, errors.New("M4A files changed since the scan; review the updated count before retrying")
	}
	if len(todo) == 0 {
		return summary, nil
	}

	conc := t.Concurrency
	if conc <= 0 {
		conc = faststartMigrateWorkers
	}
	workers := min(conc, len(todo))
	workCh := make(chan *faststartItem, workers)

	started := time.Now()
	var (
		mu          sync.Mutex
		processed   int
		bytesDone   int64
		stopOnSpace atomic.Bool
		fatalErr    error
		seenRefs    = map[domain.ResourceRef]bool{}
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
				if merr == nil && res.Migrated && t.Store != nil && len(item.cand.files) > 0 {
					// The file was already atomically rewritten on disk; detach
					// cancellation so concurrent Cancel cannot leave DB file_size
					// and remaining-work counts out of sync with disk.
					dbCtx := context.WithoutCancel(ctx)
					now := time.Now().UTC()
					for _, file := range item.cand.files {
						if err := t.Store.UpdateFileSize(dbCtx, file, res.NewSize, now); err != nil {
							merr = err
							break
						}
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
					item.migrated = true
					summary.Migrated++
					summary.migratedSourceBytes += item.size
					probe.Actionable--
					probe.Compliant++
					probe.EstimatedBytes -= item.size
					if item.paddingOnly {
						probe.MetadataPadding--
					}
					for _, f := range item.cand.files {
						ref := domain.ResourceRef{Kind: f.Key.OwnerKind, ID: f.Key.OwnerID}
						if ref.Kind != "" && ref.ID != "" && !seenRefs[ref] {
							seenRefs[ref] = true
							summary.affectedRefs = append(summary.affectedRefs, ref)
						}
					}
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
	probe.plan = pendingPlan(todo)

	if fatalErr != nil {
		return summary, fatalErr
	}
	if ctx.Err() != nil {
		summary.Cancelled = true
		return summary, context.Canceled
	}
	return summary, nil
}
