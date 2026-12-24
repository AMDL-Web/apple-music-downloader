//go:build !js

package app

import (
	"image/png"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	appui "amdl/apps/desktop/internal/ui"
)

func TestParseShotSize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in      string
		w, h    int
		wantErr bool
	}{
		{"", defaultShotWidth, defaultShotHeight, false},
		{"  ", defaultShotWidth, defaultShotHeight, false},
		{"1280x800", 1280, 800, false},
		{"1346X844", 1346, 844, false},
		{" 820×560 ", 820, 560, false},
		{"320x240", 320, 240, false},
		{"1280", 0, 0, true},
		{"1280x", 0, 0, true},
		{"0x800", 0, 0, true},
		{"319x240", 0, 0, true},
		{"1280x239", 0, 0, true},
		{"9000x800", 0, 0, true},
		{"abcxdef", 0, 0, true},
	} {
		w, h, err := parseShotSize(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseShotSize(%q) err = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && (w != tc.w || h != tc.h) {
			t.Errorf("parseShotSize(%q) = (%d, %d), want (%d, %d)", tc.in, w, h, tc.w, tc.h)
		}
	}
}

func TestParseShotScale(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in       float64
		explicit bool
		want     float32
		wantErr  bool
	}{
		{0, false, defaultShotScale, false},
		{0, true, 0, true},
		{1e-50, true, 0, true},
		{0.1, true, 0, true},
		{0.25, true, 0.25, false},
		{1, true, 1, false},
		{1.5, true, 1.5, false},
		{2, true, 2, false},
		{4, true, 4, false},
		{-1, true, 0, true},
		{4.5, true, 0, true},
		{math.NaN(), true, 0, true},
		{math.Inf(1), true, 0, true},
	} {
		got, err := parseShotScale(tc.in, tc.explicit)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseShotScale(%v, %v) err = %v, wantErr %v", tc.in, tc.explicit, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("parseShotScale(%v, %v) = %v, want %v", tc.in, tc.explicit, got, tc.want)
		}
	}
}

func TestRunValidatesHeadlessFlags(t *testing.T) {
	t.Parallel()
	if err := Run(Options{Headless: true}); err == nil {
		t.Fatal("expected error when -headless is set without -shots")
	}
	if err := Run(Options{Headless: true, Shots: t.TempDir(), Size: "bad"}); err == nil {
		t.Fatal("expected error for invalid -size")
	}
	if err := Run(Options{Headless: true, Shots: t.TempDir(), Scale: -2, ScaleSet: true}); err == nil {
		t.Fatal("expected error for invalid -scale")
	}
	if err := Run(Options{Headless: true, Shots: t.TempDir(), Scale: 0, ScaleSet: true}); err == nil {
		t.Fatal("expected error for explicit -scale 0")
	}
	if err := Run(Options{Shots: t.TempDir(), Size: "640x480"}); err == nil {
		t.Fatal("expected error for headed -size below window minimum 820x560")
	}
	if err := Run(Options{Only: "queue"}); err == nil {
		t.Fatal("expected error when -only is set without -shots")
	}
	if err := Run(Options{Headless: true, Shots: t.TempDir(), Only: " , "}); err == nil {
		t.Fatal("expected error for blank -only filter")
	}
}

func TestDesktopMainWindowMinSize(t *testing.T) {
	t.Parallel()
	a := &App{}
	opts := a.mainWindowOptions(defaultShotWidth, defaultShotHeight)
	if opts.MinWidth != 820 || opts.MinHeight != 560 {
		t.Fatalf("mainWindowOptions min size = %dx%d, want 820x560", opts.MinWidth, opts.MinHeight)
	}
	for _, size := range []string{"390x844", "640x480", "819x560", "820x559"} {
		if err := Run(Options{Shots: t.TempDir(), Size: size}); err == nil {
			t.Errorf("Run(headed -size %s) succeeded validation, want error below 820x560", size)
		}
	}
	// Headless captures must still allow mobile/narrow dimensions.
	if w, h, err := parseShotSize("390x844"); err != nil || w != 390 || h != 844 {
		t.Fatalf("parseShotSize(390x844) = (%d, %d, %v), want (390, 844, nil)", w, h, err)
	}
}

