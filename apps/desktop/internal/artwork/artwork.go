// Package artwork fetches and decodes album covers for the views: off the UI
// thread, a few at a time, the ones the window shows now before any it showed
// before, sized for where they show, and kept decoded until they take more
// memory than keepBytes, the least lately shown released first.
package artwork

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/netproxy"
	"github.com/egoist/mygo/ui"
	"golang.org/x/image/draw"
)

// keepBytes bounds decoded covers. Evict the least recently shown
// first, allowing a grace period of shownLately when possible. Protect
// the last frame's covers even on an idle window that draws no frames.
// failedRelease is how long to remember an unused failed request and
// sweepEvery bounds how often to check outside memory pressure. maxSide
// limits large uploads served at a fixed URL, such as playlist covers.
const (
	keepBytes     = 384 << 20
	keepBytesJS   = 64 << 20
	rawKeepBytes  = 8 << 20
	rawMaxBytes   = 512 << 10
	shownLately   = 5 * time.Second
	lastFrame     = 250 * time.Millisecond
	failedRelease = 2 * time.Minute
	sweepEvery    = time.Minute
	maxSide       = 1200
)

// retryFirst is how long a cover that failed to load waits before it is
// tried again, doubling with each failure up to retryMost: a view asks for
// it every frame, so without a retry one dropped request would leave its
// placeholder for as long as it shows.
const (
	retryFirst = 5 * time.Second
	retryMost  = 5 * time.Minute
)

// userAgent and referer make a cover request look like the web player's.
// Apple's image CDN answers 403 to Go's default User-Agent for a size it has
// not rendered before, so without them some covers never load.
const (
	userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15"
	referer   = "https://music.apple.com/"
)

// slots is how many covers load at once. Past it, a cover waits in the
// queue: the one asked for last goes first, those one frame asked for
// within sameFrame of each other in the order asked, which is the screen's
// from the top; one not asked for in the window's last frame (lastFrame)
// leaves the queue, and one loading that the window no longer shows gives
// its slot to one waiting (pump). A frame slower than lastFrame takes the
// covers it asked for first as no longer shown: they lose a load or their
// place, and are asked for again the next frame.
const (
	slots     = 6
	sameFrame = 4 * time.Millisecond
)

// A download gives up once no byte came for stallAfter, response headers
// included, and once it took downloadMost in all. Not a deadline on the
// whole picture: a private playlist's presigned picture, served from
// Apple's blobstore at its uploaded size and no other, takes 25 to 35 s on
// a slow link, more with others loading beside it. What a download that
// gave up had received stays, up to partsMost in all, and its next try asks
// for the rest (download).
const (
	stallAfter   = 15 * time.Second
	downloadMost = 5 * time.Minute
	partsMost    = 64 << 20
	pictureMost  = 16 << 20
)

// errStalled ends a download that received nothing for stallAfter.
var errStalled = errors.New("artwork download stalled")

// fallbackPx are the smaller sizes a cover is asked for when its size is
// refused: an Apple-generated playlist cover serves 512 pixels to nobody.
var fallbackPx = []int{256, 128}

// Cache holds decoded covers. Use Get on the UI thread.
type Cache struct {
	post func(func())
	http *http.Client
	// disk, when set, keeps fetched covers across launches.
	disk     *diskCache
	entries  map[coverKey]*entry
	uploads  uploads
	previews previews
	refs     map[*ui.Bitmap]int
	// queue are the covers waiting for a slot, in the order asked for;
	// running counts the ones loading; pumpQueued says a pump waits for the
	// end of the frame, and waiting that a loading Get-only cover is to be
	// no longer shown (pump). paused suspends new fetches while the window
	// is hidden without losing active holds.
	queue               []coverKey
	running             int
	pumpQueued, waiting bool
	paused              bool
	// parts are the downloads that gave up, by the picture's key (keyOf),
	// partBytes what they hold; fetches running beside each other share
	// them under partMu.
	partMu    sync.Mutex
	parts     map[string]part
	partBytes int
	// raw retains recently fetched compressed cover bytes in RAM keyed by
	// normalized template key. Wallpapers and evicted tiles can reuse them
	// without hitting disk or re-downloading from the CDN.
	rawMu    sync.Mutex
	raw      map[string]rawCover
	rawIndex map[rawDigest][]*original
	rawHead  string
	rawTail  string
	rawBytes int
	// bytes is what the decoded covers of entries take, and keep its bound:
	// keepBytes but in tests.
	bytes, keep int
	// lastGet is the last Get, in the window's last frame; sweepQueued
	// says a sweep waits for the end of the frame.
	lastGet     time.Time
	sweepQueued bool
	swept       time.Time
	// now is time.Now and after wraps time.AfterFunc, overridable in tests.
	now   func() time.Time
	after func(time.Duration, func()) func()
}

// coverKey names a cover by its URL template's key (keyOf) and size: Get,
// which runs for each cover every frame, fills the URL only to fetch it.
type coverKey struct {
	template string
	px       int
}

type rawDigest struct {
	sum [sha256.Size]byte
	len int
}

type rawCover struct {
	*original
	px       int
	fallback []int // larger buckets the CDN refused, scoped to this cache entry
	prev     string
	next     string
}

