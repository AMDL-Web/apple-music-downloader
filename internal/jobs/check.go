package jobs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/hooks"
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

// CheckRequest starts a disk check.
type CheckRequest struct {
	// Resource limits the check to one record; nil checks the library.
	Resource *domain.ResourceRef
	// Force marks what it found even when more than half the checked files
	// are missing.
	Force   bool
	Trigger domain.CheckTrigger
}

// defaultDirCacheSettleAge guards against same-second/coarse-mtime races: a
// directory modified within this window before scan start is not cached until
// it settles on a subsequent check.
const defaultDirCacheSettleAge = 2 * time.Second

type dirIdentity struct {
	dev     uint64
	ino     uint64
	mtimeNS int64
	ctimeNS int64
}

// checkedDirEntry records a clean local POSIX directory verified with zero
// missing files and zero symlinks so subsequent non-forced disk checks can
// skip os.ReadDir when the directory's (dev, ino, mtime_ns, ctime_ns) and
// expected file set are unchanged.
type checkedDirEntry struct {
	id        dirIdentity
	filesHash uint64
	fileCount int
}

// checkState is the disk check in memory: the running or last check, a version
// that moves on every change for the overview feed, and the in-memory local
// directory fingerprint cache (zero DB schema migration).
type checkState struct {
	mu           sync.Mutex
	current      *domain.CheckRun
	version      uint64
	dirCache     map[string]checkedDirEntry
	dirSettleAge time.Duration // 0 => defaultDirCacheSettleAge; <0 => disabled (tests)
}

func (c *checkState) settleAge() time.Duration {
	if c.dirSettleAge < 0 {
		return 0
	}
	if c.dirSettleAge == 0 {
		return defaultDirCacheSettleAge
	}
	return c.dirSettleAge
}

func (c *checkState) snapshotDirCache() map[string]checkedDirEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.dirCache) == 0 {
		return nil
	}
	cp := make(map[string]checkedDirEntry, len(c.dirCache))
	for k, v := range c.dirCache {
		cp[k] = v
	}
	return cp
}

func (c *checkState) updateDirCache(fullScope bool, scannedDirs []string, next map[string]checkedDirEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if fullScope {
		c.dirCache = next
		return
	}
	if c.dirCache == nil {
		if len(next) == 0 {
			return
		}
		c.dirCache = make(map[string]checkedDirEntry, len(next))
	}
	for _, dir := range scannedDirs {
		if entry, ok := next[dir]; ok {
			c.dirCache[dir] = entry
		} else {
			delete(c.dirCache, dir)
		}
	}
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
	scope := domain.NewCheckScope(req.Resource)
	if req.Trigger == "" {
		req.Trigger = domain.CheckManual
	}
	dir := m.config().Download.DownloadsDir
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		m.hooks.DispatchSystem(hooks.EventDiskCheckIssues, hooks.SystemPayload{
			DiskCheck: &hooks.DiskCheckAlertPayload{
				Trigger:       string(req.Trigger),
				Scope:         string(scope),
				AbortedReason: "downloads_dir_unavailable",
			},
		})
		return domain.CheckRun{}, ErrDownloadsDirUnavailable
	}
	if req.Resource != nil {
		if _, err := m.recordStatus(ctx, req.Resource.Kind, req.Resource.ID); err != nil {
			return domain.CheckRun{}, err
		}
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
	m.checkWG.Add(1)
	go func() {
		defer m.checkWG.Done()
		m.runCheck(run, req)
	}()
	return run, nil
}

