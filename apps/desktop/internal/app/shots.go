package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// shotFilter restricts -shots captures to shot names matching any lowercase
// substring token. An empty filter matches every shot.
type shotFilter []string

func parseShotOnly(raw string) (shotFilter, error) {
	if raw == "" {
		return nil, nil
	}
	var out shotFilter
	for part := range strings.SplitSeq(raw, ",") {
		tok := strings.ToLower(strings.TrimSpace(part))
		if tok != "" {
			out = append(out, tok)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("invalid -only %q: want comma-separated shot names", raw)
	}
	return out, nil
}

func (f shotFilter) active() bool { return len(f) > 0 }

func (f shotFilter) match(name string) bool {
	if !f.active() {
		return true
	}
	lower := strings.ToLower(name)
	for _, tok := range f {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

func (f shotFilter) matchAny(names ...string) bool {
	if !f.active() {
		return true
	}
	for _, name := range names {
		if f.match(name) {
			return true
		}
	}
	return false
}

var liveShotNames = []string{
	"09-panel",
	"01-queue", "02-detail", "04-light", "05-compact", "16-compact-light", "17-files-compact",
	"03-settings", "06-new", "08-status",
	"14-settings-account", "14-settings-quality", "14-settings-music_video", "14-settings-playback", "14-settings-files", "14-settings-lyrics_artwork",
	"14-settings-rules", "14-settings-rules-sheet", "14-settings-rules-picker", "14-settings-rules-import", "14-settings-rules-json",
	"14-settings-rules-separator", "14-settings-rules-custom", "14-settings-jobs", "14-settings-library_sync", "14-settings-migrations", "14-settings-hooks", "14-settings-logging",
	"14-settings-server", "14-settings-appearance", "14-settings-updates",
	"10-new-light", "12-status-light", "15-files-light",
	"42-library-apple", "43-library-apple-songs", "44-library-apple-playlists", "45-library-light",
	"07-home", "11-home-light", "13-detail-done",
	"14-search", "15-search-keys", "16-search-artist", "17-search-back", "18-search-jp",
	"19-search-album", "20-search-chosen", "32-album-done", "33-album-back",
	"21-search-start", "34-album-queued", "35-album-queued-back",
	"36-album-long", "37-album-discs", "38-album-discs-light", "39-album-discs-compact", "40-album-discs-compact-light",
	"22-search-taylor", "23-search-song", "24-search-none", "25-search-light", "26-search-compact",
	"27-home-empty", "28-home-empty-light", "29-home-empty-compact",
	"30-sidebar-hidden", "31-sidebar-hidden-light",
}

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
	matched := 0
	// renderSetupShots builds offscreen ui.Testers and must run on the UI
	// goroutine so it never overlaps with headlessLoop's ui.Tester or the
	// process-global MyGo reactive graph.
	type setupRes struct {
		wrote int
		err   error
	}
	setupCh := make(chan setupRes, 1)
	if !a.tryPost(func() {
		n, err := renderSetupShots(dir, a.dirs, a.shotOnly, a.opts.fastShaders)
		setupCh <- setupRes{wrote: n, err: err}
	}) {
		return errors.New("ui loop stopped before setup shots")
	}
	if res := <-setupCh; res.err != nil {
		a.log.Error("setup shots", "error", res.err)
		errs = append(errs, fmt.Errorf("setup shots: %w", res.err))
		matched += res.wrote
	} else {
		matched += res.wrote
	}
	if !a.shotOnly.matchAny(liveShotNames...) {
		if a.shotOnly.active() && matched == 0 && len(errs) == 0 {
			return fmt.Errorf("-only %q matched no shots", a.opts.Only)
		}
		return errors.Join(errs...)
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
		if !a.shotOnly.match(name) {
			return
		}
		matched++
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
	if a.shotOnly.match("09-panel") {
		matched++
		if err := a.shotPanel(filepath.Join(dir, "09-panel.png")); err != nil {
			errs = append(errs, fmt.Errorf("shot panel: %w", err))
		}
	}
	shot("01-queue", func() {
		a.view.Theme = a.opts.Theme
		a.setShotSize(a.shotW, a.shotH)
		a.view.Go(appui.ScreenQueue)
	}, 1500*time.Millisecond)
	var job string
	pickJob := func() string {
		if job != "" {
			return job
		}
		if j := a.store.Now(); j != nil {
			job = j.ID
		} else if len(a.store.Jobs) > 0 {
			job = a.store.Jobs[0].ID
		}
		return job
	}
	shot("02-detail", func() {
		a.view.Theme = a.opts.Theme
		a.setShotSize(a.shotW, a.shotH)
		a.view.OpenJob(pickJob())
	}, 3*time.Second)
	shot("04-light", func() {
		a.view.Theme = "light"
		a.setShotSize(a.shotW, a.shotH)
		a.view.Go(appui.ScreenQueue)
	}, 2000*time.Millisecond)
	shot("05-compact", func() {
		a.view.Theme = a.opts.Theme
		a.setShotSize(820, 560)
		a.view.Go(appui.ScreenQueue)
	}, 2500*time.Millisecond)
	shot("16-compact-light", func() {
		a.view.Theme = "light"
		a.setShotSize(820, 560)
		a.view.Go(appui.ScreenQueue)
	}, 2000*time.Millisecond)
	shot("17-files-compact", func() {
		a.view.Theme = a.opts.Theme
		a.setShotSize(820, 560)
		a.view.GoSettings("files")
	}, 1500*time.Millisecond)
	shot("03-settings", func() {
		a.view.Theme = a.opts.Theme
		a.setShotSize(a.shotW, a.shotH)
		a.view.GoSettings("connection")
	}, 1500*time.Millisecond)
	// A lookup only reads the catalog; the curator link shows the row of a
	// link that cannot download.
	shot("06-new", func() {
		a.view.Theme = a.opts.Theme
		a.setShotSize(a.shotW, a.shotH)
		a.view.Go(appui.ScreenHome)
		a.store.SetOmniText(shotAlbum + "\nhttps://music.apple.com/cn/album/halo-ep/1818784232\nhttps://music.apple.com/cn/curator/apple-music/976439526")
	}, 4*time.Second)
	shot("08-status", func() {
		a.view.Theme = a.opts.Theme
		a.setShotSize(a.shotW, a.shotH)
		a.store.SetOmniText("")
		a.view.GoSettings("")
	}, 3*time.Second)
	for _, page := range []string{"account", "quality", "music_video", "playback", "files", "lyrics_artwork", "rules", "jobs", "library_sync", "migrations", "hooks", "logging", "server", "appearance", "updates"} {
		p := page
		shot("14-settings-"+p, func() {
			a.view.Theme = a.opts.Theme
			a.setShotSize(a.shotW, a.shotH)
			a.view.GoSettings(p)
		}, 1500*time.Millisecond)
	}
	for _, entry := range []struct{ kind, preset string }{{"picker", ""}, {"sheet", "plex"}} {
		name := "14-settings-hooks-" + entry.kind
		if !a.shotOnly.match(name) {
			continue
		}
		shot(name, func() {
			a.view.Theme = a.opts.Theme
			a.setShotSize(a.shotW, a.shotH)
			a.view.GoSettings("hooks")
			a.view.OpenHookSheet(entry.preset)
		}, 1500*time.Millisecond)
		a.runShotSetup(a.view.CloseHookSheet)
	}
	for _, entry := range []struct{ kind, preset string }{{"sheet", "strip_album_suffix"}, {"picker", ""}, {"import", "_import"}} {
		name := "14-settings-rules-" + entry.kind
		if !a.shotOnly.match(name) {
			continue
		}
		shot(name, func() {
			a.view.Theme = a.opts.Theme
			a.setShotSize(a.shotW, a.shotH)
			a.view.GoSettings("rules")
			a.view.OpenRuleSheet(entry.preset)
		}, 1500*time.Millisecond)
		a.runShotSetup(a.view.CloseRuleSheet)
	}
	// Opening Settings starts an asynchronous rules fetch, including when
	// -only skips every preceding settings page.
	if a.shotOnly.matchAny("14-settings-rules-separator", "14-settings-rules-custom", "14-settings-rules-json") {
		a.runShotSetup(func() { a.view.CloseRuleSheet(); a.view.GoSettings("rules") })
		ids, err := a.savedRuleShotIDs()
		if err != nil {
			return err
		}
		for _, kind := range []string{"separator", "custom", "json"} {
			if id := ids[kind]; id != "" {
				name := "14-settings-rules-" + kind
				if !a.shotOnly.match(name) {
					continue
				}
				shot(name, func() {
					a.view.Theme = a.opts.Theme
					a.setShotSize(a.shotW, a.shotH)
					if kind == "json" {
						a.view.EditRuleJSON(id)
					} else {
						a.view.EditRule(id)
					}
				}, 1500*time.Millisecond)
				a.runShotSetup(a.view.CloseRuleSheet)
			}
		}
	}
	shot("10-new-light", func() {
		a.view.Theme = "light"
		a.setShotSize(a.shotW, a.shotH)
		a.view.Go(appui.ScreenHome)
		a.store.SetOmniText(shotAlbum)
	}, 3*time.Second)
	shot("12-status-light", func() {
		a.view.Theme = "light"
		a.setShotSize(a.shotW, a.shotH)
		a.view.GoSettings("")
	}, 2500*time.Millisecond)
	shot("15-files-light", func() {
		a.view.Theme = "light"
		a.setShotSize(a.shotW, a.shotH)
		a.view.GoSettings("files")
	}, 1500*time.Millisecond)
	a.libraryShots(shot)
	if a.shotOnly.matchAny("07-home", "11-home-light", "13-detail-done") {
		a.post(func() { _ = pickJob() })
		a.waitFinished(job)
		// With nothing downloading, the queue shows the album that just
		// finished, playing its motion cover, over the covers of those before it.
		shot("07-home", func() {
			a.store.SetOmniText("")
			a.view.Theme = a.opts.Theme
			a.setShotSize(a.shotW, a.shotH)
			a.view.Go(appui.ScreenQueue)
		}, 6*time.Second)
		shot("11-home-light", func() {
			a.store.SetOmniText("")
			a.view.Theme = "light"
			a.setShotSize(a.shotW, a.shotH)
			a.view.Go(appui.ScreenQueue)
		}, 2500*time.Millisecond)
		shot("13-detail-done", func() {
			a.view.Theme = a.opts.Theme
			a.setShotSize(a.shotW, a.shotH)
			a.view.OpenJob(pickJob())
		}, 3*time.Second)
	}
	a.searchShots(shot)
	if a.shotOnly.active() && matched == 0 && len(errs) == 0 {
		return fmt.Errorf("-only %q matched no shots", a.opts.Only)
	}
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

// savedRuleShotIDs returns the first real rule of each requested shape.
func (a *App) savedRuleShotIDs() (map[string]string, error) {
	ready := make(chan map[string]string, 1)
	deadline := time.Now().Add(shotTimeout)
	for time.Now().Before(deadline) {
		if !a.tryPost(func() {
			rs := a.store.Server.Rules
			if rs == nil {
				ready <- nil
				return
			}
			ids := map[string]string{}
			for _, rule := range rs.Rules {
				if len(rule.Actions) == 1 && rule.Actions[0].Processor == "join" && !rule.Actions[0].IsTag() && ids["separator"] == "" {
					ids["separator"] = rule.ID
				}
				if len(rule.Actions) > 1 && ids["custom"] == "" {
					ids["custom"] = rule.ID
				}
				if len(rule.Tests) > 0 && ids["json"] == "" {
					ids["json"] = rule.ID
				}
			}
			ready <- ids
		}) {
			return nil, errors.New("UI stopped before rule shots")
		}
		if ids := <-ready; ids != nil {
			return ids, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, errors.New("timed out loading rules for screenshots")
}
