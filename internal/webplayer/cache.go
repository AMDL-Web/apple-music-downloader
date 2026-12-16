package webplayer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// streamCache manages single-flight progressive audio files on disk (both
// online decrypted streams and locally transcoded ALAC->FLAC copies).
//
// Each entry writes into a .part file while streaming readers follow the
// sequential high-water mark in real time. Once finalized, the entry is
// atomically renamed into the cache directory and serves standard HTTP 206
// Range requests via http.ServeContent.
//
// When limitBytes == 0, caching is disabled: entries still buffer into a
// private temporary file for the lifetime of the active token and are unlinked
// as soon as no active handles remain.
type streamCache struct {
	dir        string
	limitBytes atomic.Int64

	mu       sync.Mutex
	inflight map[string]*progressiveEntry
	closed   bool
}

func newStreamCache(dir string, limitBytes int64) *streamCache {
	c := &streamCache{
		dir:      dir,
		inflight: map[string]*progressiveEntry{},
	}
	if limitBytes < 0 {
		limitBytes = 0
	}
	c.limitBytes.Store(limitBytes)
	if dir != "" {
		_ = os.MkdirAll(dir, 0o700)
		cleanupStaleParts(dir)
	}
	return c
}

func cleanupStaleParts(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".part") {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func (c *streamCache) Close() {
	c.mu.Lock()
	c.closed = true
	active := make([]*progressiveEntry, 0, len(c.inflight))
	for _, e := range c.inflight {
		active = append(active, e)
	}
	c.mu.Unlock()
	for _, e := range active {
		e.cancel()
	}
}

func (c *streamCache) cacheKey(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func (c *streamCache) filePath(key, ext string) string {
	return filepath.Join(c.dir, key+ext)
}

// lookupComplete returns an existing complete cached file path and touches its
// mtime for LRU ordering.
func (c *streamCache) lookupComplete(key, ext string) (string, bool) {
	if c.dir == "" || c.limitBytes.Load() <= 0 {
		return "", false
	}
	p := c.filePath(key, ext)
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return "", false
	}
	now := time.Now()
	_ = os.Chtimes(p, now, now)
	return p, true
}

// getOrStart returns an in-flight or newly started progressive entry. When a
// complete cached file already exists, it returns a finished entry immediately.
func (c *streamCache) getOrStart(key, ext, contentType string, produce func(ctx context.Context, w *progressiveWriter) error) (*progressiveEntry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, context.Canceled
	}
	if e := c.inflight[key]; e != nil {
		return e, nil
	}
	if c.dir != "" && c.limitBytes.Load() > 0 {
		finalPath := c.filePath(key, ext)
		if fi, err := os.Stat(finalPath); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			now := time.Now()
			_ = os.Chtimes(finalPath, now, now)
			e := &progressiveEntry{
				cache:       c,
				key:         key,
				contentType: contentType,
				finalPath:   finalPath,
				done:        true,
				persisted:   true,
				cancel:      func() {},
			}
			e.cond = sync.NewCond(&e.mu)
			return e, nil
		}
	}

	dir := c.dir
	if dir == "" {
		dir = os.TempDir()
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, key+".*.part")
	if err != nil {
		return nil, err
	}
	partPath := tmp.Name()
	ctx, cancel := context.WithCancel(context.Background())
	e := &progressiveEntry{
		cache:       c,
		key:         key,
		ext:         ext,
		contentType: contentType,
		partPath:    partPath,
		cancel:      cancel,
	}
	e.cond = sync.NewCond(&e.mu)
	c.inflight[key] = e

	go func() {
		pw := &progressiveWriter{entry: e, file: tmp}
		err := produce(ctx, pw)
		closeErr := tmp.Close()
		if err == nil {
			err = closeErr
		}
		e.finish(err)
	}()
	return e, nil
}

func (c *streamCache) stats() (CacheStatus, error) {
	st := CacheStatus{LimitBytes: c.limitBytes.Load()}
	if c.dir == "" {
		return st, nil
	}
	entries, err := os.ReadDir(c.dir)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".part") {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
			st.Bytes += fi.Size()
		}
	}
	return st, nil
}

