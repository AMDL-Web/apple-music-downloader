package motion

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	sysvideo "github.com/egoist/mygo/ui/video"
)

// hls serves motion covers as Apple's CDN does: a master playlist with one
// square H.264 rendition, its media playlist of two byte ranges of one
// file, and the file, which honors ranges. It counts the requests for each
// path, and answers 404 for the covers in missing. With stall set, a file
// sends its first bytes, says so on stalled, and the rest only once stall
// closes.
type hls struct {
	*httptest.Server
	url            string
	rt             http.RoundTripper
	media          []byte
	mu             sync.Mutex
	hits           map[string]int
	missing        map[string]bool
	stall, stalled chan struct{}
}

type handlerRoundTripper struct{ h http.Handler }

func (rt handlerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.h.ServeHTTP(rec, r)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	res := rec.Result()
	res.Request = r
	return res, nil
}

func (h *hls) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		cover, kind, _ := strings.Cut(name, ".")
		h.mu.Lock()
		h.hits[name]++
		missing, stall, stalled := h.missing[cover], h.stall, h.stalled
		h.mu.Unlock()
		n := len(h.media)
		switch {
		case missing:
			http.NotFound(w, r)
		case kind == "mp4" && stall != nil:
			w.Write(h.media[:4])
			w.(http.Flusher).Flush()
			stalled <- struct{}{}
			select {
			case <-stall:
			case <-r.Context().Done():
			}
		case kind == "master.m3u8":
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=900000,CODECS=\"avc1.64001f\",FRAME-RATE=30.000,RESOLUTION=768x768\n%s.video.m3u8\n", cover)
		case kind == "video.m3u8":
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-MAP:URI=\"%s.mp4\",BYTERANGE=\"%d@0\"\n#EXTINF:1,\n#EXT-X-BYTERANGE:%d@%d\n%s.mp4\n", cover, n/2, n-n/2, n/2, cover)
		case kind == "mp4":
			http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(h.media))
		default:
			http.NotFound(w, r)
		}
	})
}

func newHLS(t *testing.T, media []byte) *hls {
	h := &hls{media: media, hits: map[string]int{}, missing: map[string]bool{}}
	h.Server = httptest.NewServer(h.handler())
	h.url = h.Server.URL
	t.Cleanup(h.Close)
	return h
}

func newInProcHLS(media []byte) *hls {
	h := &hls{url: "http://motion.test", media: media, hits: map[string]int{}, missing: map[string]bool{}}
	h.rt = handlerRoundTripper{h: h.handler()}
	return h
}

func (h *hls) master(cover string) string { return h.url + "/" + cover + ".master.m3u8" }

// asked is how many times cover's master playlist was fetched.
func (h *hls) asked(cover string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hits[cover+".master.m3u8"]
}

// fakeVideo is a decoder of numbered frames, 100 ms each, whose number is the
// red of every pixel; it tells when it closes. broken ones decode nothing;
// failAfter makes Next fail after that many frames.
type fakeVideo struct {
	broken    bool
	failAfter int
	n         int
	once      sync.Once
	closed    chan struct{}
}

func (v *fakeVideo) Next() (ui.VideoFrame, error) {
	if v.broken || (v.failAfter > 0 && v.n >= v.failAfter) {
		return ui.VideoFrame{}, errors.New("not a video")
	}
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for i := range 4 {
		img.Set(i%2, i/2, color.RGBA{uint8(v.n), 0, 0, 255})
	}
	v.n++
	return ui.VideoFrame{Image: img, Duration: 100 * time.Millisecond}, nil
}

func (v *fakeVideo) Rewind() error { v.n = 0; return nil }

func (v *fakeVideo) Close() error {
	v.once.Do(func() { close(v.closed) })
	return nil
}

// waitClosed fails unless v closes within a few seconds: a player closes
// its decoder on a goroutine of its own.
func waitClosed(t *testing.T, v *fakeVideo, what string) {
	t.Helper()
	select {
	case <-v.closed:
	case <-time.After(5 * time.Second):
		t.Errorf("%s: its decoder never closed", what)
	}
}

func isClosed(v *fakeVideo) bool {
	select {
	case <-v.closed:
		return true
	default:
		return false
	}
}