type original struct {
	data    []byte
	digest  rawDigest
	indexed bool
	refs    int // under rawMu, one per normalized template
}

type entry struct {
	// src is the URL template last asked for under the entry's key, which
	// a fetch reads (keyOf).
	src string
	img ui.ImageSource
	// A fixed URL has a single entry even if its signed query changes.
	// A browser can show a small rendition until a larger holder arrives.
	want, loaded int
	// fit is the display size requested for this decode. A native upload
	// keeps its full pixels even when the first view only uses a thumbnail.
	fit int
	// sig notifies retained Hold subscribers when img changes, created
	// lazily on Hold so Get-only callers do not touch the reactive graph.
	sig *ui.Signal[ui.ImageSource]
	// holders counts mounted views currently retaining this entry via Hold.
	holders int
	// bytes is what img takes decoded.
	bytes int
	// used is LRU recency (updated by Get, Hold, and release). lastGet is
	// updated only by frame-polling Get so released holds immediately stop
	// counting as shown while keeping LRU recency for sweep.
	used    time.Time
	lastGet time.Time
	// loading is set while the cover waits in the queue or loads; running
	// while it loads, which cancel stops. gen distinguishes in-flight
	// fetches across Pause/ReleaseDecoded/Resume cycles. pixelsReleased is
	// set once the offscreen bitmap dropped its CPU RGBA buffer via
	// ReleasePixels while keeping its compressed backing bytes and GPU texture.
	loading, running bool
	pixelsReleased   bool
	gen              uint64
	cancel           context.CancelFunc
	// failures counts the loads that failed in a row, the last at failedAt.
	// stopRetry cancels a pending retained-mode retry timer; retryGen guards
	// stale timer callbacks.
	failures  int
	failedAt  time.Time
	retryGen  uint64
	stopRetry func()
}

func (e *entry) ready() bool {
	return e.img != nil && e.loaded >= e.want
}

func (e *entry) setImage(img ui.ImageSource) {
	e.img = img
	if e.sig != nil {
		e.sig.Set(img)
	}
}

func (e *entry) clearRetry() {
	e.retryGen++
	if e.stopRetry != nil {
		e.stopRetry()
		e.stopRetry = nil
	}
}

func defaultAfter(d time.Duration, fn func()) func() {
	t := time.AfterFunc(d, fn)
	return func() { _ = t.Stop() }
}

// New returns a cache that hands decoded covers to the UI thread with post,
// which redraws.
func New(post func(func())) *Cache {
	// Covers come from Apple's CDN on the internet, so they go through the
	// system's proxy settings as a browser's requests would.
	return NewWith(post, netproxy.Transport())
}

// NewWith is New with covers fetched through rt, such as the demo's
// backend.
func NewWith(post func(func()), rt http.RoundTripper) *Cache {
	// No client timeout: download bounds each request (stallAfter).
	limit := keepBytes
	if runtime.GOOS == "js" {
		limit = keepBytesJS
	}
	return &Cache{
		post:    post,
		http:    &http.Client{Transport: rt},
		entries: map[coverKey]*entry{},
		keep:    limit,
		now:     time.Now,
		after:   defaultAfter,
	}
}

// SetAfter replaces the timer scheduler (default time.AfterFunc), for tests.
func (c *Cache) SetAfter(fn func(time.Duration, func()) func()) {
	if fn == nil {
		c.after = defaultAfter
		return
	}
	c.after = fn
}

// Key returns the deduplicated cache identity (normalized URL key and rounded
// pixel bucket) for template at px pixels. Presigned URLs with rotating
// signatures map to the same key; templates without {w} use bucket 0.
func Key(template string, px int) (string, int) {
	if template == "" {
		return "", 0
	}
	if strings.Contains(template, "{w}") {
		return keyOf(template), bucket(px)
	}
	return keyOf(template), 0
}

// ViewKey is the identity watched by a mounted cover. On the web, a
// resize may need a larger decode of a single fixed URL. Watch its size
// bucket without treating a renewed signature as new artwork.
func ViewKey(template string, px int) (string, int) {
	k, b := Key(template, px)
	if runtime.GOOS == "js" && k != "" && b == 0 {
		return k, bucket(px)
	}
	return k, b
}

// URL fills an artwork URL template, whose {w}x{h} and {f} placeholders the
// catalog leaves for the client, for a square of px pixels. A URL without
// placeholders, as a private playlist's, is returned as it is.
func URL(template string, px int) string {
	n := strconv.Itoa(px)
	return strings.NewReplacer("{w}", n, "{h}", n, "{f}", "jpg").Replace(template)
}

// Peek returns the already-decoded cover for template at px pixels, or nil
// when not decoded in RAM. It never starts a fetch or mutates cache state.
func (c *Cache) Peek(template string, px int) ui.ImageSource {
	k, b := Key(template, px)
	if k == "" {
		return nil
	}
	if e := c.entries[coverKey{k, b}]; e != nil {
		return e.img
	}
	return nil
}