func (c *streamCache) setLimit(limitBytes int64) (CacheStatus, error) {
	if limitBytes < 0 {
		limitBytes = 0
	}
	c.limitBytes.Store(limitBytes)
	if err := c.enforceLimit(); err != nil {
		st, _ := c.stats()
		return st, err
	}
	return c.stats()
}

func (c *streamCache) clear() (CacheStatus, error) {
	if c.dir == "" {
		return c.stats()
	}
	entries, err := os.ReadDir(c.dir)
	if errors.Is(err, os.ErrNotExist) {
		return c.stats()
	}
	if err != nil {
		return CacheStatus{LimitBytes: c.limitBytes.Load()}, err
	}
	var firstErr error
	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".part") {
			continue
		}
		if err := os.Remove(filepath.Join(c.dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	st, serr := c.stats()
	if firstErr != nil {
		return st, firstErr
	}
	return st, serr
}

func (c *streamCache) enforceLimit() error {
	if c.dir == "" {
		return nil
	}
	limit := c.limitBytes.Load()
	entries, err := os.ReadDir(c.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	type item struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []item
	var total int64
	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".part") {
			continue
		}
		fi, err := e.Info()
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		total += fi.Size()
		files = append(files, item{
			path:    filepath.Join(c.dir, e.Name()),
			size:    fi.Size(),
			modTime: fi.ModTime(),
		})
	}
	if total <= limit {
		return nil
	}
	sort.Slice(files, func(i, j int) bool { return files[i].modTime.Before(files[j].modTime) })
	var firstErr error
	for _, f := range files {
		if total <= limit {
			break
		}
		if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		} else {
			total -= f.size
		}
	}
	return firstErr
}

// progressiveEntry coordinates one producer writing to a .part file with any
// number of concurrent HTTP readers.
type progressiveEntry struct {
	cache       *streamCache
	key         string
	ext         string
	contentType string
	partPath    string
	finalPath   string
	cancel      context.CancelFunc

	mu         sync.Mutex
	cond       *sync.Cond
	written    int64 // highest sequential byte offset safe for streaming readers
	rewriting  bool  // true once encoder seeks back to patch headers during Close
	done       bool
	persisted  bool
	err        error
	transient  bool // true when cache is disabled and file should be unlinked on release
}

func (e *progressiveEntry) isComplete() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.done && e.err == nil
}

func (e *progressiveEntry) finish(err error) {
	persist := err == nil && e.cache.dir != "" && e.cache.limitBytes.Load() > 0
	var finalPath string
	if persist {
		finalPath = e.cache.filePath(e.key, e.ext)
		if rerr := os.Rename(e.partPath, finalPath); rerr != nil {
			// On Windows a concurrent streaming reader holding the .part file
			// can block Rename; keep serving from the temp file cleanly.
			persist = false
		}
	}

	e.mu.Lock()
	e.err = err
	e.done = true
	if err == nil {
		if persist {
			e.finalPath = finalPath
			e.persisted = true
		} else {
			e.finalPath = e.partPath
			e.transient = true
		}
	}
	e.cond.Broadcast()
	e.mu.Unlock()

	e.cache.mu.Lock()
	if e.cache.inflight[e.key] == e {
		delete(e.cache.inflight, e.key)
	}
	e.cache.mu.Unlock()

	if err != nil {
		_ = os.Remove(e.partPath)
	} else if persist {
		_ = e.cache.enforceLimit()
	}
}

func (e *progressiveEntry) cleanupTransient() {
	e.mu.Lock()
	transient := e.transient
	path := e.finalPath
	e.mu.Unlock()
	if transient && path != "" {
		_ = os.Remove(path)
	}
}

// progressiveWriter implements io.WriteSeeker for encoders such as go-flac and
// raw stream copies, publishing the monotonic sequential write frontier to
// streaming HTTP readers while protecting them from final header back-patching.
type progressiveWriter struct {
	entry *progressiveEntry
	file  *os.File
	pos   int64
}