// fakes is a cache of covers from an hls server, on a clock the test
// moves, whose posts the test runs as the UI thread would, and whose
// openFile hook creates in-memory VideoPlayers backed by fakeVideo.
type fakes struct {
	*Cache
	posted    chan func()
	clock     time.Time
	mu        sync.Mutex
	videos    []*fakeVideo
	broken    bool
	failAfter int
	openErr   error
}

func newFakes(t *testing.T) *fakes {
	ui.TakeTurn(t)
	return newFakesWithTransport(t, nil)
}

func newInProcFakes(t *testing.T, h *hls) *fakes {
	f := newFakesWithTransport(t, h.rt)
	t.Cleanup(synctest.Wait)
	return f
}

func newFakesWithTransport(t *testing.T, rt http.RoundTripper) *fakes {
	f := &fakes{posted: make(chan func(), 64), clock: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
	f.Cache = New(func(fn func()) { f.posted <- fn }, t.TempDir(), nil)
	// No proxy between the test and its server.
	f.http = &http.Client{Transport: rt, Timeout: 10 * time.Second}
	f.now = func() time.Time { return f.clock }
	f.openFile = func(string) (*ui.VideoPlayer, error) {
		f.mu.Lock()
		openErr, broken, failAfter := f.openErr, f.broken, f.failAfter
		f.mu.Unlock()
		if openErr != nil {
			return nil, openErr
		}
		v := &fakeVideo{broken: broken, failAfter: failAfter, closed: make(chan struct{})}
		f.mu.Lock()
		f.videos = append(f.videos, v)
		f.mu.Unlock()
		p, err := ui.NewVideoPlayer(v)
		if err != nil {
			_ = v.Close()
			return nil, err
		}
		return p, nil
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// started is the decoders started so far.
func (f *fakes) started() []*fakeVideo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*fakeVideo(nil), f.videos...)
}

// ready asks for master, as each frame showing it does, until its player
// is there.
func (f *fakes) ready(t *testing.T, master string) *ui.VideoPlayer {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		if p := f.Get(master, 512); p != nil {
			return p
		}
		select {
		case fn := <-f.posted:
			fn()
		case <-deadline:
			t.Fatalf("%s never played", master)
		}
	}
}

// settle runs what the cache posts back once a player it asked for opened
// or failed to.
func (f *fakes) settle(t *testing.T) {
	t.Helper()
	select {
	case fn := <-f.posted:
		fn()
	case <-time.After(10 * time.Second):
		t.Fatal("the cache never answered")
	}
}

var fakeMedia = []byte("the file of a rendition, which only a real system video engine reads")

// A cover asked for again and again before it plays, by every frame of the
// queue hero and of the album page at their sizes, is fetched once and has
// one player; every view then shows that one muted player.
func TestEveryViewOfACoverShowsOnePlayer(t *testing.T) {
	t.Parallel()
	h, f := newHLS(t, fakeMedia), newFakes(t)
	m := h.master("a")
	for range 20 {
		f.Get(m, 392)
		f.Get(m, 496)
	}
	p := f.ready(t, m)
	if !p.Muted() {
		t.Errorf("motion cover player is not muted; system video players need SetMuted(true) to pause offscreen")
	}
	for _, px := range []int{392, 496, 512} {
		if got := f.Get(m, px); got != p {
			t.Errorf("at %d px the cover has player %p, not %p", px, got, p)
		}
	}
	if n := len(f.started()); n != 1 {
		t.Errorf("%d players started for one cover", n)
	}
	if n := h.asked("a"); n != 1 {
		t.Errorf("the cover's playlist was fetched %d times", n)
	}
	if !f.Has(m) {
		t.Errorf("Has says the cover plays nowhere")
	}
}

// Closing the cache while a cover is fetched: the fetch stops, and once
// Close returns nothing writes into the cache's directory, which may be
// going away, as a test's is when it ends.
func TestClosingStopsAFetchUnderWay(t *testing.T) {
	t.Parallel()
	h, f := newHLS(t, fakeMedia), newFakes(t)
	h.mu.Lock()
	h.stall, h.stalled = make(chan struct{}), make(chan struct{}, 4)
	h.mu.Unlock()
	t.Cleanup(func() { close(h.stall) })
	f.Get(h.master("a"), 512)
	select {
	case <-h.stalled:
	case <-time.After(10 * time.Second):
		t.Fatal("the cover was never fetched")
	}
	f.Close()
	des, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range des {
		t.Errorf("closed, the cache still writes %s into its directory", de.Name())
	}
	if n := len(f.started()); n != 0 {
		t.Errorf("closed, the cache started %d players", n)
	}
	if f.Get(h.master("b"), 512) != nil || h.asked("b") != 0 {
		t.Errorf("closed, the cache fetched another cover")
	}
}

