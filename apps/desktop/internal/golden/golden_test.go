// Package golden compares the desktop app's main screens, over the demo's
// backend, with the stills in testdata: a change to how a screen looks
// shows up as a failing still, and `go test -update` takes the new look.
//
// It is a package of its own because it pins the fonts: the stills are
// drawn in the app's own JetBrains Mono alone (fontconfig with no other
// font), so that they are the same on every Linux machine whatever fonts it
// has installed, and that must be set before the first text is laid out.
package golden

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/cliinstall"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/internal/shareext"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/client"
	"amdl/internal/fontpack"
)

var update = flag.Bool("update", false, "write the stills the screens draw now to testdata")

func TestMain(m *testing.M) {
	flag.Parse()
	conf := ""
	if runtime.GOOS == "linux" {
		var err error
		if conf, err = pinFonts(); err != nil {
			fmt.Fprintln(os.Stderr, "golden:", err)
			os.Exit(1)
		}
		os.Setenv("FONTCONFIG_FILE", conf)
	}
	// The clock the stills show is UTC's, wherever they are drawn.
	time.Local = time.UTC
	code := m.Run()
	if conf != "" {
		os.RemoveAll(filepath.Dir(conf))
	}
	os.Exit(code)
}

// pinFonts writes a fontconfig configuration whose only fonts are the
// app's own, every family falling back to them.
func pinFonts() (string, error) {
	fonts, err := filepath.Abs("../ui/fonts")
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "golden-fonts")
	if err != nil {
		return "", err
	}
	conf := filepath.Join(dir, "fonts.conf")
	err = os.WriteFile(conf, []byte(`<?xml version="1.0"?>
<!DOCTYPE fontconfig SYSTEM "fonts.dtd">
<fontconfig>
  <dir>`+fonts+`</dir>
  <cachedir>`+dir+`</cachedir>
  <alias binding="strong"><family>sans-serif</family><prefer><family>JetBrains Mono</family></prefer></alias>
  <alias binding="strong"><family>system-ui</family><prefer><family>JetBrains Mono</family></prefer></alias>
  <alias binding="strong"><family>monospace</family><prefer><family>JetBrains Mono</family></prefer></alias>
</fontconfig>
`), 0o600)
	return conf, err
}

// The demo's clock stands still at this moment, so that every "ago" and
// every running job's progress is the same in each run.
var demoNow = time.Date(2026, 11, 7, 18, 30, 0, 0, time.UTC)

// screens are the stills: each main screen once, in both themes.
var screens = []struct {
	name string
	open func(a *appui.App)
}{
	{"home", func(a *appui.App) { a.Go(appui.ScreenHome) }},
	{"queue", func(a *appui.App) { a.Go(appui.ScreenQueue) }},
	{"library", func(a *appui.App) { a.Go(appui.ScreenLibrary) }},
	{"settings", func(a *appui.App) { a.GoSettings("quality") }},
	{"album", func(a *appui.App) {
		a.OpenAlbum(client.SearchHit{Type: "album", ID: "920001", Name: "Glass Weather", URL: "https://music.apple.com/us/album/glass-weather/920001"})
	}},
}

func skipHeadlessGolden(t testing.TB) {
	t.Helper()
	testkit.RequireGPU(t)
}

func TestMainScreensLookAsTheirStills(t *testing.T) {
	skipHeadlessGolden(t)
	if runtime.GOOS != "linux" {
		t.Skip("the stills are drawn by Linux's text stack")
	}
	warmUp(t)
	for _, sc := range screens {
		for _, theme := range []string{"light", "dark"} {
			t.Run(sc.name+"-"+theme, func(t *testing.T) {
				var img *image.RGBA
				synctest.Test(t, func(t *testing.T) { img = draw(t, theme, sc.open) })
				compare(t, filepath.Join("testdata", sc.name+"-"+theme+".png"), img)
			})
		}
	}
}

