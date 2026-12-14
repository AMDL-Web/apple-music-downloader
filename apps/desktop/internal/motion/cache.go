package motion

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/netproxy"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/video"
)

const (
	// idleClose is how long a player nobody showed stays open, held paused by
	// MyGo while offscreen. The player keeps its frame meanwhile, so a cover
	// shown again within it, back from Settings or a hidden window, resumes.
	idleClose = 5 * time.Minute
	// maxPlayers bounds the system video players kept open at once.
	maxPlayers = 3
	// retryAfter is how long a cover that failed waits to be tried again.
	retryAfter = 5 * time.Minute
	// dirLimit bounds the cached renditions on disk; one is a few MB.
	dirLimit = 300 << 20
	// fileLimit bounds one rendition, against a playlist that never ends.
	fileLimit = 64 << 20
)

// Cache hands out players of motion covers, fetching each rendition once
// into its directory and playing it with MyGo's system video engine. Use
// Get, Has, StopAll and Close on the UI thread.
type Cache struct {
	post func(func())
	dir  string
	http *http.Client
	log  *slog.Logger

	entries     map[key]*entry
	masters     map[string]*masterSub
	pruneQueued bool
	slots       chan struct{}
	sweepAt     bool
	closed      bool
	paused      bool
	unsupported bool
	// stop ends the fetches and opens under way, which loads counts: Close
	// waits for them so nothing writes into dir once it returns.
	ctx   context.Context
	stop  context.CancelFunc
	loads sync.WaitGroup
	// trimDone closes once the startup trimDir pass finishes. Both fetch() and
	// Close() wait on it so trimDir never deletes an active .part download or
	// touches dir after Close returns.
	trimDone chan struct{}

	// now, openFile, openURL, and openData are overridable in tests.
	now      func() time.Time
	openFile func(file string) (*ui.VideoPlayer, error)
	openURL  func(rawURL string) (*ui.VideoPlayer, error)
	openData func(data []byte) (*ui.VideoPlayer, error)
	// diskless enables the browser streaming/in-memory path (true on js/wasm).
	diskless bool
}

type loadedSource struct {
	file string
	url  string
	data []byte
}

type key struct {
	master string
	px     int
}

type masterSub struct {
	sig  *ui.Signal[uint64]
	refs int
}

type entry struct {
	player   *ui.VideoPlayer
	loading  bool
	failedAt time.Time
	used     time.Time
	holders  int
}

// New returns a cache keeping renditions in dir, which hands players to
// the UI thread with post.
func New(post func(func()), dir string, log *slog.Logger) *Cache {
	if log == nil {
		log = slog.Default()
	}
	var rt http.RoundTripper = netproxy.Transport()
	if runtime.GOOS == "js" {
		rt = http.DefaultTransport
	}
	c := &Cache{
		post: post, dir: dir, log: log,
		http:     &http.Client{Transport: rt, Timeout: time.Minute},
		entries:  map[key]*entry{},
		masters:  map[string]*masterSub{},
		slots:    make(chan struct{}, 2),
		now:      time.Now,
		openFile: video.Open,
		openURL:  video.OpenURL,
		openData: video.OpenData,
		diskless: runtime.GOOS == "js",
		trimDone: make(chan struct{}),
	}
	c.ctx, c.stop = context.WithCancel(context.Background())
	if dir != "" {
		go func() {
			defer close(c.trimDone)
			trimDir(dir, dirLimit)
		}()
	} else {
		close(c.trimDone)
	}
	return c
}

// Close stops all active motion cover players and waits for any in-flight
// fetches to finish so nothing writes into the cache directory after Close
// returns. Call on the UI thread when shutting down.
func (c *Cache) Close() {
	c.closed = true
	c.stop()
	c.loads.Wait()
	if c.trimDone != nil {
		<-c.trimDone
	}
	for k, e := range c.entries {
		if e.player != nil {
			e.player.Close()
		}
		e.holders = 0
		delete(c.entries, k)
	}
	c.bumpAllMasters()
	clear(c.masters)
	c.pruneQueued = false
}

