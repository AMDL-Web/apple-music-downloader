//go:build !js && !race

package ui

import (
	"bytes"
	"image"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
)

// Fixed clock so two in-process renders compared for pixel parity always
// display identical relative timestamps and job progress.
var pixelParityNow = time.Date(2026, 11, 7, 18, 30, 0, 0, time.UTC)

var pixelParityScreens = []struct {
	name string
	open func(a *App)
}{
	{"home", func(a *App) { a.Go(ScreenHome) }},
	{"queue", func(a *App) { a.Go(ScreenQueue) }},
	{"library", func(a *App) { a.Go(ScreenLibrary) }},
	{"settings", func(a *App) { a.GoSettings("quality") }},
	{"album", func(a *App) {
		a.OpenAlbum(client.SearchHit{Type: "album", ID: "920001", Name: "Glass Weather", URL: "https://music.apple.com/us/album/glass-weather/920001"})
	}},
}

// TestLiveThemeSwitchPixelParity verifies that mounting every main screen in
// one appearance and switching live to the opposite appearance (Dark <-> Light)
// without tearing down the root tree produces pixels identical to mounting
// directly in the target appearance.
func TestLiveThemeSwitchPixelParity(t *testing.T) {
	t.Parallel()
	skipHeadlessPixelProbe(t)
	ui.TakeTurn(t)
	warmUpPixelParity(t)
	for _, sc := range pixelParityScreens {
		t.Run(sc.name, func(t *testing.T) {
			var freshDark, switchedLight, freshLight, switchedDark *image.RGBA
			var madeLight, madeDark int
			synctest.Test(t, func(t *testing.T) {
				freshDark, switchedLight, madeLight = drawLiveSwitchParity(t, "dark", "light", true, sc.open)
			})
			synctest.Test(t, func(t *testing.T) {
				freshLight, switchedDark, madeDark = drawLiveSwitchParity(t, "light", "dark", true, sc.open)
			})
			t.Run("dark-to-light", func(t *testing.T) {
				if madeLight != 0 {
					t.Errorf("live theme switch dark -> light rebuilt %d nodes (want 0)", madeLight)
				}
				comparePixelParityImages(t, sc.name+"-dark-to-light", freshLight, switchedLight)
			})
			t.Run("light-to-dark", func(t *testing.T) {
				if madeDark != 0 {
					t.Errorf("live theme switch light -> dark rebuilt %d nodes (want 0)", madeDark)
				}
				comparePixelParityImages(t, sc.name+"-light-to-dark", freshDark, switchedDark)
			})
		})
	}
}

// TestLiveThemeSwitchWithGlowBackdropMatchesFreshMount exercises the real Kage
// glow backdrop shader (FlatBackdrop=false) across a live Dark <-> Light switch
// on Queue and compares pixels against a fresh mount in the target theme.
func TestLiveThemeSwitchWithGlowBackdropMatchesFreshMount(t *testing.T) {
	t.Parallel()
	skipHeadlessPixelProbe(t)
	ui.TakeTurn(t)
	warmUpPixelParity(t)
	openQueue := func(a *App) { a.Go(ScreenQueue) }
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
		comparePixelParityImages(t, "queue-glow-dark-to-light", freshLight, switchedLight)
	})
	t.Run("queue-glow-light-to-dark", func(t *testing.T) {
		if madeDark != 0 {
			t.Errorf("queue glow live theme switch light -> dark rebuilt %d nodes (want 0)", madeDark)
		}
		comparePixelParityImages(t, "queue-glow-light-to-dark", freshDark, switchedDark)
	})
}