// A fourth cover playing stops the one shown longest ago, and only it.
func TestAFourthCoverStopsTheOneShownLongestAgo(t *testing.T) {
	t.Parallel()
	h, f := newHLS(t, fakeMedia), newFakes(t)
	players := map[string]*ui.VideoPlayer{}
	for _, c := range []string{"a", "b", "c", "d"} {
		players[c] = f.ready(t, h.master(c))
		f.clock = f.clock.Add(time.Second)
	}
	v := f.started()
	waitClosed(t, v[0], "the cover shown longest ago")
	for i, c := range []string{"b", "c", "d"} {
		if isClosed(v[i+1]) {
			t.Errorf("cover %s stopped too", c)
		}
		if got := f.Get(h.master(c), 512); got != players[c] {
			t.Errorf("cover %s has player %p, not its %p", c, got, players[c])
		}
	}
	if f.Get(h.master("a"), 512) != nil || f.Has(h.master("a")) {
		t.Errorf("the stopped cover still has a player")
	}
}

// A cover away from the screen, behind Settings or a hidden window, keeps
// its player for up to five minutes; after that it starts over in a new
// one, and the old one's decoder stops.
func TestACoverAwayKeepsItsPlayerForFiveMinutes(t *testing.T) {
	t.Parallel()
	h, f := newHLS(t, fakeMedia), newFakes(t)
	m := h.master("a")
	p := f.ready(t, m)
	f.clock = f.clock.Add(4*time.Minute + 59*time.Second)
	if got := f.Get(m, 512); got != p {
		t.Errorf("back after 4 min 59 s, the cover has player %p, not its %p", got, p)
	}
	f.clock = f.clock.Add(5*time.Minute + time.Second)
	if got := f.Get(m, 512); got != nil {
		t.Errorf("back after 5 min 1 s, the cover still has a player")
	}
	waitClosed(t, f.started()[0], "the cover away for long")
	if q := f.ready(t, m); q == p {
		t.Errorf("the cover started over in its old player")
	}
	if n := len(f.started()); n != 2 {
		t.Errorf("%d decoders started, not the first and a new one", n)
	}
	if n := h.asked("a"); n != 1 {
		t.Errorf("player restart fetched the master %d times", n)
	}
}

// A cover actively held by a mounted view survives past idleClose (in MyGo 1.0,
// retained views don't re-call Get on every frame) and is evicted only once
// unmounted and idle past idleClose.
func TestHeldCoverSurvivesIdleSweepUntilReleased(t *testing.T) {
	t.Parallel()
	h, f := newHLS(t, fakeMedia), newFakes(t)
	m := h.master("a")
	p := f.ready(t, m)
	release := f.Hold(p)
	if release == nil {
		t.Fatal("Hold returned nil for an active player")
	}

	// Advance well past idleClose and run sweep: held player must stay open.
	f.clock = f.clock.Add(idleClose + 2*time.Minute)
	f.sweep(f.clock, true)
	if isClosed(f.started()[0]) {
		t.Fatal("held player was evicted while mounted")
	}
	if !f.Has(m) {
		t.Fatal("Has returned false for held player")
	}

	// Opening three more covers also must not evict the held player under maxPlayers.
	for _, id := range []string{"b", "c", "d"} {
		_ = f.ready(t, h.master(id))
		f.clock = f.clock.Add(time.Second)
	}
	if isClosed(f.started()[0]) {
		t.Fatal("held player was evicted by maxPlayers cap")
	}

	// Releasing updates used timestamp; once idle past idleClose it closes cleanly.
	release()
	f.clock = f.clock.Add(idleClose + time.Second)
	f.sweep(f.clock, true)
	waitClosed(t, f.started()[0], "released idle player")
}