// Subscribe retains a reactive revision signal for master and returns an
// idempotent release function to invoke on unmount (from ui.OnCleanup) on the
// UI thread. Once the last subscriber leaves, a coalesced prune removes master
// from the index so browsing history never accumulates dead signals.
func (c *Cache) Subscribe(master string) (*ui.Signal[uint64], func()) {
	if master == "" || c.closed {
		return nil, nil
	}
	sub := c.masters[master]
	if sub == nil {
		sub = &masterSub{sig: ui.NewSignal[uint64](0)}
		c.masters[master] = sub
	}
	sub.refs++
	released := false
	return sub.sig, func() {
		if released {
			return
		}
		released = true
		if sub.refs > 0 {
			sub.refs--
			if sub.refs == 0 {
				c.scheduleMasterPrune()
			}
		}
	}
}

func (c *Cache) scheduleMasterPrune() {
	if c.pruneQueued || c.closed || c.post == nil {
		return
	}
	c.pruneQueued = true
	c.post(c.pruneMasters)
}

func (c *Cache) pruneMasters() {
	c.pruneQueued = false
	if c.closed {
		return
	}
	for m, sub := range c.masters {
		if sub.refs <= 0 {
			delete(c.masters, m)
		}
	}
}

func (c *Cache) bumpMaster(master string) {
	sub := c.masters[master]
	if sub == nil {
		return
	}
	if sub.refs <= 0 {
		delete(c.masters, master)
		return
	}
	sub.sig.Set(sub.sig.Peek() + 1)
}

func (c *Cache) bumpAllMasters() {
	for m, sub := range c.masters {
		if sub.refs <= 0 {
			delete(c.masters, m)
			continue
		}
		sub.sig.Set(sub.sig.Peek() + 1)
	}
}

// StopAll closes all active motion cover players and cancels in-flight loads
// while keeping the cache usable so covers resume when shown again.
// Call on the UI thread (for example when hiding the main window to the tray).
func (c *Cache) StopAll() {
	if c.closed {
		return
	}
	c.stop()
	c.ctx, c.stop = context.WithCancel(context.Background())
	for k, e := range c.entries {
		if e.player != nil {
			e.player.Close()
		}
		e.holders = 0
		delete(c.entries, k)
	}
	c.bumpAllMasters()
}

// Pause stops all active motion players and prevents mounted views from
// immediately re-opening them while the window is hidden.
func (c *Cache) Pause() {
	if c.closed {
		return
	}
	c.paused = true
	c.StopAll()
}

// Resume lifts Pause and wakes mounted views subscribed to motion covers so
// their players re-open from disk cache.
func (c *Cache) Resume() {
	if c.closed || !c.paused {
		return
	}
	c.paused = false
	c.bumpAllMasters()
}

// Hold marks p as actively mounted in a view so idleClose and maxPlayers
// sweeps never close it while visible. The returned release function must be
// called on unmount (from ui.OnCleanup) on the UI thread.
func (c *Cache) Hold(p *ui.VideoPlayer) func() {
	if p == nil || c.closed {
		return nil
	}
	var held *entry
	for _, e := range c.entries {
		if e.player == p {
			held = e
			break
		}
	}
	if held == nil {
		return nil
	}
	held.holders++
	held.used = c.now()
	released := false
	return func() {
		if released {
			return
		}
		released = true
		if held.holders > 0 {
			held.holders--
		}
		now := c.now()
		held.used = now
		if !c.closed && held.holders == 0 && held.player != nil {
			c.sweepUntracked(now, false)
		}
	}
}

// bucket rounds a size up, so views of nearly one size share a player.
func bucket(px int) int {
	for _, b := range []int{256, 384, 512, 768, 1024} {
		if px <= b {
			return b
		}
	}
	return 1080
}