// TestLiveThemeSwitchMatchesGoldenStills verifies that mounting every main
// screen in one appearance and switching live to the opposite appearance
// (Dark -> Light and Light -> Dark) without tearing down the root tree produces
// pixels identical to mounting directly in the target appearance.
func TestLiveThemeSwitchMatchesGoldenStills(t *testing.T) {
	skipHeadlessGolden(t)
	if runtime.GOOS != "linux" {
		t.Skip("the stills are drawn by Linux's text stack")
	}
	warmUp(t)
	for _, sc := range screens {
		for _, tc := range []struct{ from, to string }{
			{"dark", "light"},
			{"light", "dark"},
		} {
			t.Run(sc.name+"-"+tc.from+"-to-"+tc.to, func(t *testing.T) {
				var img *image.RGBA
				var made int
				synctest.Test(t, func(t *testing.T) {
					img, made = drawLiveSwitch(t, tc.from, tc.to, true, sc.open)
				})
				if made != 0 {
					t.Errorf("live theme switch %s -> %s rebuilt %d nodes (want 0)", tc.from, tc.to, made)
				}
				compare(t, filepath.Join("testdata", sc.name+"-"+tc.to+".png"), img)
			})
		}
	}
}

// TestLiveThemeSwitchWithGlowBackdropMatchesFreshMount exercises the real Kage
// glow backdrop shader (FlatBackdrop=false) across a live Dark <-> Light switch
// on Queue and compares pixels against a fresh mount in the target theme.
func TestLiveThemeSwitchWithGlowBackdropMatchesFreshMount(t *testing.T) {
	skipHeadlessGolden(t)
	if runtime.GOOS != "linux" {
		t.Skip("the stills are drawn by Linux's text stack")
	}
	warmUp(t)
	openQueue := func(a *appui.App) { a.Go(appui.ScreenQueue) }
	// Each direction renders its initial theme (exercising the real shader
	// before switching) and then switches live to the opposite theme, so the
	// two directions symmetrically provide each other's fresh-mount reference
	// without rasterising redundant Kage frames under GOMAXPROCS(1).
	var freshDark, switchedLight, freshLight, switchedDark *image.RGBA
	var madeLight, madeDark int
	synctest.Test(t, func(t *testing.T) {
		freshDark, switchedLight, madeLight = drawGlowLiveSwitch(t, "dark", "light", openQueue)
	})
	synctest.Test(t, func(t *testing.T) {
		freshLight, switchedDark, madeDark = drawGlowLiveSwitch(t, "light", "dark", openQueue)
	})
	t.Run("queue-glow-dark-to-light", func(t *testing.T) {
		if madeLight != 0 {
			t.Errorf("queue glow live theme switch dark -> light rebuilt %d nodes (want 0)", madeLight)
		}
		compareImages(t, "queue-glow-dark-to-light", freshLight, switchedLight)
	})
	t.Run("queue-glow-light-to-dark", func(t *testing.T) {
		if madeDark != 0 {
			t.Errorf("queue glow live theme switch light -> dark rebuilt %d nodes (want 0)", madeDark)
		}
		compareImages(t, "queue-glow-light-to-dark", freshDark, switchedDark)
	})
}

// TestFastPathScreensMatchGoldenStills drives all main screens exclusively
// through the production Store -> SyncStore() and artwork.Hold -> postNoSync
// fast paths (never calling a.Sync() inside the settle loop) and verifies
// pixel-for-pixel identity with testdata stills.
func TestFastPathScreensMatchGoldenStills(t *testing.T) {
	skipHeadlessGolden(t)
	if runtime.GOOS != "linux" {
		t.Skip("the stills are drawn by Linux's text stack")
	}
	warmUp(t)
	for _, sc := range screens {
		for _, theme := range []string{"light", "dark"} {
			t.Run(sc.name+"-"+theme, func(t *testing.T) {
				var img *image.RGBA
				synctest.Test(t, func(t *testing.T) {
					a, th, tt := newGoldenAppFastPath(t, theme, true, sc.open)
					img = settleFastPath(t, a, th, tt)
				})
				compare(t, filepath.Join("testdata", sc.name+"-"+theme+".png"), img)
			})
		}
	}
}