// Preview returns the largest already decoded version of the same artwork.
// A new detail view can keep a thumbnail on screen while it holds a larger
// size. Neither start a fetch nor sync-decode pixels released by a sweep.
func (c *Cache) Preview(template string) ui.ImageSource {
	if c == nil || template == "" {
		return nil
	}
	key, b := Key(template, 1)
	// Fixed URLs already share one entry at every size.
	if b == 0 {
		return nil
	}
	for i := len(coverSizes) - 1; i >= 0; i-- {
		if e := c.entries[coverKey{key, coverSizes[i]}]; e != nil && e.img != nil && !e.pixelsReleased {
			return e.img
		}
	}
	return nil
}

func (c *Cache) request(key coverKey, px int, now time.Time) *entry {
	e := c.entries[key]
	if e == nil {
		e = &entry{}
		c.entries[key] = e
		if img, loaded := c.previews.ready(key.template, px); img != nil {
			e.img, e.bytes, e.loaded = img, decodedBytes(img), loaded
			c.retainCover(img)
			c.PeekBytes(key.template)
		}
	} else if runtime.GOOS == "js" && e.img != nil && e.holders == 0 && now.Sub(e.lastGet) > lastFrame {
		// Returning to a decoded tile bypasses both smaller caches. Keep
		// them in display order too, or the next eviction can leave this
		// page without even a thumbnail. Don't reorder on every Get frame.
		c.previews.get(key.template)
		c.PeekBytes(key.template)
	}
	e.fit = px
	if runtime.GOOS == "js" && key.px == 0 {
		e.want = max(e.want, bucket(px))
	}
	return e
}

// Hold retains the cover for template at px pixels for a mounted retained view,
// returning a per-entry Signal that receives the decoded ImageSource without a
// global UI redraw and an idempotent release function to call on unmount.
func (c *Cache) Hold(template string, px int) (*ui.Signal[ui.ImageSource], func()) {
	k, b := Key(template, px)
	if k == "" {
		return nil, nil
	}
	key := coverKey{k, b}
	now := c.now()
	e := c.request(key, px, now)
	e.holders++
	e.used, e.src, e.pixelsReleased = now, template, false
	if e.sig == nil {
		img := e.img
		// The mounted tile is usually sharper than its small eviction
		// preview. Keep those pixels through the flight into detail.
		if img == nil && runtime.GOOS == "js" && b > previewSide {
			img = c.Preview(template)
		}
		if img == nil {
			img = c.previews.get(k)
		}
		e.sig = ui.NewSignal(img)
	}
	sig := e.sig
	if !c.paused {
		c.ensureLoaded(key, e, now)
	}
	c.maybeScheduleSweep(now)

	released := false
	return sig, func() {
		if released {
			return
		}
		released = true
		if e.holders > 0 {
			e.holders--
		}
		t := c.now()
		e.used = t
		if e.holders == 0 {
			// A pending request may have lent this view a thumbnail.
			if e.img == nil {
				e.sig = nil
			}
			e.clearRetry()
			if len(c.queue) > 0 && (e.running || e.loading) {
				c.schedulePump()
			}
		}
		c.maybeScheduleSweep(t)
	}
}

// Get returns the cover at template sized to px pixels, or nil while it
// loads or when it cannot be had; the view redraws once it arrives. Sizes
// round up to a few steps so one cover is not fetched at every size a
// layout passes through.
func (c *Cache) Get(template string, px int) ui.ImageSource {
	k, b := Key(template, px)
	if k == "" {
		return nil
	}
	key := coverKey{k, b}
	now := c.now()
	e := c.request(key, px, now)
	first := e.lastGet.IsZero()
	e.used, e.lastGet, e.src, e.pixelsReleased, c.lastGet = now, now, template, false, now
	if !c.paused {
		c.ensureLoaded(key, e, now)
	}
	// Polling a large visible set on every frame must not itself trigger
	// another frame. Recheck the budget when a cover joins it.
	if first || now.Sub(c.swept) > sweepEvery {
		c.maybeScheduleSweep(now)
	}
	if e.img == nil {
		return c.previews.get(k)
	}
	return e.img
}

func (c *Cache) ensureLoaded(key coverKey, e *entry, now time.Time) {
	if e.ready() || e.loading {
		return
	}
	if e.failures == 0 || now.Sub(e.failedAt) >= retryWait(e.failures) {
		c.startOrQueue(key, e)
		return
	}
	if e.holders > 0 && e.stopRetry == nil {
		c.scheduleRetry(key, e, retryWait(e.failures)-now.Sub(e.failedAt))
	}
}

func (c *Cache) startOrQueue(key coverKey, e *entry) {
	if c.paused || e.ready() || e.loading {
		return
	}
	e.clearRetry()
	e.loading = true
	if c.running < slots {
		c.start(key, e)
	} else {
		c.queue = append(c.queue, key)
		c.schedulePump()
	}
}

func (c *Cache) schedulePump() {
	if c.pumpQueued || c.paused {
		return
	}
	c.pumpQueued = true
	c.post(c.pump)
}

func (c *Cache) scheduleRetry(key coverKey, e *entry, d time.Duration) {
	e.clearRetry()
	rgen := e.retryGen
	e.stopRetry = c.after(d, func() {
		c.post(func() {
			if c.entries[key] != e || e.retryGen != rgen {
				return
			}
			e.stopRetry = nil
			if c.paused || e.holders == 0 || e.ready() || e.loading {
				return
			}
			e.used = c.now()
			c.startOrQueue(key, e)
		})
	})
}

