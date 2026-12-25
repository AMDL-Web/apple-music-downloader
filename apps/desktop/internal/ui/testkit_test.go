package ui

import (
	"flag"
	"image"
	"image/color"
	"image/draw"
	"net/http"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/demo"
)

func skipHeadlessPixelProbe(t testing.TB) {
	t.Helper()
	testkit.RequireGPU(t)
}

// hasTextSequence scopes a repeated value (a number or status) to its label.
func hasTextSequence(tt *ui.Tester, want ...string) bool {
	texts := tt.Texts()
	for i := range texts {
		if len(texts)-i >= len(want) && slices.Equal(texts[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

func testImage(t testing.TB, tt *ui.Tester) *image.RGBA {
	t.Helper()
	return testkit.RenderImage(t, tt)
}

func testPixel(t testing.TB, tt *ui.Tester, x, y int) color.RGBA {
	t.Helper()
	return testkit.RenderPixel(t, tt, x, y)
}

func testRegion(t testing.TB, tt *ui.Tester, rect image.Rectangle) *image.RGBA {
	t.Helper()
	return testkit.RenderRegion(t, tt, rect)
}

// captureFrameForPixelCheck keeps the interaction running without a GPU.
// Read the result only inside a pixel subtest that requires the GPU.
func captureFrameForPixelCheck(t testing.TB, tt *ui.Tester) *image.RGBA {
	t.Helper()
	if os.Getenv(testkit.SkipGPUTestsEnv) == "1" {
		return nil
	}
	img := testImage(t, tt)
	if img.Bounds().Empty() {
		t.Fatal("empty GPU frame")
	}
	return img
}

// captureForPixelCheck records a frame without skipping the surrounding
// interaction on headless CI. Only read the result inside a subtest that
// calls skipHeadlessPixelProbe first. A SubImage's Pix includes later rows
// and stride padding, so pack just the requested rectangle.
func captureForPixelCheck(t *testing.T, tt *ui.Tester, r image.Rectangle) *image.RGBA {
	t.Helper()
	if os.Getenv(testkit.SkipGPUTestsEnv) == "1" {
		return nil
	}
	img := testRegion(t, tt, r)
	if r.Empty() || img.Bounds() != r {
		t.Fatalf("pixel probe requested %v, captured %v", r, img.Bounds())
	}
	dst := image.NewRGBA(r)
	draw.Draw(dst, r, img, r.Min, draw.Src)
	return dst
}

// TestMain caps default parallel UI tests on high-core Linux machines to
// avoid Pango/Cairo text-shaping contention under heavy concurrency (and
// individual parallel UI tests also serialize reactive graph access via
// ui.TakeTurn). Respects an explicit -parallel flag if passed.
func TestMain(m *testing.M) {
	flag.Parse()
	if runtime.GOOS == "linux" && runtime.GOMAXPROCS(0) > 4 {
		explicit := false
		flag.Visit(func(f *flag.Flag) {
			if f.Name == "test.parallel" {
				explicit = true
			}
		})
		if !explicit {
			_ = flag.Set("test.parallel", "4")
		}
	}
	os.Exit(m.Run())
}

// threadApp is an App whose store reads c and, when covers is set, whose
// covers come through it. What they post waits on the test's thread until
// run applies it, in order, as the UI thread would (testkit.Thread), and
// the store's pauses are over at once.
func threadApp(t *testing.T, s mode.Settings, c *client.Client, covers http.RoundTripper) (*App, func(until func() bool)) {
	t.Helper()
	a, th := threadAppOn(t, s, c, covers)
	return a, th.Until
}

// threadAppOn is threadApp returning the thread itself.
func threadAppOn(t *testing.T, s mode.Settings, c *client.Client, covers http.RoundTripper) (*App, *testkit.Thread) {
	t.Helper()
	a, _ := newTestApp(s)
	th := testkit.NewThread(t)
	storePost := func(fn func()) {
		th.Post(func() {
			fn()
			a.SyncStore()
		})
	}
	a.Store = store.New(storePost, nil)
	a.Store.SetAfter(testkit.Soon)
	// The default fetcher is asynchronous too. Sending its completions to
	// newTestApp's inline callback races the UI thread, including on errors.
	if covers == nil {
		a.Art = artwork.New(th.Post)
	} else {
		a.Art = artwork.NewWith(th.Post, covers)
	}
	a.Store.Connect(c)
	t.Cleanup(a.Store.Close)
	return a, th
}

// demoApp is an App on the demo's in-memory backend (threadApp), covers
// included.
func demoApp(t *testing.T) (*App, func(until func() bool)) {
	t.Helper()
	b, c := testkit.Demo(t, time.Now)
	return threadApp(t, remoteSettings(), c, b.Transport())
}

// demoOver is demoApp with routes answered by the test (testkit.Override).
func demoOver(t *testing.T, routes map[string]http.HandlerFunc) (*App, func(until func() bool)) {
	t.Helper()
	rt := testkit.Override(demo.New(time.Now).Transport(), routes)
	return threadApp(t, remoteSettings(), testkit.Client(t, demo.Address, rt), rt)
}

// liveApp is an App on fakeAmdl, on a local listener (threadApp). A flash
// of the backdrop's light counts as one of anything else.
func liveApp(t *testing.T, s mode.Settings) (*App, func(until func() bool)) {
	t.Helper()
	a, th := threadAppOn(t, s, testkit.Serve(t, http.HandlerFunc(fakeAmdl)), nil)
	a.FlatBackdrop = false
	// Let FollowFeed reach Live before the test takes frames, so the sidebar's
	// connection status cannot flip mid-assertion.
	th.Until(func() bool { return a.Store.Conn.Phase == client.Live })
	// The flicker tests look at the frames between a request and its
	// answer, so run stops at the first state where its condition holds.
	return a, th.UntilExact
}