// TestLiveThemeSwitchPanelAndSetupPrismGlow verifies bidirectional Dark <->
// Light zero-teardown live theme switching on both the Tray Panel (340×460)
// and the Setup screen with the real prismGlow shader (FlatBackdrop=false).
func TestLiveThemeSwitchPanelAndSetupPrismGlow(t *testing.T) {
	skipHeadlessGolden(t)
	if runtime.GOOS != "linux" {
		t.Skip("the stills are drawn by Linux's text stack")
	}
	warmUp(t)
	for _, tc := range []struct{ from, to string }{
		{"dark", "light"},
		{"light", "dark"},
	} {
		t.Run("panel-"+tc.from+"-to-"+tc.to, func(t *testing.T) {
			var switched, fresh *image.RGBA
			var made int
			synctest.Test(t, func(t *testing.T) {
				switched, made = drawPanelLiveSwitch(t, tc.from, tc.to)
			})
			if made != 0 {
				t.Errorf("panel live theme switch %s -> %s rebuilt %d nodes (want 0)", tc.from, tc.to, made)
			}
			synctest.Test(t, func(t *testing.T) {
				fresh = drawPanel(t, tc.to)
			})
			compareImages(t, "panel-"+tc.from+"-to-"+tc.to, fresh, switched)
		})
	}
	openSetup := func(a *appui.App) { a.Go(appui.ScreenSetup) }
	var freshDark, switchedLight, freshLight, switchedDark *image.RGBA
	var madeLight, madeDark int
	synctest.Test(t, func(t *testing.T) {
		freshDark, switchedLight, madeLight = drawGlowLiveSwitch(t, "dark", "light", openSetup)
	})
	synctest.Test(t, func(t *testing.T) {
		freshLight, switchedDark, madeDark = drawGlowLiveSwitch(t, "light", "dark", openSetup)
	})
	t.Run("setup-prism-dark-to-light", func(t *testing.T) {
		if madeLight != 0 {
			t.Errorf("setup prism live theme switch dark -> light rebuilt %d nodes (want 0)", madeLight)
		}
		compareImages(t, "setup-prism-dark-to-light", freshLight, switchedLight)
	})
	t.Run("setup-prism-light-to-dark", func(t *testing.T) {
		if madeDark != 0 {
			t.Errorf("setup prism live theme switch light -> dark rebuilt %d nodes (want 0)", madeDark)
		}
		compareImages(t, "setup-prism-light-to-dark", freshDark, switchedDark)
	})
}

// TestInactiveWindowKeepsAMDLAccent verifies that losing window focus (as when
// opening the tray panel) does not grey out AMDL's adaptive LightDark Accent
// tokens with MyGo's InactiveAccent (#71717a) across Settings and Queue.
func TestInactiveWindowKeepsAMDLAccent(t *testing.T) {
	skipHeadlessGolden(t)
	if runtime.GOOS != "linux" {
		t.Skip("the stills are drawn by Linux's text stack")
	}
	warmUp(t)
	cases := []struct {
		name string
		open func(a *appui.App)
	}{
		{"settings", func(a *appui.App) { a.GoSettings("quality") }},
		{"queue", func(a *appui.App) { a.Go(appui.ScreenQueue) }},
	}
	for _, sc := range cases {
		for _, theme := range []string{"dark", "light"} {
			t.Run(sc.name+"-"+theme, func(t *testing.T) {
				var activeImg, inactiveImg *image.RGBA
				synctest.Test(t, func(t *testing.T) {
					activeImg, inactiveImg = drawActiveAndInactive(t, theme, sc.open)
				})
				compareImages(t, "inactive-"+sc.name+"-"+theme, activeImg, inactiveImg)
			})
		}
	}
}