func (c *Cache) maybeScheduleSweep(now time.Time) {
	if c.swept.IsZero() {
		c.swept = now
	}
	// Reusing a live bitmap bypasses fetch's budget check. Coalesce those
	// hits, and trim again when a held set larger than the budget unmounts.
	if (c.bytes > c.keep || now.Sub(c.swept) > sweepEvery) && !c.sweepQueued {
		c.sweepQueued = true
		c.post(func() {
			c.sweepQueued = false
			c.sweep(c.now())
		})
	}
}

// retryWait is how long a cover waits after its nth failure in a row.
func retryWait(n int) time.Duration {
	return min(retryFirst<<min(n-1, 10), retryMost)
}

var coverSizes = [...]int{64, 128, 256, 384, 512, 768, 1200}

func bucket(px int) int {
	for _, b := range coverSizes {
		if px <= b {
			return b
		}
	}
	return coverSizes[len(coverSizes)-1]
}

// shown reports whether e is currently retained via Hold or was asked for by
// the window's last Get frame.
func (c *Cache) shown(e *entry) bool {
	if e.holders > 0 {
		return true
	}
	return !e.lastGet.IsZero() && !e.lastGet.Before(c.lastGet.Add(-lastFrame))
}

// coverLoad snapshots the preview on the UI thread. A worker decoding the same
// original can skip a second canvas readback without touching the LRU.
type coverLoad struct {
	*Cache
	fit   int
	thumb *ui.Bitmap
}

// start loads the cover of e in a slot.
func (c *Cache) start(key coverKey, e *entry) {
	ctx, cancel := context.WithCancel(context.Background())
	c.running++
	e.gen++
	gen := e.gen
	e.running, e.cancel = true, cancel
	load := coverLoad{Cache: c, fit: e.fit, thumb: c.previews.reusable(key.template)}
	go load.fetch(ctx, cancel, key, e, e.src, gen, max(key.px, e.want))
}

// pump runs after covers are queued or released: unshown covers leave the
// queue, and each loading cover no longer shown, the one shown longest ago
// first, gives its slot to one that is, as long as one waits. For frame-polled
// Get covers (holders == 0), a loading cover becomes unshown lastFrame after
// its last Get and pump looks again then.
func (c *Cache) pump() {
	c.pumpQueued = false
	if c.paused {
		return
	}
	c.dropUnshown()
	var stale []*entry
	for _, e := range c.entries {
		if e.running && e.cancel != nil && !c.shown(e) {
			stale = append(stale, e)
		}
	}
	slices.SortFunc(stale, func(a, b *entry) int { return a.used.Compare(b.used) })
	for _, e := range stale[:min(len(stale), len(c.queue))] {
		e.cancel()
		// Its slot frees as its fetch returns (fetch).
		e.cancel = nil
	}
	if len(c.queue) == 0 || c.waiting {
		return
	}
	var last, soonest time.Time
	for _, k := range c.queue {
		if u := c.entries[k].used; u.After(last) {
			last = u
		}
	}
	for _, e := range c.entries {
		if e.holders == 0 && e.running && e.cancel != nil && !e.lastGet.IsZero() && e.lastGet.Before(last.Add(-sameFrame)) && (soonest.IsZero() || e.lastGet.Before(soonest)) {
			soonest = e.lastGet
		}
	}
	if !soonest.IsZero() {
		c.waiting = true
		c.after(max(soonest.Add(lastFrame).Sub(c.lastGet), 0)+time.Millisecond, func() {
			c.post(func() {
				c.waiting = false
				c.pump()
			})
		})
	}
}

// dropUnshown takes out of the queue the covers no longer retained or asked
// for; a view showing one again asks for it again.
func (c *Cache) dropUnshown() {
	c.queue = slices.DeleteFunc(c.queue, func(k coverKey) bool {
		e := c.entries[k]
		if e == nil || !e.loading || e.running {
			return true
		}
		if !c.shown(e) {
			e.loading = false
			return true
		}
		return false
	})
}

// next starts the queued covers while slots are free, the ones asked for last
// first.
func (c *Cache) next() {
	if c.paused {
		return
	}
	c.dropUnshown()
	for c.running < slots && len(c.queue) > 0 {
		var last time.Time
		for _, k := range c.queue {
			if u := c.entries[k].used; u.After(last) {
				last = u
			}
		}
		i := slices.IndexFunc(c.queue, func(k coverKey) bool { return !c.entries[k].used.Before(last.Add(-sameFrame)) })
		k := c.queue[i]
		c.queue = slices.Delete(c.queue, i, i+1)
		c.start(k, c.entries[k])
	}
}