func (m *Manager) runCheck(run domain.CheckRun, req CheckRequest) {
	ctx := context.Background()
	finish := func(aborted string) {
		now := time.Now().UTC()
		run.FinishedAt, run.AbortedReason = &now, aborted
		persisted := true
		if err := m.store.FinishCheckRun(ctx, run.ID, run.Checked, run.Missing, aborted, now); err != nil {
			persisted = false
			m.logger.Error("record the end of a disk check", "check_id", run.ID, "error", err)
		}
		m.check.set(run)
		m.logger.Info("disk check finished", "check_id", run.ID, "scope", run.Scope, "checked", run.Checked, "missing", run.Missing, "aborted", aborted)
		if persisted && (run.Missing > 0 || aborted != "") {
			m.hooks.DispatchSystem(hooks.EventDiskCheckIssues, hooks.SystemPayload{
				DiskCheck: &hooks.DiskCheckAlertPayload{
					CheckID:       strconv.FormatInt(run.ID, 10),
					Trigger:       string(run.Trigger),
					Scope:         string(run.Scope),
					Checked:       run.Checked,
					Missing:       run.Missing,
					AbortedReason: aborted,
				},
			})
		}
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
	missing, scannedDirs, nextCache, _ := m.scanMissingFiles(files, &run, req.Force)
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
	m.check.updateDirCache(req.Resource == nil, scannedDirs, nextCache)
	m.recordsChanged(ctx, changed)
	finish("")
}

type scanStats struct {
	readDirs    int
	skippedDirs int
}

// scanMissingFiles groups files by parent directory and scans directories in
// parallel. On confirmed local POSIX filesystems, non-forced checks skip
// os.ReadDir in O(1) via a single stat when a previously clean directory's
// (dev, ino, mtime_ns, ctime_ns) and expected file set are unchanged.
func (m *Manager) scanMissingFiles(files []db.DoneFile, run *domain.CheckRun, force bool) ([]db.DoneFile, []string, map[string]checkedDirEntry, scanStats) {
	if len(files) == 0 {
		return nil, nil, nil, scanStats{}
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

	scannedDirs := make([]string, len(groups))
	for i, g := range groups {
		scannedDirs[i] = g.dir
	}

	var prevCache map[string]checkedDirEntry
	if !force {
		prevCache = m.check.snapshotDirCache()
	}
	devCache := newLocalFSDevCache()
	scanStartNS := time.Now().UnixNano()
	settleNS := m.check.settleAge().Nanoseconds()

	workers := min(checkDirWorkers, len(groups))
	jobsCh := make(chan dirGroup, len(groups))
	for _, g := range groups {
		jobsCh <- g
	}
	close(jobsCh)

	var (
		mu          sync.Mutex
		missing     []db.DoneFile
		checked     int
		lastPublish int
		nextCache   = make(map[string]checkedDirEntry, len(groups))
		stats       scanStats
		wg          sync.WaitGroup
	)
	for range workers {
		wg.Go(func() {
			for g := range jobsCh {
				fHash := expectedFilesHash(g.files)
				var (
					dirMissing []db.DoneFile
					nextEntry  checkedDirEntry
					hasNext    bool
					skipped    bool
				)
				if prev, ok := prevCache[g.dir]; ok && prev.fileCount == len(g.files) && prev.filesHash == fHash {
					if id, local := statLocalDirIdentity(g.dir, devCache); local && id == prev.id {
						skipped = true
						nextEntry = prev
						hasNext = true
					}
				}
				if !skipped {
					var cacheable bool
					dirMissing, cacheable = scanDirGroup(g.dir, g.files)
					if cacheable {
						if id, local := statLocalDirIdentity(g.dir, devCache); local &&
							(settleNS <= 0 || (scanStartNS-id.mtimeNS >= settleNS && scanStartNS-id.ctimeNS >= settleNS)) {
							nextEntry = checkedDirEntry{
								id:        id,
								filesHash: fHash,
								fileCount: len(g.files),
							}
							hasNext = true
						}
					}
				}
				mu.Lock()
				if skipped {
					stats.skippedDirs++
				} else {
					stats.readDirs++
				}
				if hasNext {
					nextCache[g.dir] = nextEntry
				}
				checked += len(g.files)
				if len(dirMissing) > 0 {
					missing = append(missing, dirMissing...)
				}
				if run != nil {
					run.Checked, run.Missing = checked, len(missing)
					if checked-lastPublish >= checkProgressEvery {
						lastPublish = checked
						snapshot := *run
						mu.Unlock()
						m.check.set(snapshot)
						continue
					}
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if run != nil {
		run.Checked, run.Missing = len(files), len(missing)
	}
	return missing, scannedDirs, nextCache, stats
}

func expectedFilesHash(files []db.DoneFile) uint64 {
	var sum, xor uint64
	for _, f := range files {
		base := filepath.Base(f.Path)
		var h uint64 = 14695981039346656037
		for i := range len(base) {
			h ^= uint64(base[i])
			h *= 1099511628211
		}
		// SplitMix64 avalanche before order-independent combine so differing
		// sets or duplicate basenames cannot cancel out.
		h ^= h >> 30
		h *= 0xbf58476d1ce4e5b9
		h ^= h >> 27
		h *= 0x94d049bb133111eb
		h ^= h >> 31
		sum += h
		xor ^= h
	}
	return sum ^ (xor * 0x9e3779b97f4a7c15) ^ uint64(len(files))
}

func scanDirGroup(dir string, files []db.DoneFile) (missing []db.DoneFile, cacheable bool) {
	entries, dirErr := os.ReadDir(dir)
	if dirErr != nil {
		if errors.Is(dirErr, fs.ErrNotExist) {
			return files, false
		}
		for _, f := range files {
			if _, err := os.Stat(f.Path); errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, f)
			}
		}
		return missing, false
	}
	present := make(map[string]fs.FileMode, len(entries))
	for _, entry := range entries {
		present[entry.Name()] = entry.Type()
	}
	cacheable = true
	for _, f := range files {
		if typ, ok := present[filepath.Base(f.Path)]; ok && typ&fs.ModeSymlink == 0 {
			continue
		}
		// Any symlink or case-insensitive fallback disqualifies the directory
		// from fingerprint skipping: deleting a symlink's external target does
		// not change this directory's mtime/ctime.
		cacheable = false
		if _, err := os.Stat(f.Path); errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, f)
		}
	}
	return missing, cacheable && len(missing) == 0
}