// warmUp draws a frame outside any bubble, so that the text system,
// which lives as long as the program, starts outside the bubbles draw runs
// in. The rasteriser's helpers live as long too, and would share a frame's
// work between goroutines in and out of a bubble: on one core it draws
// alone.
func warmUp(t testing.TB) {
	t.Helper()
	tt := ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Hex("#ffffff"))).Children(func() { ui.Text("warm") })
	}, 1024, 640)
	defer tt.Close()
	tt.SetScale(1)
	tt.Frame()
	_ = testkit.RenderImage(t, tt)
}

// draw opens a screen of the app over the demo's backend in a 1024×640
// window at scale 1 and returns its frame once it settled: once a frame
// sent nothing that was not answered and changed nothing. It runs in a
// synctest bubble, whose Wait is when every answer and cover that frame
// asked for has come back.
func draw(t *testing.T, theme string, open func(a *appui.App)) *image.RGBA {
	return drawOpts(t, theme, true, open)
}

func settleGolden(t *testing.T, a *appui.App, th *testkit.Thread, tt *ui.Tester) *image.RGBA {
	t.Helper()
	var last []byte
	for range 60 {
		tt.Frame()
		synctest.Wait()
		th.Drain()
		a.Sync()
		tt.Advance(100 * time.Millisecond)
		img := testkit.RenderImage(t, tt)
		if last != nil && bytes.Equal(last, img.Pix) {
			return img
		}
		last = bytes.Clone(img.Pix)
	}
	t.Fatal("the screen never settled")
	return nil
}

func newGoldenApp(t *testing.T, theme string, flatBackdrop bool, open func(a *appui.App)) (*appui.App, *testkit.Thread, *ui.Tester) {
	t.Helper()
	now := func() time.Time { return demoNow }
	b, c := testkit.Demo(t, now)
	th := testkit.NewThread(t)
	s := mode.DefaultSettings()
	s.Mode, s.RemoteURL = mode.Remote, "http://nas:18570"
	st := store.New(th.Post, nil)
	st.SetAfter(testkit.Soon)
	st.SetClock(now)
	a := &appui.App{Store: st, Art: artwork.NewWith(th.Post, b.Transport()).WithClock(now), Settings: s, Act: actions{}, Theme: theme,
		Setup: setup.New(th.Post, setup.Deps{}), NoMotion: true, FlatBackdrop: flatBackdrop}
	st.Connect(c)
	t.Cleanup(st.Close)
	th.Until(func() bool { return st.Loaded })
	tt := ui.NewTester(a.View, 1024, 640)
	t.Cleanup(tt.Close)
	tt.SetScale(1)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.SetDark(theme == "dark")
	open(a)
	return a, th, tt
}

func settleFastPath(t *testing.T, _ *appui.App, th *testkit.Thread, tt *ui.Tester) *image.RGBA {
	t.Helper()
	var last []byte
	for range 60 {
		tt.Frame()
		synctest.Wait()
		th.Drain()
		// Never call a.Sync() here: settlement must rely solely on Store's
		// SyncStore() and artwork.Hold's postNoSync reactive signals.
		tt.Advance(100 * time.Millisecond)
		img := testkit.RenderImage(t, tt)
		if last != nil && bytes.Equal(last, img.Pix) {
			return img
		}
		last = bytes.Clone(img.Pix)
	}
	t.Fatal("fast-path screen never settled without a.Sync()")
	return nil
}