// Get returns a looping muted player of the motion cover whose master
// playlist is master, at least px pixels on its shorter side; nil until it
// opens, when closed/unsupported, or after it failed. Views call it every
// frame they show the cover: a player not asked for in idleClose stops.
func (c *Cache) Get(master string, px int) *ui.VideoPlayer {
	if master == "" || c.closed || c.unsupported || (!c.diskless && c.dir == "") {
		return nil
	}
	if c.paused {
		return nil
	}
	now := c.now()
	c.sweepUntracked(now, false)
	k := key{master, bucket(px)}
	e := c.entries[k]
	if e == nil {
		e = &entry{}
		c.entries[k] = e
	}
	e.used = now
	if e.player != nil {
		if err := e.player.Err(); err != nil {
			c.log.Info("motion cover not played", "master", master, "error", err)
			e.player.Close()
			e.player = nil
			e.failedAt = now
			return nil
		}
		return e.player
	}
	if e.loading || (!e.failedAt.IsZero() && now.Sub(e.failedAt) < retryAfter) {
		return nil
	}
	e.loading = true
	retry := !e.failedAt.IsZero()
	ctx := c.ctx
	c.loads.Add(1)
	go func() {
		src, err := c.load(ctx, k, retry)
		c.post(func() {
			e.loading = false
			if c.closed || c.entries[k] != e {
				// Dropped while it fetched, or stopped by Close/StopAll.
				return
			}
			var p *ui.VideoPlayer
			if err == nil {
				// Opening a VideoPlayer initializes MyGo reactive signals and
				// must run on the UI thread; video.Open/OpenURL/OpenData return
				// immediately and decode asynchronously.
				switch {
				case src.url != "":
					p, err = c.openURL(src.url)
				case len(src.data) > 0:
					p, err = c.openData(src.data)
				default:
					p, err = c.openFile(src.file)
				}
			}
			switch {
			case errors.Is(err, video.ErrUnsupported):
				c.unsupported = true
				e.failedAt = c.now()
				c.log.Info("motion covers unsupported on this system", "error", err)
			case err != nil:
				e.failedAt = c.now()
				c.log.Info("motion cover not played", "master", master, "error", err)
			default:
				p.SetLoop(true).SetMuted(true)
				e.player = p
				e.failedAt = time.Time{}
				c.bumpMaster(k.master)
				// The view may have left while it opened: the sweep stops it
				// in time even if nothing asks again.
				c.sweep(c.now(), true)
			}
		})
	}()
	return nil
}

// Seed installs an already-opened VideoPlayer for (master, px) into the cache
// so deterministic UI tests and offline motion captures can exercise motion
// cover transitions without network HLS fetches or OS video decoders.
func (c *Cache) Seed(master string, px int, p *ui.VideoPlayer) {
	if master == "" || p == nil || c.closed {
		return
	}
	k := key{master, bucket(px)}
	if prev := c.entries[k]; prev != nil && prev.player != nil && prev.player != p {
		prev.player.Close()
	}
	c.entries[k] = &entry{player: p, used: c.now()}
	c.bumpMaster(master)
}

// Has reports whether a player of master has a decoded frame ready to show,
// without asking for one.
func (c *Cache) Has(master string) bool {
	if master == "" || c.closed {
		return false
	}
	if c.paused {
		return false
	}
	for k, e := range c.entries {
		if k.master == master && e.player != nil && e.player.Ready() && e.player.Err() == nil {
			return true
		}
	}
	return false
}