// A cover that cannot play leaves the still, without a crash, and is not
// fetched again on every frame: an unsupported media system stops fetching
// covers altogether; a video that will not decode or a cover the CDN no
// longer has is tried again only after a while.
func TestACoverThatCannotPlayLeavesTheStill(t *testing.T) {
	t.Parallel()
	t.Run("unsupported system video", func(t *testing.T) {
		h, f := newHLS(t, fakeMedia), newFakes(t)
		f.openErr = sysvideo.ErrUnsupported
		f.Get(h.master("a"), 512)
		f.settle(t)
		if f.Has(h.master("a")) || f.Get(h.master("b"), 512) != nil || h.asked("b") != 0 {
			t.Errorf("after ErrUnsupported, another cover was fetched (%d times)", h.asked("b"))
		}
	})
	for _, c := range []struct {
		name  string
		setup func(h *hls, f *fakes)
	}{
		{"a video that will not decode", func(h *hls, f *fakes) {
			f.broken = true
		}},
		{"a cover the CDN no longer has", func(h *hls, f *fakes) {
			h.missing["a"] = true
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ui.TakeTurn(t)
			synctest.Test(t, func(t *testing.T) {
				h := newInProcHLS(fakeMedia)
				f := newInProcFakes(t, h)
				c.setup(h, f)
				m := h.master("a")
				f.Get(m, 512)
				f.settle(t)
				for range 10 {
					if f.Get(m, 512) != nil {
						t.Fatal("the cover plays")
					}
				}
				// A frame that tried it again would hear back.
				synctest.Wait()
				select {
				case fn := <-f.posted:
					fn()
					t.Errorf("a frame tried the cover again")
				default:
				}
				if f.Has(m) || h.asked("a") != 1 {
					t.Errorf("Has %v, fetched %d times within a minute", f.Has(m), h.asked("a"))
				}
				for _, v := range f.started() {
					waitClosed(t, v, "the video that did not play")
				}
				f.clock = f.clock.Add(retryAfter + time.Second)
				f.Get(m, 512)
				f.settle(t)
				if h.asked("a") != 2 {
					t.Errorf("after %v the cover was fetched %d times, not tried again", retryAfter, h.asked("a"))
				}
			})
		})
	}
}

// A player that opens fine and then reports an asynchronous decoding error
// (as a system video player does when a codec is missing) is closed, dropped
// from Has, and backed off instead of retrying every frame.
func TestAsyncPlaybackErrorDropsPlayerAndBacksOff(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	synctest.Test(t, func(t *testing.T) {
		h := newInProcHLS(fakeMedia)
		f := newInProcFakes(t, h)
		f.failAfter = 1
		m := h.master("a")
		p := f.ready(t, m)
		tt := ui.NewTester(func() {
			ui.Video(p).Style(style.Width(4), style.Height(4))
		}, 4, 4)
		t.Cleanup(tt.Close)
		for range 20 {
			if p.Err() != nil {
				break
			}
			tt.Advance(100 * time.Millisecond)
			synctest.Wait()
		}
		if p.Err() == nil {
			t.Fatal("player never reported its async error")
		}
		if f.Has(m) {
			t.Errorf("Has still reports true after async playback error")
		}
		if got := f.Get(m, 512); got != nil {
			t.Errorf("Get returned errored player %p, want nil", got)
		}
		waitClosed(t, f.started()[0], "the errored player")
		if h.asked("a") != 1 {
			t.Errorf("fetched %d times during backoff, want 1", h.asked("a"))
		}
	})
}

// StopAll closes active players (e.g. when hiding the window to the tray)
// while allowing covers to open again once the window returns.
func TestStopAllStopsPlayersAndAllowsResume(t *testing.T) {
	t.Parallel()
	h, f := newHLS(t, fakeMedia), newFakes(t)
	m := h.master("a")
	first := f.ready(t, m)
	f.StopAll()
	waitClosed(t, f.started()[0], "the player stopped by StopAll")
	if f.Has(m) {
		t.Errorf("the cover still has a player after StopAll")
	}
	second := f.ready(t, m)
	if second == first {
		t.Errorf("resumed cover returned the closed player")
	}
}

// The cache's directory keeps the renditions played last within its limit,
// and drops parts of fetches that never finished.
func TestTheCacheDirKeepsTheLastPlayed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Now()
	for i, name := range []string{"old.mp4", "mid.mp4", "new.mp4", "x.part"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, make([]byte, 100), 0o644); err != nil {
			t.Fatal(err)
		}
		at := now.Add(time.Duration(i-3) * time.Hour)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	trimDir(dir, 250)
	var left []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if got := strings.Join(left, " "); got != "mid.mp4 new.mp4" {
		t.Errorf("the directory keeps %q, not the two played last", got)
	}
}