// TestFastPathScreensPixelParity drives all main screens exclusively through
// the production Store -> SyncStore() and artwork.Hold -> postNoSync fast paths
// (never calling a.Sync() inside the settle loop) and verifies pixel-for-pixel
// parity with full a.Sync() settlement.
func TestFastPathScreensPixelParity(t *testing.T) {
	t.Parallel()
	skipHeadlessPixelProbe(t)
	ui.TakeTurn(t)
	warmUpPixelParity(t)
	for _, sc := range pixelParityScreens {
		for _, theme := range []string{"light", "dark"} {
			t.Run(sc.name+"-"+theme, func(t *testing.T) {
				var fullSyncImg, fastPathImg *image.RGBA
				synctest.Test(t, func(t *testing.T) {
					a, th, tt := newPixelParityApp(t, theme, true, sc.open)
					fullSyncImg = cloneRGBA(settlePixelParity(t, a, th, tt))
				})
				synctest.Test(t, func(t *testing.T) {
					_, th, tt := newPixelParityAppFastPath(t, theme, true, sc.open)
					fastPathImg = cloneRGBA(settlePixelParityFastPath(t, th, tt))
				})
				comparePixelParityImages(t, "fastpath-"+sc.name+"-"+theme, fullSyncImg, fastPathImg)
			})
		}
	}
}

// TestLiveThemeSwitchPanelAndSetupPrismGlow verifies bidirectional Dark <->
// Light zero-teardown live theme switching on both the Tray Panel (340×460)
// and the Setup screen with the real prismGlow shader (FlatBackdrop=false).
func TestLiveThemeSwitchPanelAndSetupPrismGlow(t *testing.T) {
	t.Parallel()
	skipHeadlessPixelProbe(t)
	ui.TakeTurn(t)
	warmUpPixelParity(t)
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
				fresh = drawPanelParity(t, tc.to)
			})
			comparePixelParityImages(t, "panel-"+tc.from+"-to-"+tc.to, fresh, switched)
		})
	}
	openSetup := func(a *App) { a.Go(ScreenSetup) }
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
		comparePixelParityImages(t, "setup-prism-dark-to-light", freshLight, switchedLight)
	})
	t.Run("setup-prism-light-to-dark", func(t *testing.T) {
		if madeDark != 0 {
			t.Errorf("setup prism live theme switch light -> dark rebuilt %d nodes (want 0)", madeDark)
		}
		comparePixelParityImages(t, "setup-prism-light-to-dark", freshDark, switchedDark)
	})
}

// TestInactiveWindowKeepsAMDLAccent verifies that losing window focus (as when
// opening the tray panel) does not grey out AMDL's adaptive LightDark Accent
// tokens with MyGo's InactiveAccent (#71717a) across Settings and Queue.
func TestInactiveWindowKeepsAMDLAccent(t *testing.T) {
	t.Parallel()
	skipHeadlessPixelProbe(t)
	ui.TakeTurn(t)
	warmUpPixelParity(t)
	cases := []struct {
		name string
		open func(a *App)
	}{
		{"settings", func(a *App) { a.GoSettings("quality") }},
		{"queue", func(a *App) { a.Go(ScreenQueue) }},
	}
	for _, sc := range cases {
		for _, theme := range []string{"dark", "light"} {
			t.Run(sc.name+"-"+theme, func(t *testing.T) {
				var activeImg, inactiveImg *image.RGBA
				synctest.Test(t, func(t *testing.T) {
					activeImg, inactiveImg = drawActiveAndInactive(t, theme, sc.open)
				})
				comparePixelParityImages(t, "inactive-"+sc.name+"-"+theme, activeImg, inactiveImg)
			})
		}
	}
}

// warmUpPixelParity draws a frame outside any synctest bubble so long-lived
// text/render helpers initialize outside the bubble.
func warmUpPixelParity(t testing.TB) {
	t.Helper()
	tt := ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Hex("#ffffff"))).Children(func() { ui.Text("warm") })
	}, 1024, 640)
	defer tt.Close()
	tt.SetScale(1)
	tt.Frame()
	_ = testImage(t, tt)
}