func (c coverLoad) fetch(ctx context.Context, cancel context.CancelFunc, key coverKey, origin *entry, template string, gen uint64, want int) {
	url := URL(template, want)
	pic, status, err := c.loadSized(ctx, template, want)
	cancel()
	c.post(func() {
		c.running--
		defer c.next()
		e := c.entries[key]
		if e == nil || e != origin || e.gen != gen {
			return
		}
		e.loading, e.running, e.cancel = false, false, nil
		if errors.Is(err, context.Canceled) {
			// If a retained view is still holding this cover and the cache is
			// active, re-enqueue immediately rather than waiting for a frame Get.
			if e.holders > 0 && !c.paused && !e.ready() {
				e.loading = true
				c.queue = append(c.queue, key)
			}
			return
		}
		if err != nil {
			e.failures++
			e.failedAt = c.now()
			if e.failures == 1 {
				slog.Warn("artwork fetch failed", "url", url, "status", status, "err", err)
			} else {
				slog.Debug("artwork fetch failed again", "url", url, "status", status, "failures", e.failures, "err", err)
			}
			if e.holders > 0 {
				if !c.paused {
					c.scheduleRetry(key, e, retryWait(e.failures))
				}
			} else {
				// Legacy Get caller: wake the UI thread when retry is due.
				c.after(retryWait(e.failures), func() { c.post(func() {}) })
			}
			return
		}
		if e.img != nil {
			c.forgetCover(e)
		}
		e.failures, e.bytes, e.pixelsReleased, e.loaded = 0, decodedBytes(pic.img), false, want
		c.previews.put(key.template, pic.thumb)
		e.setImage(pic.img)
		c.retainCover(pic.img)
		now := c.now()
		// A larger view can have joined the same upload during decode.
		if !e.ready() && c.shown(e) {
			c.ensureLoaded(key, e, now)
		}
		if c.bytes > c.keep {
			c.sweep(now)
		} else {
			c.maybeScheduleSweep(now)
		}
	})
}

// PeekBytes returns already-fetched compressed cover bytes in RAM for template
// (at any previously loaded size bucket) without touching disk or the network.
// Safe to call from any goroutine or the UI thread.
func (c *Cache) PeekBytes(template string) ([]byte, bool) {
	if c == nil || template == "" {
		return nil, false
	}
	k, _ := Key(template, 256)
	if k == "" {
		return nil, false
	}
	c.rawMu.Lock()
	rc, ok := c.raw[k]
	if ok {
		c.touchRawOrderLocked(k)
	}
	c.rawMu.Unlock()
	if !ok || len(rc.data) == 0 {
		return nil, false
	}
	return rc.data, true
}

const rawMaxEntries = 512

func rawLimits() (budget, largest int) {
	if runtime.GOOS == "js" {
		// No artwork directory in the browser. Keep room for large
		// uploaded JPEGs alongside the much smaller catalog covers.
		return 24 << 20, 2 << 20
	}
	return rawKeepBytes, rawMaxBytes
}

func (c *Cache) appendRawOrderLocked(key string, r *rawCover) {
	r.prev = c.rawTail
	r.next = ""
	if c.rawTail != "" {
		tail := c.raw[c.rawTail]
		tail.next = key
		c.raw[c.rawTail] = tail
	} else {
		c.rawHead = key
	}
	c.rawTail = key
}

func (c *Cache) unlinkRawOrderLocked(key string, r rawCover) {
	if r.prev != "" {
		p := c.raw[r.prev]
		p.next = r.next
		c.raw[r.prev] = p
	} else {
		c.rawHead = r.next
	}
	if r.next != "" {
		n := c.raw[r.next]
		n.prev = r.prev
		c.raw[r.next] = n
	} else {
		c.rawTail = r.prev
	}
}

func (c *Cache) touchRawOrderLocked(key string) {
	if c.rawTail == key {
		return
	}
	r := c.raw[key]
	c.unlinkRawOrderLocked(key, r)
	c.appendRawOrderLocked(key, &r)
	c.raw[key] = r
}

func (c *Cache) dropRaw(key string) {
	r, ok := c.raw[key]
	if !ok {
		return
	}
	c.unlinkRawOrderLocked(key, r)
	delete(c.raw, key)
	r.refs--
	if r.refs == 0 {
		c.rawBytes -= cap(r.data)
		if r.indexed {
			bucket := c.rawIndex[r.digest]
			if idx := slices.Index(bucket, r.original); idx >= 0 {
				bucket = slices.Delete(bucket, idx, idx+1)
				if len(bucket) == 0 {
					delete(c.rawIndex, r.digest)
				} else {
					c.rawIndex[r.digest] = bucket
				}
			}
		}
	}
}

func (c *Cache) putRaw(template string, px int, data []byte) {
	budget, largest := rawLimits()
	if c == nil || template == "" || len(data) == 0 || len(data) > largest {
		return
	}
	k, size := Key(template, px)
	// A single uploaded picture can have a signed URL for each song.
	// Hash outside rawMu and confirm exact body equality only on digest hits.
	var digest rawDigest
	indexed := k != template
	if indexed {
		c.rawMu.Lock()
		if prev, ok := c.raw[k]; ok && prev.px >= size {
			c.touchRawOrderLocked(k)
			c.rawMu.Unlock()
			return
		}
		c.rawMu.Unlock()
		digest = rawDigest{sum: sha256.Sum256(data), len: len(data)}
	}
	c.rawMu.Lock()
	defer c.rawMu.Unlock()
	if c.raw == nil {
		c.raw = map[string]rawCover{}
	}
	prev, ok := c.raw[k]
	if ok {
		if prev.px >= size {
			c.touchRawOrderLocked(k)
			return
		}
		c.dropRaw(k)
	}
	var src *original
	if indexed {
		for _, cand := range c.rawIndex[digest] {
			if bytes.Equal(cand.data, data) {
				src = cand
				break
			}
		}
	}
	if src == nil {
		src = &original{data: data, digest: digest, indexed: indexed}
		c.rawBytes += cap(data)
		if indexed {
			if c.rawIndex == nil {
				c.rawIndex = map[rawDigest][]*original{}
			}
			c.rawIndex[digest] = append(c.rawIndex[digest], src)
		}
	}
	src.refs++
	rc := rawCover{original: src, px: size, fallback: prev.fallback}
	c.appendRawOrderLocked(k, &rc)
	c.raw[k] = rc
	for c.rawBytes > budget || len(c.raw) > rawMaxEntries {
		c.dropRaw(c.rawHead)
	}
}

