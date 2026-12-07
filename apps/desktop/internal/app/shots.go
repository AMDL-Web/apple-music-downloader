package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// shotTimeout bounds the wait for the first job list before capturing.
const shotTimeout = 45 * time.Second

// captureScreens walks the screens and writes each as a PNG into dir, using
// Window.CapturePage in headed mode or ui.Tester in -headless mode, then quits.
// It runs on its own goroutine.
func (a *App) captureScreens(dir string) error {
	defer a.quitShots()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		a.log.Error("shots", "error", err)
		return err
	}
	var errs []error
	// renderSetupShots builds offscreen ui.Testers and must run on the UI
	// goroutine so it never overlaps with headlessLoop's ui.Tester or the
	// process-global MyGo reactive graph.
	setupErr := make(chan error, 1)
	if !a.tryPost(func() { setupErr <- renderSetupShots(dir, a.dirs) }) {
		return errors.New("ui loop stopped before setup shots")
	}
	if err := <-setupErr; err != nil {
		a.log.Error("setup shots", "error", err)
		errs = append(errs, fmt.Errorf("setup shots: %w", err))
	}
	// The window keeps the size it last had; the shots compare at the chosen
	// size (1280×800 by default).
	a.post(func() { a.setShotSize(a.shotW, a.shotH) })
	loaded := make(chan bool, 1)
	deadline := time.Now().Add(shotTimeout)
	for time.Now().Before(deadline) {
		a.post(func() { loaded <- a.store.Loaded || a.startErr != "" })
		if <-loaded {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if a.opts.Submit != "" {
		a.submitForShots(a.opts.Submit)
	}
	// Covers and the followed jobs' tracks arrive a moment after the list.
	time.Sleep(4 * time.Second)
	// moving names the shots whose motion cover plays.
	moving := map[string]bool{"07-home": true, "13-detail-done": true}
	shot := func(name string, setup func(), settle time.Duration) {
		a.runShotSetup(setup)
		time.Sleep(settle)
		path := filepath.Join(dir, name+".png")
		if err := a.captureMain(path); err != nil {
			a.log.Error("capture", "shot", name, "error", err)
			errs = append(errs, fmt.Errorf("shot %s: %w", name, err))
			return
		}
		fmt.Println("wrote", path)
		if moving[name] {
			if err := a.motionStrip(dir, name); err != nil {
				errs = append(errs, fmt.Errorf("motion %s: %w", name, err))
			}
		}
	}
	// The test album downloads in well under a minute: the shots of a
	// download under way go first, while it still runs.
	if err := a.shotPanel(filepath.Join(dir, "09-panel.png")); err != nil {
		errs = append(errs, fmt.Errorf("shot panel: %w", err))
	}
	shot("01-queue", func() { a.view.Go(appui.ScreenQueue) }, 1500*time.Millisecond)
	var job string
	shot("02-detail", func() {
		if j := a.store.Now(); j != nil {
			job = j.ID
		} else if len(a.store.Jobs) > 0 {
			job = a.store.Jobs[0].ID
		}
		a.view.OpenJob(job)
	}, 3*time.Second)
	shot("04-light", func() { a.view.Theme = "light"; a.view.Go(appui.ScreenQueue) }, 2000*time.Millisecond)
	shot("05-compact", func() { a.view.Theme = a.opts.Theme; a.setShotSize(820, 560) }, 2500*time.Millisecond)
	shot("16-compact-light", func() { a.view.Theme = "light" }, 2000*time.Millisecond)
	shot("17-files-compact", func() { a.view.Theme = a.opts.Theme; a.view.GoSettings("files") }, 1500*time.Millisecond)
	shot("03-settings", func() {
		a.view.Theme = a.opts.Theme
		a.setShotSize(a.shotW, a.shotH)
		a.view.GoSettings("connection")
	}, 1500*time.Millisecond)
	// A lookup only reads the catalog; the music video shows the row of a
	// link that cannot download.
	shot("06-new", func() {
		a.view.Go(appui.ScreenHome)
		a.store.SetOmniText(shotAlbum + "\nhttps://music.apple.com/cn/album/halo-ep/1818784232\nhttps://music.apple.com/cn/music-video/clip/1")
	}, 4*time.Second)
	shot("08-status", func() { a.store.SetOmniText(""); a.view.GoSettings("") }, 3*time.Second)
	for _, page := range []string{"account", "quality", "files", "lyrics_artwork", "jobs", "library_sync", "hooks", "logging", "server", "appearance"} {
		shot("14-settings-"+page, func() { a.view.GoSettings(page) }, 1500*time.Millisecond)
	}
	shot("10-new-light", func() {
		a.view.Theme = "light"
		a.view.Go(appui.ScreenHome)
		a.store.SetOmniText(shotAlbum)
	}, 3*time.Second)
	shot("12-status-light", func() { a.view.GoSettings("") }, 2500*time.Millisecond)
	shot("15-files-light", func() { a.view.GoSettings("files") }, 1500*time.Millisecond)
	a.libraryShots(shot)
	a.waitFinished(job)
	// With nothing downloading, the queue shows the album that just
	// finished, playing its motion cover, over the covers of those before it.
	shot("07-home", func() { a.store.SetOmniText(""); a.view.Theme = a.opts.Theme; a.view.Go(appui.ScreenQueue) }, 6*time.Second)
	shot("11-home-light", func() { a.view.Theme = "light" }, 2500*time.Millisecond)
	shot("13-detail-done", func() { a.view.Theme = a.opts.Theme; a.view.OpenJob(job) }, 3*time.Second)
	a.searchShots(shot)
	time.Sleep(500 * time.Millisecond)
	return errors.Join(errs...)
}

// motionStrip renders the view as it stands without a window, half a
// second of playback apart, with its motion cover playing: the window shows
// stills where the desktop asks for less motion, and a render has
// preferences of its own.
func (a *App) motionStrip(dir, name string) error {
	var tt *ui.Tester
	var errs []error
	step := func(d time.Duration, path string) {
		done := make(chan error, 1)
		if !a.tryPost(func() {
			if tt == nil {
				if a.headless != nil && a.headless.tt != nil {
					tt = a.headless.tt
				} else {
					tt = ui.NewTester(a.view.View, float32(a.shotW), float32(a.shotH))
					tt.SetLocale(locales.Current())
					tt.SetScale(a.shotScale)
				}
			}
			tt.SetDark(a.headlessDark())
			if path == "" {
				a.withFastShaders(func() { tt.Advance(d) })
				done <- nil
				return
			}
			tt.Advance(d)
			done <- writePNG(path, tt.Image())
		}) {
			done <- errors.New("ui loop stopped during motion capture")
		}
		if err := <-done; err != nil {
			a.log.Error("render", "path", path, "error", err)
			errs = append(errs, err)
		}
	}
	step(0, "") // asks for the player
	time.Sleep(8 * time.Second)
	for i := 1; i <= 3; i++ {
		// The player decodes a couple of frames ahead in real time: move
		// the render's clock along with it.
		for range 10 {
			time.Sleep(50 * time.Millisecond)
			step(50*time.Millisecond, "")
		}
		step(0, filepath.Join(dir, fmt.Sprintf("%s-motion-%d.png", name, i)))
	}
	return errors.Join(errs...)
}

func writePNG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	err = png.Encode(f, img)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// shotAlbum is the album the shots preview: the one test downloads may
// fetch.
const shotAlbum = "https://music.apple.com/cn/album/1858184006"

// shotPanel opens the tray panel, writes it to path and closes it.
func (a *App) shotPanel(path string) error {
	if a.headless != nil {
		if err := a.capturePanelHeadless(path, 1500*time.Millisecond); err != nil {
			a.log.Error("capture", "shot", "panel", "error", err)
			return err
		}
		fmt.Println("wrote", path)
		return nil
	}
	opened := make(chan *mygo.Window, 1)
	a.post(func() {
		if a.panel == nil {
			a.togglePanel()
		}
		opened <- a.panel
	})
	p := <-opened
	if p == nil {
		return nil
	}
	time.Sleep(2500 * time.Millisecond)
	img, err := p.CapturePage()
	if err == nil {
		err = os.WriteFile(path, img, 0o644)
	}
	if err != nil {
		a.log.Error("capture", "shot", "panel", "error", err)
	} else {
		fmt.Println("wrote", path)
	}
	a.post(func() {
		if a.panel != nil {
			a.panel.Close()
		}
	})
	time.Sleep(500 * time.Millisecond)
	return err
}

// waitFinished waits, up to two minutes, until job id has stopped.
func (a *App) waitFinished(id string) {
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		done := make(chan bool, 1)
		a.post(func() {
			j := a.store.Job(id)
			done <- j == nil || (j.Status != domain.JobQueued && j.Status != domain.JobRunning)
		})
		if <-done {
			return
		}
		time.Sleep(time.Second)
	}
}

// submitForShots downloads link and waits, up to a minute, until a track of
// it is past resolving, so the shots show a download under way.
func (a *App) submitForShots(link string) {
	got := make(chan *client.Client, 1)
	a.post(func() { got <- a.store.Client() })
	c := <-got
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	res, err := c.Submit(ctx, []string{link}, nil)
	cancel()
	a.log.Info("shots: submitted", "link", link, "accepted", res.Accepted, "error", err)
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		busy := make(chan bool, 1)
		a.post(func() {
			j := a.store.Now()
			busy <- j != nil && j.Progress > 0.08
		})
		if <-busy {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}