func settlePixelParity(t *testing.T, a *App, th *testkit.Thread, tt *ui.Tester) *image.RGBA {
	t.Helper()
	var last []byte
	for range 60 {
		tt.Frame()
		synctest.Wait()
		th.Drain()
		a.Sync()
		tt.Advance(100 * time.Millisecond)
		img := testImage(t, tt)
		if last != nil && bytes.Equal(last, img.Pix) {
			return img
		}
		last = bytes.Clone(img.Pix)
	}
	t.Fatal("the screen never settled")
	return nil
}

func settlePixelParityFastPath(t *testing.T, th *testkit.Thread, tt *ui.Tester) *image.RGBA {
	t.Helper()
	var last []byte
	for range 60 {
		tt.Frame()
		synctest.Wait()
		th.Drain()
		// Never call a.Sync() here: settlement must rely solely on Store's
		// SyncStore() and artwork.Hold's postNoSync reactive signals.
		tt.Advance(100 * time.Millisecond)
		img := testImage(t, tt)
		if last != nil && bytes.Equal(last, img.Pix) {
			return img
		}
		last = bytes.Clone(img.Pix)
	}
	t.Fatal("fast-path screen never settled without a.Sync()")
	return nil
}

func newPixelParityApp(t *testing.T, theme string, flatBackdrop bool, open func(a *App)) (*App, *testkit.Thread, *ui.Tester) {
	t.Helper()
	now := func() time.Time { return pixelParityNow }
	b, c := testkit.Demo(t, now)
	th := testkit.NewThread(t)
	s := mode.DefaultSettings()
	s.Mode, s.RemoteURL = mode.Remote, "http://nas:18570"
	st := store.New(th.Post, nil)
	st.SetAfter(testkit.Soon)
	st.SetClock(now)
	a := &App{
		Store:        st,
		Art:          artwork.NewWith(th.Post, b.Transport()).WithClock(now),
		Settings:     s,
		Act:          &fakeActions{},
		Theme:        theme,
		Setup:        setup.New(th.Post, setup.Deps{}),
		NoMotion:     true,
		FlatBackdrop: flatBackdrop,
	}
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

func newPixelParityAppFastPath(t *testing.T, theme string, flatBackdrop bool, open func(a *App)) (*App, *testkit.Thread, *ui.Tester) {
	t.Helper()
	now := func() time.Time { return pixelParityNow }
	b, c := testkit.Demo(t, now)
	th := testkit.NewThread(t)
	s := mode.DefaultSettings()
	s.Mode, s.RemoteURL = mode.Remote, "http://nas:18570"
	var a *App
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
	a = &App{
		Store:        st,
		Art:          artwork.NewWith(th.Post, b.Transport()).WithClock(now),
		Settings:     s,
		Act:          &fakeActions{},
		Theme:        theme,
		Setup:        setup.New(th.Post, setup.Deps{}),
		NoMotion:     true,
		FlatBackdrop: flatBackdrop,
	}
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

func newPixelParityPanelApp(t *testing.T, theme string) (*App, *testkit.Thread, *ui.Tester) {
	t.Helper()
	now := func() time.Time { return pixelParityNow }
	b, c := testkit.Demo(t, now)
	th := testkit.NewThread(t)
	s := mode.DefaultSettings()
	s.Mode, s.RemoteURL = mode.Remote, "http://nas:18570"
	var a *App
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
	a = &App{
		Store:        st,
		Art:          artwork.NewWith(th.Post, b.Transport()).WithClock(now),
		Settings:     s,
		Act:          &fakeActions{},
		Theme:        theme,
		Setup:        setup.New(th.Post, setup.Deps{}),
		NoMotion:     true,
		FlatBackdrop: true,
	}
	st.Connect(c)
	t.Cleanup(st.Close)
	th.Until(func() bool { return st.Loaded })
	tt := ui.NewTester(a.Panel, PanelWidth, 460)
	t.Cleanup(tt.Close)
	tt.SetScale(1)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.SetDark(theme == "dark")
	return a, th, tt
}

func drawPanelParity(t *testing.T, theme string) *image.RGBA {
	t.Helper()
	_, th, tt := newPixelParityPanelApp(t, theme)
	return cloneRGBA(settlePixelParityFastPath(t, th, tt))
}

func drawPanelLiveSwitch(t *testing.T, from, to string) (*image.RGBA, int) {
	t.Helper()
	a, th, tt := newPixelParityPanelApp(t, from)
	_ = settlePixelParityFastPath(t, th, tt)
	before := tt.Stats()
	a.Theme = to
	a.Sync()
	tt.SetDark(to == "dark")
	img := cloneRGBA(settlePixelParityFastPath(t, th, tt))
	return img, tt.Stats().Made - before.Made
}

func drawLiveSwitchParity(t *testing.T, from, to string, flatBackdrop bool, open func(a *App)) (freshFrom, switchedTo *image.RGBA, made int) {
	t.Helper()
	a, th, tt := newPixelParityApp(t, from, flatBackdrop, open)
	freshFrom = cloneRGBA(settlePixelParity(t, a, th, tt))
	before := tt.Stats()
	a.Theme = to
	a.Sync()
	tt.SetDark(to == "dark")
	switchedTo = cloneRGBA(settlePixelParity(t, a, th, tt))
	return freshFrom, switchedTo, tt.Stats().Made - before.Made
}

func settleParityFrames(a *App, th *testkit.Thread, tt *ui.Tester, n int) {
	for range n {
		tt.Frame()
		synctest.Wait()
		th.Drain()
		a.Sync()
		tt.Advance(100 * time.Millisecond)
	}
}

func drawGlowLiveSwitch(t *testing.T, from, to string, open func(a *App)) (freshFrom, switchedTo *image.RGBA, made int) {
	t.Helper()
	a, th, tt := newPixelParityApp(t, from, false, open)
	settleParityFrames(a, th, tt, 4)
	freshFrom = cloneRGBA(testImage(t, tt))

	before := tt.Stats()
	a.Theme = to
	a.Sync()
	tt.SetDark(to == "dark")
	settleParityFrames(a, th, tt, 4)
	switchedTo = cloneRGBA(testImage(t, tt))
	return freshFrom, switchedTo, tt.Stats().Made - before.Made
}

func drawActiveAndInactive(t *testing.T, theme string, open func(a *App)) (*image.RGBA, *image.RGBA) {
	t.Helper()
	a, th, tt := newPixelParityApp(t, theme, true, open)
	activeImg := cloneRGBA(settlePixelParity(t, a, th, tt))
	tt.SetWindowActive(false)
	inactiveImg := cloneRGBA(settlePixelParity(t, a, th, tt))
	return activeImg, inactiveImg
}

const (
	pixelParityChannelSlack = 8
	pixelParityPixelSlack   = 0.002
)

func comparePixelParityImages(t *testing.T, label string, want, got *image.RGBA) {
	t.Helper()
	if want.Bounds() != got.Bounds() {
		t.Fatalf("%s bounds differ: want=%v got=%v", label, want.Bounds(), got.Bounds())
	}
	n := 0
	for y := got.Bounds().Min.Y; y < got.Bounds().Max.Y; y++ {
		for x := got.Bounds().Min.X; x < got.Bounds().Max.X; x++ {
			o := got.PixOffset(x, y)
			if absInt(int(want.Pix[o])-int(got.Pix[o])) > pixelParityChannelSlack ||
				absInt(int(want.Pix[o+1])-int(got.Pix[o+1])) > pixelParityChannelSlack ||
				absInt(int(want.Pix[o+2])-int(got.Pix[o+2])) > pixelParityChannelSlack {
				n++
			}
		}
	}
	total := got.Bounds().Dx() * got.Bounds().Dy()
	if float64(n) > pixelParityPixelSlack*float64(total) {
		t.Errorf("%s: %d of %d pixels differ by more than %d levels", label, n, total, pixelParityChannelSlack)
	}
}