func newGoldenAppFastPath(t *testing.T, theme string, flatBackdrop bool, open func(a *appui.App)) (*appui.App, *testkit.Thread, *ui.Tester) {
	t.Helper()
	now := func() time.Time { return demoNow }
	b, c := testkit.Demo(t, now)
	th := testkit.NewThread(t)
	s := mode.DefaultSettings()
	s.Mode, s.RemoteURL = mode.Remote, "http://nas:18570"
	var a *appui.App
	storePost := func(fn func()) {
		th.Post(func() {
			fn()
			if a != nil {
				a.SyncStore()
			}
		})
	}
	st := store.New(storePost, nil)
	st.SetAfter(testkit.Soon)
	st.SetClock(now)
	a = &appui.App{Store: st, Art: artwork.NewWith(th.Post, b.Transport()).WithClock(now), Settings: s, Act: actions{}, Theme: theme,
		Setup: setup.New(th.Post, setup.Deps{}), NoMotion: true, FlatBackdrop: flatBackdrop}
	st.Connect(c)
	t.Cleanup(st.Close)
	th.Until(func() bool { return st.Loaded })
	tt := ui.NewTester(a.View, 1024, 640)
	t.Cleanup(tt.Close)
	tt.SetScale(1)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.SetDark(theme == "dark")
	open(a)
	return a, th, tt
}

func newGoldenPanelApp(t *testing.T, theme string) (*appui.App, *testkit.Thread, *ui.Tester) {
	t.Helper()
	now := func() time.Time { return demoNow }
	b, c := testkit.Demo(t, now)
	th := testkit.NewThread(t)
	s := mode.DefaultSettings()
	s.Mode, s.RemoteURL = mode.Remote, "http://nas:18570"
	var a *appui.App
	storePost := func(fn func()) {
		th.Post(func() {
			fn()
			if a != nil {
				a.SyncStore()
			}
		})
	}
	st := store.New(storePost, nil)
	st.SetAfter(testkit.Soon)
	st.SetClock(now)
	a = &appui.App{Store: st, Art: artwork.NewWith(th.Post, b.Transport()).WithClock(now), Settings: s, Act: actions{}, Theme: theme,
		Setup: setup.New(th.Post, setup.Deps{}), NoMotion: true, FlatBackdrop: true}
	st.Connect(c)
	t.Cleanup(st.Close)
	th.Until(func() bool { return st.Loaded })
	tt := ui.NewTester(a.Panel, appui.PanelWidth, 460)
	t.Cleanup(tt.Close)
	tt.SetScale(1)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.SetDark(theme == "dark")
	return a, th, tt
}

func drawPanel(t *testing.T, theme string) *image.RGBA {
	t.Helper()
	a, th, tt := newGoldenPanelApp(t, theme)
	return settleFastPath(t, a, th, tt)
}

func drawPanelLiveSwitch(t *testing.T, from, to string) (*image.RGBA, int) {
	t.Helper()
	a, th, tt := newGoldenPanelApp(t, from)
	_ = settleFastPath(t, a, th, tt)
	before := tt.Stats()
	a.Theme = to
	a.Sync()
	tt.SetDark(to == "dark")
	img := settleFastPath(t, a, th, tt)
	return img, tt.Stats().Made - before.Made
}

func drawOpts(t *testing.T, theme string, flatBackdrop bool, open func(a *appui.App)) *image.RGBA {
	t.Helper()
	a, th, tt := newGoldenApp(t, theme, flatBackdrop, open)
	return settleGolden(t, a, th, tt)
}

func drawLiveSwitch(t *testing.T, from, to string, flatBackdrop bool, open func(a *appui.App)) (*image.RGBA, int) {
	t.Helper()
	a, th, tt := newGoldenApp(t, from, flatBackdrop, open)
	_ = settleGolden(t, a, th, tt)
	before := tt.Stats()
	a.Theme = to
	a.Sync()
	tt.SetDark(to == "dark")
	img := settleGolden(t, a, th, tt)
	return img, tt.Stats().Made - before.Made
}

// settleFrames advances async Store/Artwork/layout state without software-
// rasterising intermediate Kage shader frames.
func settleFrames(a *appui.App, th *testkit.Thread, tt *ui.Tester, n int) {
	for range n {
		tt.Frame()
		synctest.Wait()
		th.Drain()
		a.Sync()
		tt.Advance(100 * time.Millisecond)
	}
}