// Startup trimDir removes stale .part files from prior runs, while new fetches
// wait for trimDone so trimDir cannot delete an active .part download.
func TestStartupTrimCompletesBeforeActiveFetchWritesPart(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	synctest.Test(t, func(t *testing.T) {
		h := newInProcHLS(fakeMedia)
		f := newInProcFakes(t, h)
		// Wait for the real startup trimDir spawned by newInProcFakes, then replace
		// trimDone with a gated channel to prove fetch() waits before touching dir.
		<-f.trimDone
		gate := make(chan struct{})
		var closeGate sync.Once
		// Release gate before f.Close() waits on trimDone if an assertion fails.
		t.Cleanup(func() { closeGate.Do(func() { close(gate) }) })
		f.trimDone = gate

		stale := filepath.Join(f.dir, "stale.part")
		if err := os.WriteFile(stale, []byte("leftover"), 0o644); err != nil {
			t.Fatal(err)
		}

		m := h.master("a")
		f.Get(m, 512)
		// Wait until the load goroutine reaches fetch() and blocks on trimDone.
		synctest.Wait()
		entries, err := os.ReadDir(f.dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "stale.part" {
			t.Fatalf("dir before trimDone = %v, want only stale.part", entries)
		}

		trimDir(f.dir, dirLimit)
		closeGate.Do(func() { close(gate) })

		if p := f.ready(t, m); p == nil {
			t.Fatal("expected player after trimDone closed")
		}
		if _, err := os.Stat(stale); !os.IsNotExist(err) {
			t.Fatalf("stale.part still exists: err=%v", err)
		}
	})
}

// Zero-delay startup race guard (#259): real startup trimDir runs concurrently
// with immediate Get bursts, StopAll, and Close without mocking trimDone.
// Under -race, Close must drain both startup trimming and in-flight loads,
// leaving zero stale or orphaned .part files in dir.
func TestStartupTrimConcurrentGetStopAllAndClose(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	h := newHLS(t, fakeMedia)

	for round := range 8 {
		dir := t.TempDir()
		for i := range 4 {
			name := fmt.Sprintf("stale-%d-%d.part", round, i)
			if err := os.WriteFile(filepath.Join(dir, name), []byte("leftover"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		posted := make(chan func(), 128)
		c := New(func(fn func()) {
			select {
			case posted <- fn:
			default:
			}
		}, dir, nil)
		c.http = &http.Client{Timeout: 10 * time.Second}
		c.openFile = func(string) (*ui.VideoPlayer, error) {
			v := &fakeVideo{closed: make(chan struct{})}
			p, err := ui.NewVideoPlayer(v)
			if err != nil {
				_ = v.Close()
				return nil, err
			}
			return p, nil
		}

		// Immediately burst fetches while startup trimDir is still running.
		for _, cover := range []string{"a", "b", "c", "d"} {
			c.Get(h.master(cover), 512)
		}
		if round%2 == 0 {
			c.StopAll()
			c.Get(h.master("e"), 512)
		}
		// Drain any callbacks posted before Close.
		for draining := true; draining; {
			select {
			case fn := <-posted:
				fn()
			default:
				draining = false
			}
		}
		c.Close()
		// Drain any callbacks posted right before Close completed; they must
		// see c.closed == true and become no-ops.
		for draining := true; draining; {
			select {
			case fn := <-posted:
				fn()
			default:
				draining = false
			}
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".part") {
				t.Fatalf("round %d: leftover .part file %s after Close", round, e.Name())
			}
		}
	}
}

// TestMotionReactiveSignalAndPauseResume verifies that motion.Cache notifies
// mounted views via per-master reactive signals without a global Sync, and that
// Pause prevents mounted views from immediately re-opening players while hidden
// until Resume is called.
func TestMotionReactiveSignalAndPauseResume(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	synctest.Test(t, func(t *testing.T) {
		h := newInProcHLS(fakeMedia)
		f := newInProcFakes(t, h)
		m := h.master("reactive")

		var got *ui.VideoPlayer
		runs := 0
		tt := ui.NewTester(func() {
			ui.Effect(func() {
				runs++
				if sig, rel := f.Subscribe(m); sig != nil {
					ui.OnCleanup(rel)
					_ = sig.Get()
				}
				got = f.Get(m, 512)
			})
		}, 16, 16)
		t.Cleanup(tt.Close)
		tt.Frame()
		if got != nil || runs != 1 {
			t.Fatalf("initial mount: got=%v runs=%d, want nil, 1", got, runs)
		}

		// Settle background fetch: per-master signal wakes the Effect automatically.
		f.settle(t)
		tt.Frame()
		if got == nil {
			t.Fatal("Effect did not wake with opened VideoPlayer without manual Sync")
		}
		if runs < 2 {
			t.Errorf("expected reactive wake on load, runs=%d", runs)
		}
		first := got

		// Pause closes player and wakes the Effect to see nil without starting a new load.
		f.Pause()
		tt.Frame()
		if got != nil {
			t.Fatal("after Pause, Effect still sees non-nil player")
		}
		waitClosed(t, f.started()[0], "paused player")
		// Drain any queued prune callback; no new fetch or player open may happen while paused.
		synctest.Wait()
		for draining := true; draining; {
			select {
			case fn := <-f.posted:
				fn()
			default:
				draining = false
			}
		}
		synctest.Wait()
		if len(f.started()) != 1 || h.asked("reactive") != 1 || got != nil {
			t.Fatalf("paused cache started a new fetch: started=%d asked=%d got=%v", len(f.started()), h.asked("reactive"), got)
		}

		// Resume wakes the Effect, which kicks off reload from disk cache.
		f.Resume()
		tt.Frame()
		for got == nil {
			f.settle(t)
			tt.Frame()
		}
		if got == first {
			t.Fatalf("after Resume, expected a fresh player, got=%p first=%p", got, first)
		}
	})
}

// TestMotionMasterSubscriptionsReclaimedAfterUnmount verifies that browsing
// across albums reclaims unsubscribed master signals instead of growing
// c.masters unboundedly until Close.
func TestMotionMasterSubscriptionsReclaimedAfterUnmount(t *testing.T) {
	t.Parallel()
	h, f := newHLS(t, fakeMedia), newFakes(t)

	drain := func() {
		for {
			select {
			case fn := <-f.posted:
				fn()
			default:
				return
			}
		}
	}

	active := ui.NewSignal(h.master("alb-0"))
	tt := ui.NewTester(func() {
		ui.Effect(func() {
			m := active.Get()
			if sig, rel := f.Subscribe(m); sig != nil {
				ui.OnCleanup(rel)
				_ = sig.Get()
			}
			_ = f.Get(m, 512)
		})
	}, 16, 16)
	tt.Frame()

	for i := range 6 {
		m := h.master(fmt.Sprintf("alb-%d", i))
		active.Set(m)
		tt.Frame()
		f.ready(t, m)
		f.clock = f.clock.Add(time.Second)
		drain()
		tt.Frame()
		drain()
	}

	if got := len(f.masters); got != 1 {
		t.Fatalf("len(masters) while viewing 1 cover after browsing 6 = %d, want 1", got)
	}
	if _, ok := f.masters[h.master("alb-5")]; !ok {
		t.Fatal("active cover alb-5 missing from masters index")
	}

	// Unmounting the view releases the final subscriber and prunes masters to 0.
	tt.Close()
	drain()
	if got := len(f.masters); got != 0 {
		t.Fatalf("len(masters) after unmount + prune = %d, want 0", got)
	}
	// Pause/Resume on an idle cache must also keep masters empty.
	f.Pause()
	f.Resume()
	if got := len(f.masters); got != 0 {
		t.Fatalf("len(masters) after Pause/Resume = %d, want 0", got)
	}
}

func TestMotionDiskHitSurvivesOfflineRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	h := newHLS(t, fakeMedia)
	k := key{h.master("offline"), 512}
	fetch := func(k key) (string, error) {
		c := New(func(fn func()) { fn() }, dir, nil)
		defer c.Close()
		c.http = h.Client()
		return c.fetch(t.Context(), k, false)
	}
	first, err := fetch(k)
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	second, err := fetch(k)
	if err != nil || second != first {
		t.Fatalf("offline hit = %q, %v, want %q", second, err, first)
	}
	if _, err := fetch(key{k.master, 1024}); err == nil {
		t.Fatal("another size reused the cached path")
	}
	if err := os.Truncate(first, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := fetch(k); err == nil {
		t.Fatal("accepted a truncated rendition")
	}
}

func TestMotionRepairsTruncatedRendition(t *testing.T) {
	t.Parallel()
	h := newHLS(t, fakeMedia)
	c := New(func(fn func()) { fn() }, t.TempDir(), nil)
	defer c.Close()
	c.http = h.Client()
	k := key{h.master("repair"), 512}
	path, err := c.fetch(t.Context(), k, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.fetch(t.Context(), k, false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, fakeMedia) {
		t.Fatalf("rendition not repaired, bytes = %d, err = %v", len(got), err)
	}
	if _, err := c.fetch(t.Context(), k, false); err != nil || h.asked("repair") != 2 {
		t.Fatalf("repair wasn't cached: %v, reads = %d", err, h.asked("repair"))
	}
}

func TestMotionRejectsDamagedAndLinkedReferences(t *testing.T) {
	t.Parallel()
	c := &Cache{dir: t.TempDir()}
	id := cacheID("rendition")
	path := filepath.Join(c.dir, id+".mp4")
	index := c.indexPath(key{"master", 512})
	if err := os.WriteFile(path, fakeMedia, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, fmt.Appendf(nil, "%s %d\ntrailing", id, len(fakeMedia)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.readIndex(index); err == nil {
		t.Fatal("accepted a reference with trailing data")
	}
	if err := writeIndex(index, path); err != nil {
		t.Fatal(err)
	}
	link := index + ".link"
	if err := os.Symlink(index, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := c.readIndex(link); err == nil {
		t.Fatal("followed a symlink instead of rejecting a non-regular reference")
	}
}

func TestDisklessOpensSingleMP4URLAndMultiPieceData(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	h := newHLS(t, fakeMedia)

	// 1. Single-file fragmented MP4 (standard Apple Music motion cover):
	// diskless mode passes the direct MP4 URL to openURL without fetching bytes.
	var openedURL string
	posted := make(chan func(), 8)
	c := New(func(fn func()) { posted <- fn }, "", nil)
	c.diskless = true
	c.http = h.Client()
	c.openURL = func(raw string) (*ui.VideoPlayer, error) {
		openedURL = raw
		return ui.NewVideoPlayer(&fakeVideo{closed: make(chan struct{})})
	}
	c.openData = func([]byte) (*ui.VideoPlayer, error) {
		t.Fatal("unexpected openData call for single-URL MP4 playlist")
		return nil, nil
	}
	defer c.Close()

	c.Get(h.master("single"), 512)
	fn := <-posted
	fn()
	if openedURL == "" || !strings.HasSuffix(openedURL, "/single.mp4") {
		t.Fatalf("diskless openURL = %q, want .../single.mp4", openedURL)
	}
	h.mu.Lock()
	mp4Hits := h.hits["single.mp4"]
	h.mu.Unlock()
	if mp4Hits != 0 {
		t.Fatalf("single-URL fast path should not download MP4 bytes in Go, got %d requests", mp4Hits)
	}

	// 2. Multi-file media playlist falls back to in-memory concatenation + openData.
	multiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000000,RESOLUTION=512x512,CODECS=\"avc1.64001f\"\nmedia.m3u8\n"))
		case "/media.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:2.0,\nseg1.m4s\n#EXT-X-ENDLIST\n"))
		case "/init.mp4":
			_, _ = w.Write([]byte("INIT"))
		case "/seg1.m4s":
			_, _ = w.Write([]byte("SEG1"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer multiSrv.Close()

	var openedData []byte
	c2 := New(func(fn func()) { posted <- fn }, "", nil)
	c2.diskless = true
	c2.http = multiSrv.Client()
	c2.openURL = func(string) (*ui.VideoPlayer, error) {
		t.Fatal("unexpected openURL call for multi-file playlist")
		return nil, nil
	}
	c2.openData = func(b []byte) (*ui.VideoPlayer, error) {
		openedData = append([]byte(nil), b...)
		return ui.NewVideoPlayer(&fakeVideo{closed: make(chan struct{})})
	}
	defer c2.Close()

	c2.Get(multiSrv.URL+"/master.m3u8", 512)
	fn = <-posted
	fn()
	if string(openedData) != "INITSEG1" {
		t.Fatalf("diskless openData = %q, want INITSEG1", string(openedData))
	}
}