// The disk cache aliases a refused URL to a successful smaller response.
// Keep the same association in RAM, without mislabelling the original's
// resolution or suppressing an untried size.
func (c *Cache) rememberFallback(template string, want, served int) {
	k := keyOf(template)
	c.rawMu.Lock()
	defer c.rawMu.Unlock()
	if r, ok := c.raw[k]; ok && r.px >= served && r.px < want && !slices.Contains(r.fallback, want) {
		r.fallback = append(r.fallback, want)
		c.raw[k] = r
	}
}

// FetchBytes returns raw encoded image bytes for template at px pixels,
// checking the in-memory raw cache first, then the disk cache, and falling
// back to c.download through the cache's HTTP transport. Safe to call from
// background goroutines.
func (c *Cache) FetchBytes(ctx context.Context, template string, px int) ([]byte, error) {
	if c == nil || template == "" {
		return nil, fmt.Errorf("artwork: empty template")
	}
	if data, ok := c.PeekBytes(template); ok {
		return data, nil
	}
	want := bucket(px)
	u := URL(template, want)
	if data, ok := c.disk.get(keyOf(u)); ok && len(data) > 0 {
		c.putRaw(template, want, data)
		return data, nil
	}
	if strings.Contains(template, "{w}") {
		for _, alt := range []int{256, 384, 512, 128, 768, 1200, 64} {
			if data, ok := c.disk.get(keyOf(URL(template, alt))); ok && len(data) > 0 {
				c.putRaw(template, alt, data)
				return data, nil
			}
		}
	}
	data, status, err := c.download(ctx, u)
	if err != nil {
		if refused(status) && strings.Contains(template, "{w}") {
			for _, alt := range fallbackPx {
				if alt >= want {
					continue
				}
				if d, _, ferr := c.download(ctx, URL(template, alt)); ferr == nil && len(d) > 0 {
					c.disk.put(keyOf(u), d)
					c.putRaw(template, alt, d)
					c.rememberFallback(template, want, alt)
					return d, nil
				}
			}
		}
		return nil, err
	}
	c.disk.put(keyOf(u), data)
	c.putRaw(template, want, data)
	return data, nil
}

// loadSized loads the cover at its size, or, when the CDN refuses that size,
// at the next smaller one that it serves.
func (c coverLoad) loadSized(ctx context.Context, template string, want int) (picture, int, error) {
	pic, status, err := c.load(ctx, template, want, URL(template, want))
	if err == nil || !refused(status) || !strings.Contains(template, "{w}") {
		return pic, status, err
	}
	for _, px := range fallbackPx {
		if px >= want {
			continue
		}
		if smaller, _, ferr := c.load(ctx, template, px, URL(template, px)); ferr == nil {
			c.rememberFallback(template, want, px)
			// The disk keeps it under the refused size's URL too, so a later
			// load of that size finds it without asking the CDN again.
			if data, ok := c.disk.get(keyOf(URL(template, px))); ok {
				c.disk.put(keyOf(URL(template, want)), data)
			}
			return smaller, http.StatusOK, nil
		}
	}
	return pic, status, err
}

// keyOf is what names the picture at url in the caches: url itself, but
// for a presigned link, as a private playlist's cover is, whose signature
// changes with every read of the playlist; its path is the picture.
func keyOf(url string) string {
	if i := strings.IndexByte(url, '?'); i >= 0 && strings.Contains(url[i:], "X-Amz-Signature=") {
		return url[:i]
	}
	return url
}

// refused reports a status that another size of the same cover may not get.
func refused(status int) bool { return status == http.StatusForbidden || status == http.StatusNotFound }

// cachedOriginal returns a suitable response or a known fallback for
// this bucket. At a fixed URL every size comes from the same bytes.
func (c *Cache) cachedOriginal(template string, px int) []byte {
	k, b := Key(template, px)
	c.rawMu.Lock()
	defer c.rawMu.Unlock()
	r, ok := c.raw[k]
	if ok && (b == 0 || r.px == b || runtime.GOOS == "js" && r.px >= b || slices.Contains(r.fallback, b)) {
		c.touchRawOrderLocked(k)
		return r.data
	}
	return nil
}