// drawGlowLiveSwitch mounts `from` with FlatBackdrop=false, captures its
// settled fresh-mount image (forcing the real Kage shader to render before
// switching), switches live to `to` without rebuilding nodes, and captures the
// switched image.
func drawGlowLiveSwitch(t *testing.T, from, to string, open func(a *appui.App)) (freshFrom, switchedTo *image.RGBA, made int) {
	t.Helper()
	a, th, tt := newGoldenApp(t, from, false, open)
	settleFrames(a, th, tt, 4)
	freshImg := testkit.RenderImage(t, tt)
	freshFrom = image.NewRGBA(freshImg.Bounds())
	copy(freshFrom.Pix, freshImg.Pix)

	before := tt.Stats()
	a.Theme = to
	a.Sync()
	tt.SetDark(to == "dark")
	settleFrames(a, th, tt, 4)
	switchedImg := testkit.RenderImage(t, tt)
	switchedTo = image.NewRGBA(switchedImg.Bounds())
	copy(switchedTo.Pix, switchedImg.Pix)
	return freshFrom, switchedTo, tt.Stats().Made - before.Made
}

func drawActiveAndInactive(t *testing.T, theme string, open func(a *appui.App)) (*image.RGBA, *image.RGBA) {
	t.Helper()
	a, th, tt := newGoldenApp(t, theme, true, open)
	activeImg := settleGolden(t, a, th, tt)
	activeCopy := image.NewRGBA(activeImg.Bounds())
	copy(activeCopy.Pix, activeImg.Pix)
	tt.SetWindowActive(false)
	inactiveImg := settleGolden(t, a, th, tt)
	return activeCopy, inactiveImg
}