// sweep stops players not asked for lately, and the least recently asked
// for beyond maxPlayers. Actively held players (e.holders > 0) stay open until
// released. While unheld players remain open it comes back by itself, for a
// window that stopped drawing.
func (c *Cache) sweep(now time.Time, notify bool) {
	var unheld []key
	var changed []string
	heldCount := 0
	for k, e := range c.entries {
		switch {
		case e.loading:
		case e.player != nil && e.player.Err() != nil:
			c.log.Info("motion cover not played", "master", k.master, "error", e.player.Err())
			e.player.Close()
			e.player = nil
			e.failedAt = now
			changed = append(changed, k.master)
		case e.holders > 0 && e.player != nil:
			e.used = now
			heldCount++
		case !e.failedAt.IsZero() && now.Sub(e.failedAt) < retryAfter+idleClose:
			// Keep the failed entry through the first retry window. Otherwise
			// idle eviction at retryAfter would reopen the same broken file.
		case now.Sub(e.used) > idleClose:
			if e.player != nil {
				e.player.Close()
				changed = append(changed, k.master)
			}
			delete(c.entries, k)
		case e.player != nil:
			unheld = append(unheld, k)
		}
	}
	sort.Slice(unheld, func(i, j int) bool { return c.entries[unheld[i]].used.After(c.entries[unheld[j]].used) })
	keep := max(maxPlayers-heldCount, 0)
	for _, k := range unheld[min(len(unheld), keep):] {
		c.entries[k].player.Close()
		changed = append(changed, k.master)
		delete(c.entries, k)
	}
	if notify {
		for _, m := range changed {
			c.bumpMaster(m)
		}
		c.pruneMasters()
	}
	remaining := min(len(unheld), keep)
	if remaining > 0 && !c.sweepAt {
		c.sweepAt = true
		time.AfterFunc(idleClose, func() {
			c.post(func() {
				c.sweepAt = false
				if !c.closed {
					c.sweepUntracked(c.now(), true)
				}
			})
		})
	}
}

func (c *Cache) sweepUntracked(now time.Time, notify bool) {
	_ = ui.Untrack(func() struct{} {
		c.sweep(now, notify)
		return struct{}{}
	})
}

// load fetches k's cached rendition in one of the slots unless ctx ends first,
// and is done with the directory once it returns.
func (c *Cache) load(ctx context.Context, k key, retry bool) (loadedSource, error) {
	defer c.loads.Done()
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return loadedSource{}, ctx.Err()
	}
	defer func() { <-c.slots }()
	var src loadedSource
	var err error
	if c.diskless {
		src, err = c.fetchDiskless(ctx, k)
	} else {
		src.file, err = c.fetch(ctx, k, retry)
	}
	if err == nil && ctx.Err() != nil {
		return loadedSource{}, ctx.Err()
	}
	return src, err
}

// fetchDiskless resolves an Apple Music motion cover playlist for browser
// playback without local disk storage: when every piece points at one MP4 URL
// (standard Apple Music single-file fragmented MP4), it returns that direct URL
// for zero-copy <video> streaming; otherwise it concatenates segments in memory
// for Blob playback via video.OpenData.
func (c *Cache) fetchDiskless(ctx context.Context, k key) (loadedSource, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	base, err := url.Parse(k.master)
	if err != nil {
		return loadedSource{}, err
	}
	text, err := c.text(ctx, k.master)
	if err != nil {
		return loadedSource{}, err
	}
	v, ok := Pick(ParseMaster(text, base), k.px)
	if !ok {
		return loadedSource{}, errors.New("motion: no video rendition")
	}
	vBase, err := url.Parse(v.URL)
	if err != nil {
		return loadedSource{}, err
	}
	mediaText, err := c.text(ctx, v.URL)
	if err != nil {
		return loadedSource{}, err
	}
	pieces, err := parseMedia(mediaText, vBase)
	if err != nil {
		return loadedSource{}, err
	}
	if singleURL, ok := singleStreamURL(pieces); ok {
		return loadedSource{url: singleURL}, nil
	}
	var buf bytes.Buffer
	var written int64
	for _, p := range pieces {
		n, err := c.copyPiece(ctx, &buf, p, fileLimit-written)
		if err != nil {
			return loadedSource{}, err
		}
		written += n
	}
	if written == 0 {
		return loadedSource{}, io.ErrUnexpectedEOF
	}
	return loadedSource{data: buf.Bytes()}, nil
}

func singleStreamURL(pieces []piece) (string, bool) {
	if len(pieces) == 0 || pieces[0].url == "" {
		return "", false
	}
	first := pieces[0].url
	for _, p := range pieces[1:] {
		if p.url != first {
			return "", false
		}
	}
	return first, true
}