func TestParseShotOnlyAndMatch(t *testing.T) {
	t.Parallel()
	empty, err := parseShotOnly("")
	if err != nil || empty.active() || !empty.match("01-queue") {
		t.Fatalf("empty parseShotOnly: filter=%v err=%v", empty, err)
	}
	if _, err := parseShotOnly(" , , "); err == nil {
		t.Fatal("expected error for comma-only -only")
	}
	f, err := parseShotOnly(" Queue , 14-settings-account ")
	if err != nil {
		t.Fatalf("parseShotOnly: %v", err)
	}
	if !f.match("01-queue") || !f.match("14-settings-account") || f.match("02-detail") {
		t.Fatalf("unexpected match results for %v", f)
	}
	if f.matchAny("setup-01-choose-dark-1280", "connection-remote-dark") {
		t.Fatalf("expected setup shots not to match %v", f)
	}
}

func TestHeadlessOnlyCapturesSingleStagedShot(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dir := t.TempDir()
	err := Run(Options{
		Demo:        true,
		Theme:       "dark",
		Shots:       dir,
		Only:        "setup-01-choose-dark-1280",
		Headless:    true,
		fastShaders: true,
	})
	if err != nil {
		t.Fatalf("Run(-only setup-01-choose-dark-1280): %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "setup-01-choose-dark-1280.png" {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Fatalf("got files %v, want [setup-01-choose-dark-1280.png]", names)
	}
}

func TestHeadlessOnlyRejectsUnmatchedFilter(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	err := Run(Options{
		Demo:     true,
		Theme:    "dark",
		Shots:    t.TempDir(),
		Only:     "definitely-no-such-shot",
		Headless: true,
	})
	if err == nil {
		t.Fatal("expected error when -only matches no shots")
	}
}

func TestHeadlessCapturesExactSizeAndPanel(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dir := t.TempDir()
	a := &App{
		opts:      Options{Demo: true, Theme: "dark", Shots: dir, Headless: true, Size: "1346x844", Scale: 1, ScaleSet: true},
		shotW:     1346,
		shotH:     844,
		shotScale: 1,
		quitCh:    make(chan struct{}),
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	a.headless = newHeadlessLoop(a.shotW, a.shotH, a.shotScale)
	if err := a.initView(); err != nil {
		t.Fatalf("initView: %v", err)
	}
	if a.view.FlatBackdrop || !a.view.EdgeFades {
		t.Fatal("headless capture must keep real backdrop and edge-fade shaders enabled by default")
	}
	// Skip CPU-interpreted shaders inside unit tests so `-race` runs stay fast;
	// production -headless runs keep real shaders enabled during captureMain.
	a.view.FlatBackdrop, a.view.EdgeFades = true, false

	var capErr error
	done := make(chan struct{})
	a.headless.run(a, func() {
		a.connect()
		go func() {
			defer close(done)
			defer a.quitShots()

			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				var loaded bool
				a.headless.do(func() { loaded = a.store.Loaded || a.startErr != "" })
				if loaded {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}

			a.runShotSetup(func() { a.view.Go(appui.ScreenQueue) })
			if err := a.captureMain(filepath.Join(dir, "queue-dark.png")); err != nil {
				capErr = err
				return
			}
			a.runShotSetup(func() { a.view.Theme = "light"; a.setShotSize(820, 560) })
			if err := a.captureMain(filepath.Join(dir, "queue-light-compact.png")); err != nil {
				capErr = err
				return
			}
			if err := a.capturePanelHeadless(filepath.Join(dir, "panel.png"), 0); err != nil {
				capErr = err
				return
			}
		}()
	})
	<-done
	a.quit()

	if capErr != nil {
		t.Fatalf("headless capture failed: %v", capErr)
	}
	checkPNGSize := func(name string, wantW, wantH int) {
		t.Helper()
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		defer f.Close()
		cfg, err := png.DecodeConfig(f)
		if err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
		if cfg.Width != wantW || (wantH > 0 && cfg.Height != wantH) {
			t.Errorf("%s dimensions = %dx%d, want %dx%d", name, cfg.Width, cfg.Height, wantW, wantH)
		}
		if wantH == 0 && cfg.Height <= 0 {
			t.Errorf("%s height = %d, want > 0", name, cfg.Height)
		}
	}
	checkPNGSize("queue-dark.png", 1346, 844)
	checkPNGSize("queue-light-compact.png", 820, 560)
	checkPNGSize("panel.png", appui.PanelWidth, 0)
}