func compareImages(t *testing.T, label string, want, got *image.RGBA) {
	t.Helper()
	if want.Bounds() != got.Bounds() {
		t.Fatalf("%s bounds differ: want=%v got=%v", label, want.Bounds(), got.Bounds())
	}
	n := 0
	for y := got.Bounds().Min.Y; y < got.Bounds().Max.Y; y++ {
		for x := got.Bounds().Min.X; x < got.Bounds().Max.X; x++ {
			o := got.PixOffset(x, y)
			if absInt(int(want.Pix[o])-int(got.Pix[o])) > channelSlack ||
				absInt(int(want.Pix[o+1])-int(got.Pix[o+1])) > channelSlack ||
				absInt(int(want.Pix[o+2])-int(got.Pix[o+2])) > channelSlack {
				n++
			}
		}
	}
	total := got.Bounds().Dx() * got.Bounds().Dy()
	if float64(n) > pixelSlack*float64(total) {
		t.Errorf("%s: %d of %d pixels differ by more than %d levels", label, n, total, channelSlack)
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// compare fails the test when img differs from the still at path: a pixel
// differs when a channel is off by more than channelSlack levels, and the
// still fails when more than pixelSlack of its pixels differ. It writes
// the frame and a map of the pixels that differ beside the test's output.
func compare(t *testing.T, path string, img *image.RGBA) {
	t.Helper()
	if *update {
		writePNG(t, path, img)
		return
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no still %s: run go test -update", path)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	want, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if want.Bounds() != img.Bounds() {
		t.Fatalf("%s is %v, the screen %v", path, want.Bounds(), img.Bounds())
	}
	diff := image.NewRGBA(img.Bounds())
	n := 0
	for y := img.Bounds().Min.Y; y < img.Bounds().Max.Y; y++ {
		for x := img.Bounds().Min.X; x < img.Bounds().Max.X; x++ {
			r, g, b, _ := want.At(x, y).RGBA()
			o := img.PixOffset(x, y)
			if off(r, img.Pix[o]) > channelSlack || off(g, img.Pix[o+1]) > channelSlack || off(b, img.Pix[o+2]) > channelSlack {
				n++
				d := diff.PixOffset(x, y)
				diff.Pix[d], diff.Pix[d+3] = 255, 255
			}
		}
	}
	total := img.Bounds().Dx() * img.Bounds().Dy()
	if float64(n) > pixelSlack*float64(total) {
		// Kept after the test, to be looked at.
		dir, err := os.MkdirTemp("", "golden-"+strings.TrimSuffix(filepath.Base(path), ".png")+"-")
		if err != nil {
			t.Fatal(err)
		}
		writePNG(t, filepath.Join(dir, "got.png"), img)
		writePNG(t, filepath.Join(dir, "diff.png"), diff)
		t.Errorf("%d of %d pixels differ from %s by more than %d levels; the frame and the pixels that differ are in %s (go test -update takes the new look)",
			n, total, path, channelSlack, dir)
	}
}

// The slack of compare: antialiasing differs by a level or two between
// FreeType and cairo versions, and a glyph's edge by a few pixels.
const (
	channelSlack = 8
	pixelSlack   = 0.002
)

func off(want16 uint32, got uint8) int {
	d := int(want16>>8) - int(got)
	if d < 0 {
		return -d
	}
	return d
}

func writePNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// actions is the app's platform side, doing nothing.
type actions struct{}

func (actions) ApplySettings(mode.Settings)                                         {}
func (actions) TestServer(string, func([]mode.Check))                               {}
func (actions) TestWrapper(string, func([]mode.Check))                              {}
func (actions) Reveal(string)                                                       {}
func (actions) CopyText(string)                                                     {}
func (actions) ClipboardText() string                                               { return "" }
func (actions) ChooseFolder(string, func(string))                                   {}
func (actions) ExportDiagnostics(func(string, string))                              {}
func (actions) ShowWindow()                                                         {}
func (actions) FitPanel(float32)                                                    {}
func (actions) Starting() bool                                                      { return false }
func (actions) StartErr() string                                                    { return "" }
func (actions) Shared() string                                                      { return "" }
func (actions) Reconnect()                                                          {}
func (actions) ChooseFile(string, func(string))                                     {}
func (actions) OpenURL(string)                                                      {}
func (actions) ChosenLocale() string                                                { return "" }
func (actions) SetLocale(string)                                                    {}
func (actions) ClearLegacyWrapper(func(string))                                     {}
func (actions) RedeemWrapperTicket(string, string, func(appui.WrapperRedeemResult)) {}
func (actions) SkipLegacyWrapper()                                                  {}

func (actions) ExportRuleJSON(string, string, func(bool, error))                   {}
func (actions) ExportPortableConfig(func(string, string))                          {}
func (actions) ImportPortableConfig(func(client.ConfigImportResult, bool, string)) {}
func (actions) CanManageLocalCredentials() bool                                    { return false }
func (actions) ExportAccountBundle(string, string, func(string, string))           {}
func (actions) ImportAccountBundle(func(appui.AccountImportResult))                {}
func (actions) ImportWrapperDir(func(appui.AccountImportResult))                   {}
func (actions) ResetLockedAccount(string, func(string))                            {}
func (actions) CLIStatus() cliinstall.Status {
	return cliinstall.Status{State: cliinstall.StateNotInstalled}
}
func (actions) InstallCLI(bool, func(cliinstall.Status, string)) {}
func (actions) UninstallCLI(func(cliinstall.Status, string))     {}
func (actions) ShareExtensionStatus() shareext.Status {
	return shareext.Status{State: shareext.StateUnavailable}
}
func (actions) SetShareExtensionEnabled(bool, func(shareext.Status, string)) {}
func (actions) OpenShareExtensionSettings()                                  {}
func (actions) FontPackStatus() fontpack.Status {
	return fontpack.Status{State: fontpack.StateUnavailable}
}
func (actions) InstallFontPack()     {}
func (actions) UninstallFontPack()   {}
func (actions) PlexFontsReady() bool { return false }
