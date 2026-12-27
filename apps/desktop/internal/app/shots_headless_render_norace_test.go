// CPU software-rendered headless screenshot captures; covered by make test.

//go:build !js && !race

package app

import (
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	appui "amdl/apps/desktop/internal/ui"
)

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
	// Skip CPU-interpreted shaders inside unit tests so local runs stay fast;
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