// load tries the encoded bytes already in this session before opening
// a file or a new HTTP request. Invalid cached bytes fall through.
func (c coverLoad) load(ctx context.Context, template string, px int, url string) (picture, int, error) {
	if data := c.cachedOriginal(template, px); data != nil {
		if pic, err := c.decodeCover(ctx, url, data, px); err == nil {
			return pic, http.StatusOK, nil
		}
		if err := ctx.Err(); err != nil {
			return picture{}, 0, err
		}
		// FetchBytes can cache a response before its first decode.
		// Drop only that body: another request may have replaced it.
		k := keyOf(template)
		c.rawMu.Lock()
		if cur, ok := c.raw[k]; ok && &cur.data[0] == &data[0] {
			c.dropRaw(k)
		}
		c.rawMu.Unlock()
	}
	// A newly fetched body can differ from the one behind the old preview.
	c.thumb = nil
	if data, ok := c.disk.get(keyOf(url)); ok {
		if pic, err := c.decodeCover(ctx, url, data, px); err == nil {
			c.putRaw(template, px, data)
			return pic, http.StatusOK, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return picture{}, 0, err
	}
	data, status, err := c.download(ctx, url)
	if err != nil {
		return picture{}, status, err
	}
	if err := ctx.Err(); err != nil {
		return picture{}, status, err
	}
	pic, err := c.decodeCover(ctx, url, data, px)
	if err != nil {
		return picture{}, status, err
	}
	if len(pic.resized) > 0 {
		data = pic.resized
	}
	c.disk.put(keyOf(url), data)
	c.putRaw(template, px, data)
	return pic, status, nil
}

type picture struct {
	img     ui.ImageSource
	thumb   *ui.Bitmap
	resized []byte
}

// Decode a large upload once. Ordinary JPEGs can be resized directly from
// YCbCr, without creating a full RGBA copy. Cache a smaller encoded JPEG
// when possible so the next launch skips that work.
func decodeAndFitGo(data []byte) (ui.ImageSource, []byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	w, h := cfg.Width, cfg.Height
	if err != nil || max(w, h) <= maxSide {
		img, err := ui.DecodeImage(data)
		return img, nil, err
	}
	if format != "jpeg" || bytes.Contains(data, []byte("Exif\x00\x00")) {
		// Let MyGo handle the orientation and alpha channel. Keep the
		// original on disk rather than flattening it into a JPEG.
		img, err := ui.DecodeBitmapScaled(data, maxSide)
		if err != nil {
			return nil, nil, err
		}
		return img, nil, nil
	}
	src, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, nil, err
	}
	f := float64(maxSide) / float64(max(w, h))
	dst := image.NewRGBA(image.Rect(0, 0, max(1, int(float64(w)*f)), max(1, int(float64(h)*f))))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	var resized []byte
	if jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 90}) == nil && buf.Len() < len(data) {
		resized = buf.Bytes()
		if bm, err := ui.DecodeBitmap(resized); err == nil {
			return bm, resized, nil
		}
	}
	return ui.NewBitmap(dst), resized, nil
}

// part is what a download that gave up had received of a picture, and the
// validator (ETag or Last-Modified) it came with, which the rest must match.
type part struct {
	data      []byte
	validator string
}

func (c *Cache) takePart(key string) part {
	c.partMu.Lock()
	defer c.partMu.Unlock()
	p := c.parts[key]
	delete(c.parts, key)
	c.partBytes -= len(p.data)
	return p
}

func (c *Cache) keepPart(key string, p part) {
	if len(p.data) == 0 || len(p.data) > partsMost {
		return
	}
	c.partMu.Lock()
	defer c.partMu.Unlock()
	if c.parts == nil || c.partBytes+len(p.data) > partsMost {
		// The ones kept are dropped, not trimmed: past the bound a slow
		// link is the least of the trouble.
		c.parts, c.partBytes = map[string]part{}, 0
	}
	c.parts[key] = p
	c.partBytes += len(p.data)
}

// download reads the picture at url, going on from what an earlier
// download of it received when the server takes a Range and the picture
// is the same (If-Range).
func (c *Cache) download(ctx context.Context, url string) ([]byte, int, error) {
	key := keyOf(url)
	have := c.takePart(key)
	ctx, cancel := context.WithTimeout(ctx, downloadMost)
	defer cancel()
	ctx, stall := context.WithCancelCause(ctx)
	idle := time.AfterFunc(stallAfter, func() { stall(errStalled) })
	defer idle.Stop()
	// The cause: errStalled, the deadline, or a fetch given up (pump).
	why := func(err error) error {
		if cause := context.Cause(ctx); cause != nil {
			return fmt.Errorf("artwork %s: %w", url, cause)
		}
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	if runtime.GOOS != "js" {
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Referer", referer)
		if len(have.data) > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", len(have.data)))
			if have.validator != "" {
				req.Header.Set("If-Range", have.validator)
			}
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.keepPart(key, have)
		return nil, 0, why(err)
	}
	defer resp.Body.Close()
	validator := resp.Header.Get("ETag")
	if validator == "" {
		validator = resp.Header.Get("Last-Modified")
	}
	var data []byte
	switch {
	case resp.StatusCode == http.StatusPartialContent && len(have.data) > 0 &&
		strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", len(have.data))):
		data, validator = have.data, have.validator
	case resp.StatusCode == http.StatusOK:
		// The whole picture: the server took no Range, or it changed.
	default:
		return nil, resp.StatusCode, fmt.Errorf("artwork %s: %s", url, resp.Status)
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			idle.Reset(stallAfter)
			data = append(data, buf[:n]...)
			if len(data) > pictureMost {
				return nil, resp.StatusCode, errors.New("artwork larger than 16 MiB")
			}
		}
		if err == io.EOF {
			return data, http.StatusOK, nil
		}
		if err != nil {
			c.keepPart(key, part{data, validator})
			return nil, resp.StatusCode, why(err)
		}
	}
}

