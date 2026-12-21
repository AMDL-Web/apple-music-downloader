package ui

import (
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

// skipHeadlessPixelProbe skips CPU software-raster pixel probes on headless CI
// runners without a hardware GPU (AMDL_SKIP_UI_PIXEL_PROBES=1). Local runs
// (`go test`, `make verify`, `make verify-changed`) execute every probe.
func skipHeadlessPixelProbe(t testing.TB) {
	t.Helper()
	if os.Getenv("AMDL_SKIP_UI_PIXEL_PROBES") == "1" {
		t.Skip("CPU software-raster pixel probe skipped in headless CI (AMDL_SKIP_UI_PIXEL_PROBES=1); run locally via make verify")
	}
}

func testImage(t testing.TB, tt *ui.Tester) *image.RGBA {
	t.Helper()
	skipHeadlessPixelProbe(t)
	return tt.Image()
}

func testPixel(t testing.TB, tt *ui.Tester, x, y int) color.RGBA {
	t.Helper()
	skipHeadlessPixelProbe(t)
	img := testRegion(t, tt, image.Rect(x-8, y-8, x+8, y+8))
	if !image.Pt(x, y).In(img.Bounds()) {
		t.Fatalf("probe (%d,%d) outside the frame", x, y)
	}
	return img.RGBAAt(x, y)
}

// testRegion keeps window pixel coordinates. Check a new probe against
// the full render of the same frame with AMDL_VERIFY_UI_REGIONS=1.
func testRegion(t testing.TB, tt *ui.Tester, rect image.Rectangle) *image.RGBA {
	t.Helper()
	skipHeadlessPixelProbe(t)
	got := tt.ImageRegion(rect)
	if os.Getenv("AMDL_VERIFY_UI_REGIONS") == "1" {
		full := tt.Image()
		want := rect.Intersect(full.Bounds())
		if got.Bounds() != want {
			t.Fatalf("region bounds %v, want %v", got.Bounds(), want)
		}
		for p := want.Min; p.Y < want.Max.Y; p.Y++ {
			for p.X = want.Min.X; p.X < want.Max.X; p.X++ {
				if a, b := got.RGBAAt(p.X, p.Y), full.RGBAAt(p.X, p.Y); a != b {
					t.Fatalf("region at %v: %v, full frame: %v", p, a, b)
				}
			}
		}
	}
	return got
}

// TestPixelProbesRouteThroughGate ensures every CPU software-raster probe in
// apps/desktop/internal/ui calls testImage/testRegion/testPixel rather than
// invoking tt.Image() or tt.ImageRegion() directly, so headless CI gating
// stays complete as new UI regression tests are added.
func TestPixelProbesRouteThroughGate(t *testing.T) {
	t.Parallel()
	entries, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range entries {
		if name == "testkit_test.go" {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if (sel.Sel.Name == "Image" && len(call.Args) == 0) || sel.Sel.Name == "ImageRegion" {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d: call testImage/testRegion/testPixel instead of direct .%s()",
					strings.TrimPrefix(pos.Filename, "./"), pos.Line, sel.Sel.Name)
			}
			return true
		})
	}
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
	if covers != nil {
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