func (w *progressiveWriter) Write(p []byte) (int, error) {
	n, err := w.file.Write(p)
	if n > 0 {
		w.pos += int64(n)
		e := w.entry
		e.mu.Lock()
		if !e.rewriting && w.pos > e.written {
			e.written = w.pos
			e.cond.Broadcast()
		}
		e.mu.Unlock()
	}
	return n, err
}

func (w *progressiveWriter) Seek(offset int64, whence int) (int64, error) {
	pos, err := w.file.Seek(offset, whence)
	if err == nil {
		w.pos = pos
		e := w.entry
		e.mu.Lock()
		if pos < e.written {
			e.rewriting = true
		}
		e.mu.Unlock()
	}
	return pos, err
}

func (w *progressiveWriter) Notify() {
	e := w.entry
	e.mu.Lock()
	e.cond.Broadcast()
	e.mu.Unlock()
}

// serveHTTP serves the progressive entry. Once complete (or when the caller
// requests ?complete=1 or a non-zero Range), it serves via http.ServeContent
// with exact Content-Length and HTTP 206 byte ranges. Otherwise it streams
// bytes incrementally as they arrive so browser playback starts immediately.
func (e *progressiveEntry) serveHTTP(w http.ResponseWriter, r *http.Request) {
	wantComplete := r.URL.Query().Has("complete") || r.Method == http.MethodHead || wantsNonZeroRange(r.Header.Get("Range"))

	e.mu.Lock()
	if wantComplete {
		doneCh := make(chan struct{})
		go func() {
			select {
			case <-r.Context().Done():
				e.mu.Lock()
				e.cond.Broadcast()
				e.mu.Unlock()
			case <-doneCh:
			}
		}()
		for !e.done && r.Context().Err() == nil {
			e.cond.Wait()
		}
		close(doneCh)
	}
	done, err, finalPath := e.done, e.err, e.finalPath
	e.mu.Unlock()

	if r.Context().Err() != nil {
		return
	}
	if done {
		if err != nil {
			http.Error(w, "audio stream unavailable", http.StatusBadGateway)
			return
		}
		serveFile(w, r, finalPath, e.contentType)
		return
	}

	// Stream progressively from the .part file.
	f, openErr := os.Open(e.partPath)
	if openErr != nil {
		// Producer may have renamed .part -> finalPath right between our lock and Open.
		e.mu.Lock()
		done, err, finalPath = e.done, e.err, e.finalPath
		e.mu.Unlock()
		if done && err == nil && finalPath != "" {
			serveFile(w, r, finalPath, e.contentType)
			return
		}
		http.Error(w, "audio stream unavailable", http.StatusBadGateway)
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", e.contentType)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-AMDL-Complete", "0")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	// Wake cond.Wait if client disconnects.
	stopWait := make(chan struct{})
	defer close(stopWait)
	go func() {
		select {
		case <-r.Context().Done():
			e.mu.Lock()
			e.cond.Broadcast()
			e.mu.Unlock()
		case <-stopWait:
		}
	}()

	buf := make([]byte, 32<<10)
	var off int64
	for {
		e.mu.Lock()
		for off >= e.written && !e.done && r.Context().Err() == nil {
			e.cond.Wait()
		}
		avail := e.written
		isDone := e.done
		prodErr := e.err
		e.mu.Unlock()

		if r.Context().Err() != nil {
			return
		}
		if off < avail {
			toRead := min(int64(len(buf)), avail-off)
			n, rerr := f.ReadAt(buf[:toRead], off)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
				off += int64(n)
			}
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return
			}
			continue
		}
		if isDone {
			if prodErr != nil {
				panic(http.ErrAbortHandler)
			}
			return
		}
	}
}

func wantsNonZeroRange(hdr string) bool {
	hdr = strings.TrimSpace(hdr)
	if hdr == "" {
		return false
	}
	return hdr != "bytes=0-"
}

func serveFile(w http.ResponseWriter, r *http.Request, path, contentType string) {
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "audio file unavailable", http.StatusNotFound)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		http.Error(w, "audio file unavailable", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-AMDL-Complete", "1")
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
}
