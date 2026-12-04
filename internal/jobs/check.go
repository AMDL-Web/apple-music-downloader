package jobs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
)

// checkDirWorkers bounds parallel os.ReadDir calls during a disk check so
// network/HDD shares get concurrent I/O without exhausting file descriptors.
const checkDirWorkers = 24

// ErrCheckRunning refuses a disk check while another runs.
var ErrCheckRunning = errors.New("a disk check is running")

// ErrDownloadsDirUnavailable refuses a disk check when download.downloads_dir
// is missing or not a directory: an unmounted share would read as a library
// with every file gone.
var ErrDownloadsDirUnavailable = errors.New("download.downloads_dir is missing or not a directory")

// checkProgressEvery is how many stats a check makes between two progress
// updates of its in-memory state.
const checkProgressEvery = 200

// CheckRequest starts a disk check (design §3.9).
type CheckRequest struct {
	// Resource limits the check to one record; nil checks the library.
	Resource *domain.ResourceRef
	// Force marks what it found even when more than half the checked files
	// are missing.
	Force   bool
	Trigger domain.CheckTrigger
}

// checkState is the disk check in memory: the running or last check and a
// version that moves on every change, for the overview feed.
type checkState struct {
	mu      sync.Mutex
	current *domain.CheckRun
	version uint64
}

func (c *checkState) set(run domain.CheckRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current = &run
	c.version++
}

// CheckStatus returns the running or last disk check this process ran, with
// a version that changes whenever it does; false before the first check.
func (m *Manager) CheckStatus() (domain.CheckRun, uint64, bool) {
	m.check.mu.Lock()
	defer m.check.mu.Unlock()
	if m.check.current == nil {
		return domain.CheckRun{}, 0, false
	}
	return *m.check.current, m.check.version, true
}

// StartCheck starts a disk check in the background and returns its row. It
// stats the stored path of every done slot in scope and marks the missing
// ones missing; it never marks a found file, moves files or queues a
// download. More than half missing aborts without marking unless forced.
func (m *Manager) StartCheck(ctx context.Context, req CheckRequest) (domain.CheckRun, error) {
	dir := m.config().Download.DownloadsDir
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return domain.CheckRun{}, ErrDownloadsDirUnavailable
	}
	scope := "all"
	if req.Resource != nil {
		if _, err := m.recordStatus(ctx, req.Resource.Kind, req.Resource.ID); err != nil {
			return domain.CheckRun{}, err
		}
		scope = string(req.Resource.Kind) + ":" + req.Resource.ID
	}
	if req.Trigger == "" {
		req.Trigger = domain.CheckManual
	}
	m.check.mu.Lock()
	if m.check.current != nil && m.check.current.FinishedAt == nil {
		m.check.mu.Unlock()
		return domain.CheckRun{}, ErrCheckRunning
	}
	run, err := m.store.StartCheckRun(ctx, req.Trigger, scope, time.Now().UTC())
	if err != nil {
		m.check.mu.Unlock()
		return domain.CheckRun{}, err
	}
	m.check.current = &run
	m.check.version++
	m.check.mu.Unlock()
	go m.runCheck(run, req)
	return run, nil
}

func (m *Manager) runCheck(run domain.CheckRun, req CheckRequest) {
	ctx := context.Background()
	finish := func(aborted string) {
		now := time.Now().UTC()
		run.FinishedAt, run.AbortedReason = &now, aborted
		if err := m.store.FinishCheckRun(ctx, run.ID, run.Checked, run.Missing, aborted, now); err != nil {
			m.logger.Error("record the end of a disk check", "check_id", run.ID, "error", err)
		}
		m.check.set(run)
		m.logger.Info("disk check finished", "check_id", run.ID, "scope", run.Scope, "checked", run.Checked, "missing", run.Missing, "aborted", aborted)
	}
	var kind domain.ResourceKind
	var id string
	if req.Resource != nil {
		kind, id = req.Resource.Kind, req.Resource.ID
	}
	files, err := m.store.DoneFiles(ctx, kind, id)
	if err != nil {
		m.logger.Error("list files for a disk check", "check_id", run.ID, "error", err)
		finish(domain.CheckAbortedFailed)
		return
	}
	missing := m.scanMissingFiles(files, &run)
	if !req.Force && len(missing)*2 > len(files) {
		finish(domain.CheckAbortedTooManyMissing)
		return
	}
	now := time.Now().UTC()
	changed, err := m.store.MarkFilesMissing(ctx, missing, now)
	if err != nil {
		m.logger.Error("mark missing files", "check_id", run.ID, "count", len(missing), "error", err)
		finish(domain.CheckAbortedFailed)
		return
	}
	m.recordsChanged(ctx, changed)
	finish("")
}

// scanMissingFiles groups files by parent directory and scans directories in
// parallel using os.ReadDir, falling back to os.Stat for symlinks, unreadable
// directories, and non-matching entries (for case-insensitive filesystems).
func (m *Manager) scanMissingFiles(files []db.DoneFile, run *domain.CheckRun) []domain.FileKey {
	if len(files) == 0 {
		return nil
	}
	type dirGroup struct {
		dir   string
		files []db.DoneFile
	}
	byDir := make(map[string]int)
	groups := make([]dirGroup, 0)
	for _, f := range files {
		dir := filepath.Dir(f.Path)
		idx, ok := byDir[dir]
		if !ok {
			idx = len(groups)
			byDir[dir] = idx
			groups = append(groups, dirGroup{dir: dir})
		}
		groups[idx].files = append(groups[idx].files, f)
	}

	workers := min(checkDirWorkers, len(groups))
	jobsCh := make(chan dirGroup, len(groups))
	for _, g := range groups {
		jobsCh <- g
	}
	close(jobsCh)

	var (
		mu          sync.Mutex
		missing     []domain.FileKey
		checked     int
		lastPublish int
		wg          sync.WaitGroup
	)
	for range workers {
		wg.Go(func() {
			for g := range jobsCh {
				dirMissing := scanDirGroup(g.dir, g.files)
				mu.Lock()
				checked += len(g.files)
				if len(dirMissing) > 0 {
					missing = append(missing, dirMissing...)
				}
				run.Checked, run.Missing = checked, len(missing)
				if checked-lastPublish >= checkProgressEvery {
					lastPublish = checked
					snapshot := *run
					mu.Unlock()
					m.check.set(snapshot)
					continue
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	run.Checked, run.Missing = len(files), len(missing)
	return missing
}

func scanDirGroup(dir string, files []db.DoneFile) []domain.FileKey {
	entries, dirErr := os.ReadDir(dir)
	var missing []domain.FileKey
	if dirErr != nil {
		if errors.Is(dirErr, fs.ErrNotExist) {
			missing = make([]domain.FileKey, len(files))
			for i, f := range files {
				missing[i] = f.Key
			}
			return missing
		}
		for _, f := range files {
			if _, err := os.Stat(f.Path); errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, f.Key)
			}
		}
		return missing
	}
	present := make(map[string]fs.FileMode, len(entries))
	for _, entry := range entries {
		present[entry.Name()] = entry.Type()
	}
	for _, f := range files {
		if typ, ok := present[filepath.Base(f.Path)]; ok && typ&fs.ModeSymlink == 0 {
			continue
		}
		if _, err := os.Stat(f.Path); errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, f.Key)
		}
	}
	return missing
}