const sweepBatchLimit = 8

// sweep forgets covers that failed and are not held or asked for, then releases
// the covers shown longest ago while the kept ones take more than keep,
// none that are currently held or that the last Get frame drew.
// ReleasePixels and eviction work are bounded per UI turn so large sweeps
// cannot cause frame spikes; remaining work is rescheduled via post.
func (c *Cache) sweep(now time.Time) {
	c.swept = now
	var old []coverKey
	released := 0
	hasMore := false
	for k, e := range c.entries {
		switch {
		case e.loading || e.holders > 0:
		case e.img == nil && now.Sub(e.used) > failedRelease:
			e.clearRetry()
			delete(c.entries, k)
		case e.img != nil && !c.shown(e):
			// A fast scroll can visit hundreds of tiles in the grace
			// period. Under memory pressure, a thumbnail can cover the
			// first frame back while the full bitmap is decoded again.
			if now.Sub(e.used) <= shownLately {
				if c.bytes > c.keep && c.previews.images[k.template].thumb != nil {
					old = append(old, k)
				}
				continue
			}
			// Drop CPU-side RGBA pixels for offscreen bitmaps while keeping
			// their GPU textures and compressed backing data for fast return.
			if !e.pixelsReleased {
				if bm, ok := e.img.(*ui.Bitmap); ok && c.refs[bm] <= 1 {
					if released < sweepBatchLimit {
						bm.ReleasePixels()
						e.pixelsReleased = true
						released++
					} else {
						hasMore = true
					}
				}
			}
			old = append(old, k)
		}
	}
	if c.bytes > c.keep {
		slices.SortFunc(old, func(a, b coverKey) int { return c.entries[a].used.Compare(c.entries[b].used) })
		evicted := 0
		for i, k := range old {
			if c.bytes <= c.keep {
				break
			}
			e := c.entries[k]
			c.previews.remember(k.template, e)
			c.forgetCover(e)
			e.clearRetry()
			delete(c.entries, k)
			evicted++
			if c.bytes > c.keep && evicted >= sweepBatchLimit && i < len(old)-1 {
				hasMore = true
				break
			}
		}
	}
	if hasMore && !c.sweepQueued && !c.paused && c.post != nil {
		c.sweepQueued = true
		c.post(func() {
			c.sweepQueued = false
			c.sweep(c.now())
		})
	}
}

// Pause stops in-flight and queued artwork fetches and prevents new fetches
// from starting while the window is hidden. Active holds stay registered so
// Resume can reload visible covers into their existing Signals.
func (c *Cache) Pause() {
	c.paused = true
	c.queue = nil
	for _, e := range c.entries {
		e.clearRetry()
		if e.cancel != nil {
			e.cancel()
			e.cancel = nil
		}
		if e.loading || e.running {
			e.gen++
			e.loading = false
			e.running = false
		}
	}
}

// Resume lifts Pause and re-enqueues all actively held covers whose decoded
// image is missing. Call on the UI thread when a hidden window becomes visible.
func (c *Cache) Resume() {
	c.paused = false
	now := c.now()
	for k, e := range c.entries {
		if e.holders == 0 || e.ready() || e.loading {
			continue
		}
		if e.failures == 0 || now.Sub(e.failedAt) >= retryWait(e.failures) {
			e.used = now
			c.startOrQueue(k, e)
		} else if e.stopRetry == nil {
			c.scheduleRetry(k, e, retryWait(e.failures)-now.Sub(e.failedAt))
		}
	}
	c.maybeScheduleSweep(now)
}

// ReleaseDecoded drops all decoded covers from RAM and cancels queued or
// in-flight fetches, keeping the disk cache intact so reopening a hidden window
// decodes from disk. Held entries keep their entry and reactive Signal (reset
// to nil) so Resume delivers reloaded covers directly to mounted views.
// Call on the UI thread (for example when hiding to tray).
func (c *Cache) ReleaseDecoded() {
	c.queue = nil
	for k, e := range c.entries {
		e.clearRetry()
		if e.cancel != nil {
			e.cancel()
			e.cancel = nil
		}
		if e.holders > 0 {
			e.gen++
			e.loading = false
			e.running = false
			e.failures = 0
			e.failedAt = time.Time{}
			e.bytes = 0
			e.pixelsReleased = false
			e.setImage(nil)
			continue
		}
		delete(c.entries, k)
	}
	c.bytes = 0
	clear(c.refs)
	c.uploads.reset()
	c.previews = previews{}
	c.rawMu.Lock()
	clear(c.raw)
	clear(c.rawIndex)
	c.rawHead, c.rawTail = "", ""
	c.rawBytes = 0
	c.rawMu.Unlock()
}

// decodedBytes is what img takes decoded: four bytes a pixel, and a third
// more for the smaller copies drawn as it shows small.
func decodedBytes(img ui.ImageSource) int {
	if b, ok := img.(*ui.Bitmap); ok {
		w, h := b.Size()
		return w * h * 4 * 4 / 3
	}
	return 0
}