// fetch downloads the rendition for k when it is not cached yet and returns
// the local cache file path.
func (c *Cache) fetch(ctx context.Context, k key, retry bool) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if c.trimDone != nil {
		select {
		case <-c.trimDone:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	index := c.indexPath(k)
	if !retry {
		path, err := c.readIndex(index)
		if err == nil {
			return path, nil
		}
		// A damaged entry must not be re-adopted from the variant cache.
		retry = !errors.Is(err, os.ErrNotExist)
	}
	base, err := url.Parse(k.master)
	if err != nil {
		return "", err
	}
	text, err := c.text(ctx, k.master)
	if err != nil {
		return "", err
	}
	v, ok := Pick(ParseMaster(text, base), k.px)
	if !ok {
		return "", errors.New("motion: no video rendition")
	}
	file, err := c.file(ctx, v, retry)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := writeIndex(index, file); err != nil {
		c.log.Debug("motion cover index not saved", "error", err)
	}
	return file, nil
}

// file returns the cached copy of v, fetching it first when there is none.
func (c *Cache) file(ctx context.Context, v Variant, retry bool) (string, error) {
	path := filepath.Join(c.dir, cacheID(v.URL)+".mp4")
	if !retry && useRendition(path, 0) {
		return path, nil
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return "", err
	}
	base, err := url.Parse(v.URL)
	if err != nil {
		return "", err
	}
	text, err := c.text(ctx, v.URL)
	if err != nil {
		return "", err
	}
	pieces, err := parseMedia(text, base)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(c.dir, "*.part")
	if err != nil {
		return "", err
	}
	// Gone after the rename; left behind only by a fetch that failed.
	defer os.Remove(tmp.Name())
	written := int64(0)
	for _, p := range pieces {
		n, err := c.copyPiece(ctx, tmp, p, fileLimit-written)
		if err != nil {
			tmp.Close()
			return "", err
		}
		written += n
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if written == 0 {
		return "", io.ErrUnexpectedEOF
	}
	return path, os.Rename(tmp.Name(), path)
}

// copyPiece appends one byte range to w, reading at most limit bytes.
func (c *Cache) copyPiece(ctx context.Context, w io.Writer, p piece, limit int64) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return 0, err
	}
	if p.n >= 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", p.off, p.off+p.n-1))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body := io.Reader(resp.Body)
	want := limit
	switch {
	case resp.StatusCode == http.StatusPartialContent:
	case resp.StatusCode == http.StatusOK && p.n >= 0:
		// The server sent the whole file: take the range out of it.
		if _, err := io.CopyN(io.Discard, body, p.off); err != nil {
			return 0, err
		}
		want = min(want, p.n)
	case resp.StatusCode == http.StatusOK:
	default:
		return 0, fmt.Errorf("motion: %s: %s", p.url, resp.Status)
	}
	if p.n >= 0 {
		want = min(want, p.n)
	}
	n, err := io.Copy(w, io.LimitReader(body, want))
	if err == nil && p.n >= 0 && n != p.n {
		err = fmt.Errorf("motion: %s: got %d of %d bytes", p.url, n, p.n)
	}
	return n, err
}

func (c *Cache) text(ctx context.Context, u string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("motion: %s: %s", u, resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return string(raw), err
}

// trimDir deletes the least recently played renditions beyond limit bytes,
// and parts of fetches that never finished.
func trimDir(dir string, limit int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type file struct {
		path string
		size int64
		at   time.Time
	}
	var files []file
	for _, de := range entries {
		info, err := de.Info()
		if err != nil || de.IsDir() {
			continue
		}
		path := filepath.Join(dir, de.Name())
		// Trimming is best effort: a file that will not go is tried again
		// on the next start.
		if strings.HasSuffix(de.Name(), ".part") {
			os.Remove(path)
			continue
		}
		files = append(files, file{path, info.Size(), info.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].at.After(files[j].at) })
	total := int64(0)
	for _, f := range files {
		total += f.size
		if total > limit {
			os.Remove(f.path)
		}
	}
}
