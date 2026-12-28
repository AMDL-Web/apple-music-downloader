package ui

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
)

func TestUpdateNotesReadingLayout(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Go(ScreenQueue)
	a.Updater = &updater.Updater{
		Current: "2.8.0", State: updater.PhaseAvailable, CanInstall: true, AutoInstallBlocked: true,
		Available: &updater.Release{
			Version: "2.8.1",
			Notes: "## English\n\n### Breaking Changes\n\n" + strings.Repeat("- Check the old configuration before migrating.\n", 32) +
				"\n### Upgrade & Migration\n\n- Back up the database.",
			Prepare: func(context.Context, func(int64, int64)) (updater.Prepared, error) { return &testPrepared{}, nil },
		},
	}
	a.OpenUpdateNotes()
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()
	heading := func(name string) ui.Rect {
		t.Helper()
		h, ok := tt.AccessByRole(ui.RoleHeading, name)
		if !ok || h.Offscreen {
			t.Fatalf("missing visible heading %q", name)
		}
		return h.Bounds
	}
	title := heading("AMDL v2.8.1")
	first := heading("Breaking Changes")
	warning := mustFindY(t, tt, locales.UpdatesBreakingBannerAutoPaused())
	install := mustFindY(t, tt, locales.UpdatesInstallManually())
	if first.X != title.X || !(title.Y < warning && warning < first.Y && first.Y < install) {
		t.Fatalf("notes layout: title %v, warning y=%g, first section %v, install y=%g", title, warning, first, install)
	}

	tt.Scroll(ui.Point{X: 640, Y: 400}, 0, 1600)
	tt.Frame()
	last := heading("Upgrade & Migration")
	if last.X != title.X || last.Y <= warning || last.Y+last.H >= install ||
		mustFindY(t, tt, locales.UpdatesBreakingBannerAutoPaused()) != warning ||
		mustFindY(t, tt, locales.UpdatesInstallManually()) != install {
		t.Fatalf("scroll should move only the notes between the notice and actions: last section %v", last)
	}
}

func TestSettingsUpdatesInstallAndRestartFlow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	synctest.Test(t, testSettingsUpdatesInstallAndRestartFlow)
}

func testSettingsUpdatesInstallAndRestartFlow(t *testing.T) {
	var mu sync.Mutex
	var pending []func()
	post := func(fn func()) {
		mu.Lock()
		pending = append(pending, fn)
		mu.Unlock()
	}
	var a *App
	drain := func(tt *ui.Tester, pred func() bool) {
		t.Helper()
		for {
			synctest.Wait()
			mu.Lock()
			fns := pending
			pending = nil
			mu.Unlock()
			for _, fn := range fns {
				fn()
			}
			if len(fns) > 0 && a != nil {
				a.Sync()
			}
			tt.Frame()
			if pred() {
				return
			}
			if len(fns) == 0 {
				break
			}
		}
		t.Fatalf("timed out waiting for UI state; texts=%q", tt.Texts())
	}

	var relaunched atomic.Bool
	latest := "2.2.0"
	installGate := make(chan struct{})
	u := updater.New(post, updater.Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.1.2" },
		Check: func(context.Context, updater.Channel) (*updater.Release, error) {
			return &updater.Release{
				Version: latest,
				Notes: strings.ReplaceAll(`<!-- amdl-release: {"schema":1,"version":"v2.2.0","level":"standard","auto_install":true} -->
## English

AMDL 2.2.0 improves playback.

### New Features

- Faster queue downloads (#123).

---

## 简体中文

AMDL 2.2.0 优化了播放体验。

### 新功能

- 更快的队列下载（#123）。
`, "2.2.0", latest),
				ReleaseURL: "https://github.com/AMDL-Web/apple-music-downloader/releases/tag/v" + latest,
				Prepare: func(_ context.Context, progress func(downloaded, total int64)) (updater.Prepared, error) {
					progress(2<<20, 4<<20)
					<-installGate
					progress(4<<20, 4<<20)
					return &testPrepared{}, nil
				},
			}, nil
		},
		Relaunch: func() { relaunched.Store(true) },
	})
	t.Cleanup(u.Close)

	var act *fakeActions
	a, act = newTestApp(remoteSettings())
	a.Updater = u
	a.GoSettings("updates")
	tt := stillTester(a.View, 1280, 900)
	for range 4 {
		tt.Frame()
	}

	if !tt.HasText("AMDL v2.1.2") || !tt.HasText("Check for updates") {
		t.Fatalf("initial Updates section missing version/button: %q", tt.Texts())
	}
	if err := tt.Click("Check for updates"); err != nil {
		t.Fatal(err)
	}
	drain(tt, func() bool { return tt.HasText("Install update") })

	if !tt.HasText("v2.2.0 is available") || !tt.HasText("Update available") {
		t.Fatalf("expected available status and sidebar prompt: %q", tt.Texts())
	}
	// Clicking Release notes renders structured notes in-app instead of jumping straight to GitHub.
	if err := tt.Click("Release notes"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if act.openedURL != "" {
		t.Fatalf("Release notes should open in-app dialog, not browser URL %q", act.openedURL)
	}
	if !tt.HasText("AMDL v2.2.0") || !tt.HasText("New Features") {
		t.Fatalf("expected structured in-app release notes dialog: %q", tt.Texts())
	}
	// Bilingual language toggle switches content in-app.
	if err := tt.Click("简体中文"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("新功能") {
		t.Fatalf("expected zh-Hans section after toggling language: %q", tt.Texts())
	}
	// Secondary View on GitHub opens the release page.
	if err := tt.Click("View on GitHub"); err != nil {
		t.Fatal(err)
	}
	if act.openedURL != "https://github.com/AMDL-Web/apple-music-downloader/releases/tag/v2.2.0" {
		t.Fatalf("View on GitHub opened %q", act.openedURL)
	}
	if err := tt.Click("Close"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	// The sidebar shortcut keeps the original screen under the modal for
	// review, installation and restart.
	a.Go(ScreenQueue)
	tt.Frame()
	if err := tt.Click(locales.SidebarUpdateAvailable()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.Screen != ScreenQueue || !a.updateNotesOpen || !tt.HasText("New Features") || u.State != updater.PhaseAvailable {
		t.Fatalf("sidebar prompt changed screen or failed to open notes: screen=%v, open=%v", a.Screen, a.updateNotesOpen)
	}
	// The selected channel advances while the original dialog stays open.
	latest = "2.2.4"
	if err := tt.Click("Install update"); err != nil {
		t.Fatal(err)
	}
	drain(tt, func() bool { return u.Downloaded > 0 && tt.HasText("Cancel") })

	if a.Screen != ScreenQueue || !a.updateNotesOpen || !tt.HasText("AMDL v2.2.4") || !tt.HasText(locales.UpdatesDownloadingProgress("v2.2.4", "2.1 MB", "4.2 MB")) {
		t.Fatalf("install should show progress over the queue: %q", tt.Texts())
	}
	close(installGate)
	drain(tt, func() bool { return tt.HasText("Restart now") })

	if !tt.HasText("Update ready") || u.Installed != latest {
		t.Fatalf("expected sidebar ready prompt: %q", tt.Texts())
	}
	if err := tt.Click(locales.ActionClose()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(locales.SidebarUpdateReady()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.Screen != ScreenQueue || !a.updateNotesOpen {
		t.Fatal("ready prompt did not reopen the notes over the queue")
	}
	if err := tt.Click("Restart now"); err != nil {
		t.Fatal(err)
	}
	if !relaunched.Load() {
		t.Fatal("Restart now did not invoke Relaunch")
	}
}

func TestSettingsUpdatesPreferencesAndSkip(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act := newTestApp(remoteSettings())
	u := updater.New(func(fn func()) { fn() }, updater.Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.1.2" },
	})
	t.Cleanup(u.Close)
	u.State = updater.PhaseAvailable
	u.Available = &updater.Release{
		Version:    "2.2.0",
		ReleaseURL: "https://example.test/v2.2.0",
		Prepare:    func(context.Context, func(int64, int64)) (updater.Prepared, error) { return &testPrepared{}, nil },
	}
	a.Updater = u
	a.GoSettings("updates")
	tt := stillTester(a.View, 1280, 900)
	for range 4 {
		tt.Frame()
	}

	// Skip hides the sidebar prompt and persists SkippedVersion.
	if err := tt.Click("Skip"); err != nil {
		t.Fatal(err)
	}
	if act.applied == nil || act.applied.SkippedVersion != "2.2.0" {
		t.Fatalf("Skip did not persist SkippedVersion: %+v", act.applied)
	}
	a.Settings = *act.applied
	u.ApplyPreferences(updater.Preferences{
		AutoCheck:      a.Settings.AutoCheckUpdates,
		AutoDownload:   a.Settings.AutoDownloadUpdates,
		Channel:        updater.Channel(a.Settings.UpdateChannel),
		SkippedVersion: a.Settings.SkippedVersion,
	})
	a.Sync()
	tt.Frame()
	if tt.HasText("Update available") || tt.HasText(locales.UpdatesSkipVersion()) || !tt.HasText(locales.UpdatesUndoSkip()) {
		t.Fatalf("expected Clear in place of Skip and no sidebar prompt: %q", tt.Texts())
	}

	// Clear restores background prompts.
	if err := tt.Click(locales.UpdatesUndoSkip()); err != nil {
		t.Fatal(err)
	}
	if act.applied.SkippedVersion != "" {
		t.Fatalf("Clear did not clear SkippedVersion: %+v", act.applied)
	}

	// Toggle automatic downloads and prereleases.
	if err := tt.Click("Download updates automatically"); err != nil {
		t.Fatal(err)
	}
	if !act.applied.AutoDownloadUpdates {
		t.Fatalf("Download updates automatically did not toggle on: %+v", act.applied)
	}
	a.Settings = *act.applied
	a.Sync()
	tt.Frame()

	if err := tt.Click(locales.UpdatesChannelRC()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(locales.UpdatesSwitchChannel()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if act.applied.UpdateChannel != mode.UpdateChannelRC {
		t.Fatalf("Update channel did not switch to rc: %+v", act.applied)
	}
	a.Settings = *act.applied
	a.Sync()
	tt.Frame()

	if err := tt.Click("Check for updates automatically"); err != nil {
		t.Fatal(err)
	}
	if act.applied.AutoCheckUpdates {
		t.Fatalf("Check for updates automatically did not toggle off: %+v", act.applied)
	}
	a.Settings = *act.applied
	a.Sync()
	tt.Frame()
	if tt.HasText(locales.UpdatesAutoDownloadTitle()) || !tt.HasText(locales.UpdatesChannelTitle()) || !a.Settings.AutoDownloadUpdates {
		t.Fatal("turning off automatic checks must only hide the download option and retain preferences")
	}
}

func TestSettingsUpdatesReadOnlyInstallOpensRelease(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act := newTestApp(mode.DefaultSettings())
	a.Settings.Mode = mode.Remote
	a.Settings.RemoteURL = "http://nas:18570"
	u := updater.New(func(fn func()) { fn() }, updater.Deps{
		Enabled:        func() bool { return false }, // e.g. Linux .deb package
		CurrentVersion: func() string { return "2.1.2" },
		CheckFallback: func(context.Context, string, updater.Channel) (*updater.Release, error) {
			return &updater.Release{Version: "2.2.0", ReleaseURL: "https://example.test/v2.2.0"}, nil
		},
	})
	t.Cleanup(u.Close)
	u.State = updater.PhaseAvailable
	u.Available = &updater.Release{Version: "2.2.0", ReleaseURL: "https://example.test/v2.2.0"}
	a.Updater = u
	a.GoSettings("updates")
	tt := stillTester(a.View, 1280, 900)
	for range 4 {
		tt.Frame()
	}

	if tt.HasText("Install update") || !tt.HasText("Release notes") {
		t.Fatalf("read-only install should show Release notes, not Install update: %q", tt.Texts())
	}
	if err := tt.Click("Release notes"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if act.openedURL != "" {
		t.Fatalf("read-only Release notes should open in-app dialog first, got URL %q", act.openedURL)
	}
	if err := tt.Click("Open on GitHub"); err != nil {
		t.Fatal(err)
	}
	if act.openedURL != "https://example.test/v2.2.0" {
		t.Fatalf("Open on GitHub opened %q", act.openedURL)
	}
}

func TestSettingsUpdatesBreakingRequiresReviewAndManualInstall(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var installed atomic.Bool
	installedCh := make(chan struct{}, 1)
	posted := make(chan func(), 16)
	a, _ := newTestApp(remoteSettings())
	a.Settings.AutoDownloadUpdates = true
	release := updater.Release{
		Version: "3.0.0",
		Notes: `<!-- amdl-release: {"schema":1,"version":"v3.0.0","level":"breaking","auto_install":false} -->
## English

Major breaking upgrade.

### Breaking Changes

- Removed legacy config v1 keys (#700).

### Upgrade & Migration

- Back up config.yaml before upgrading.
`,
		ReleaseURL: "https://example.test/v3.0.0",
		Prepare: func(context.Context, func(int64, int64)) (updater.Prepared, error) {
			installed.Store(true)
			select {
			case installedCh <- struct{}{}:
			default:
			}
			return &testPrepared{}, nil
		},
	}
	u := updater.New(func(fn func()) {
		select {
		case posted <- fn:
		default:
		}
	}, updater.Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.7.0" },
		Check: func(context.Context, updater.Channel) (*updater.Release, error) {
			fresh := release
			return &fresh, nil
		},
	})
	t.Cleanup(u.Close)
	u.ApplyPreferences(updater.Preferences{AutoCheck: true, AutoDownload: true})
	u.State = updater.PhaseAvailable
	u.Available = &release
	u.AutoInstallBlocked = true
	a.Updater = u
	a.GoSettings("updates")
	tt := stillTester(a.View, 1280, 900)
	for range 4 {
		tt.Frame()
	}

	if tt.HasText("Install update") {
		t.Fatalf("breaking update must not offer a blind Install update button: %q", tt.Texts())
	}
	if !tt.HasText("Breaking update") || !tt.HasText("Review & install") || !tt.HasText("auto-install paused") {
		t.Fatalf("expected breaking prompt, Review & install, and auto-install paused notice: %q", tt.Texts())
	}

	if err := tt.Click("Review & install"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Breaking Changes") || !tt.HasText("Auto-install paused for this breaking update. Review and install manually.") {
		t.Fatalf("expected breaking changes section and paused banner inside dialog: %q", tt.Texts())
	}
	if installed.Load() {
		t.Fatal("opening release notes must not trigger install automatically")
	}

	if err := tt.Click("Install manually"); err != nil {
		t.Fatal(err)
	}
	select {
	case finishCheck := <-posted:
		finishCheck()
	case <-time.After(2 * time.Second):
		t.Fatal("pre-install check did not finish")
	}
	select {
	case <-installedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("clicking Install manually did not start installation")
	}
	for {
		select {
		case fn := <-posted:
			fn()
		default:
			tt.Frame()
			return
		}
	}
}

func TestSettingsUpdatesChannelSelectorPlatformVisibilityAndLocking(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// Supported platform (darwin/arm64): shows Stable, RC, Main and switches cleanly.
	a, act := newTestApp(remoteSettings())
	u := updater.New(func(fn func()) { fn() }, updater.Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.8.1" },
		GOOS:           "darwin",
		GOARCH:         "arm64",
	})
	t.Cleanup(u.Close)
	a.Updater = u
	a.GoSettings("updates")
	tt := stillTester(a.View, 1280, 900)
	defer tt.Close()
	for range 4 {
		tt.Frame()
	}

	if !tt.HasText(locales.UpdatesChannelStable()) || !tt.HasText(locales.UpdatesChannelRC()) || !tt.HasText(locales.UpdatesChannelMain()) {
		t.Fatalf("expected all 3 channels on darwin/arm64: %q", tt.Texts())
	}
	if !tt.HasText(locales.UpdatesAutoCheckHelp()) {
		t.Fatalf("expected 2h stable auto-check help: %q", tt.Texts())
	}
	if err := tt.Click(locales.UpdatesChannelMain()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(locales.UpdatesSwitchChannel()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if act.applied == nil || act.applied.UpdateChannel != mode.UpdateChannelMain {
		t.Fatalf("expected update_channel=main, got %+v", act.applied)
	}
	a.Settings = *act.applied
	u.ApplyPreferences(updater.Preferences{AutoCheck: true, Channel: updater.ChannelMain})
	a.Sync()
	tt.Frame()
	if !tt.HasText(locales.UpdatesAutoCheckHelpMain()) || !tt.HasText(locales.UpdatesChannelMainHelp()) {
		t.Fatalf("expected Main 15m and channel help: %q", tt.Texts())
	}

	// A ready Main update can be superseded without first restarting it.
	u.Available = &updater.Release{Version: "2.8.2-main.763.g4da745a4"}
	u.State = updater.PhaseReadyToRestart
	u.Installed = u.Available.Version
	a.Sync()
	tt.Frame()
	if !tt.HasText(locales.UpdatesCancel()) || !tt.HasText(locales.UpdatesChannelRestartHelp()) {
		t.Fatal("missing pending update actions")
	}
	act.applied = nil
	if err := tt.Click(locales.UpdatesChannelStable()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if act.applied == nil || act.applied.UpdateChannel != mode.UpdateChannelStable {
		t.Fatal("could not switch away from Main")
	}
	a.Settings = *act.applied
	u.ApplyPreferences(updater.Preferences{AutoCheck: true, Channel: updater.ChannelStable})
	a.Sync()
	tt.Frame()
	if tt.HasText(locales.UpdatesRestartNow()) || !tt.HasText(locales.UpdatesAutoCheckHelp()) {
		t.Fatal("stale Main update after switching")
	}

	// Cancelling independently persists the skip and leaves the channel alone.
	u.Available = &updater.Release{Version: "2.8.2"}
	u.State = updater.PhaseReadyToRestart
	u.Installed = u.Available.Version
	a.Sync()
	tt.Frame()
	act.applied = nil
	if err := tt.Click(locales.UpdatesCancel()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if act.applied == nil || act.applied.SkippedVersion != "2.8.2" || act.applied.UpdateChannel != mode.UpdateChannelStable || tt.HasText(locales.UpdatesRestartNow()) {
		t.Fatal("cancel did not clear the pending restart and persist the skip")
	}

	// Unsupported platform (windows/amd64): Main is hidden.
	aWin, _ := newTestApp(remoteSettings())
	uWin := updater.New(func(fn func()) { fn() }, updater.Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.8.1" },
		GOOS:           "windows",
		GOARCH:         "amd64",
	})
	t.Cleanup(uWin.Close)
	aWin.Updater = uWin
	aWin.GoSettings("updates")
	ttWin := stillTester(aWin.View, 1280, 900)
	defer ttWin.Close()
	for range 4 {
		ttWin.Frame()
	}
	if ttWin.HasText(locales.UpdatesChannelMain()) {
		t.Fatalf("Main channel must be hidden on windows/amd64: %q", ttWin.Texts())
	}
	if !ttWin.HasText(locales.UpdatesChannelStable()) || !ttWin.HasText(locales.UpdatesChannelRC()) {
		t.Fatalf("expected Stable and RC on windows/amd64: %q", ttWin.Texts())
	}
}

func TestSettingsUpdatesMainBuildCommitLinkWaitingAndReadOnlyPackage(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// 1. Running Main build subscribed to Stable: shows clickable Main · shortSHA + waiting hint.
	a, act := newTestApp(remoteSettings())
	u := updater.New(func(fn func()) { fn() }, updater.Deps{
		Enabled:        func() bool { return false }, // e.g. read-only Linux .deb
		CurrentVersion: func() string { return "2.8.2-main.763.g4da745a4" },
		GOOS:           "linux",
		GOARCH:         "amd64",
		CheckFallback:  func(context.Context, string, updater.Channel) (*updater.Release, error) { return nil, nil },
	})
	t.Cleanup(u.Close)
	u.ApplyPreferences(updater.Preferences{AutoCheck: true, Channel: updater.ChannelStable})
	a.Updater = u
	a.GoSettings("updates")
	tt := stillTester(a.View, 1280, 900)
	defer tt.Close()
	for range 4 {
		tt.Frame()
	}

	if !tt.HasText("Main · 4da745a4") || !tt.HasText(locales.UpdatesWaitingForChannel(locales.UpdatesChannelStable())) {
		t.Fatalf("expected running Main label and waiting hint: %q", tt.Texts())
	}
	if err := tt.Click("Main · 4da745a4"); err != nil {
		t.Fatal(err)
	}
	if act.openedURL != "https://github.com/AMDL-Web/apple-music-downloader/commit/4da745a4" {
		t.Fatalf("clicking running Main build opened %q", act.openedURL)
	}

	// 2. Read-only .deb on Main channel receives a newer Main build with direct archive URL + commit link (no fake GitHub Release).
	dlURL := "https://amdl.dev/updates/desktop/builds/560fe9bf/amdl-desktop-2.8.2-rc.1.main.766.g560fe9bf-linux-amd64.tar.gz"
	commitURL := "https://github.com/AMDL-Web/apple-music-downloader/commit/560fe9bf"
	a.Settings.UpdateChannel = mode.UpdateChannelMain
	u.ApplyPreferences(updater.Preferences{AutoCheck: true, Channel: updater.ChannelMain})
	u.State = updater.PhaseAvailable
	u.Available = &updater.Release{
		Version:     "2.8.2-rc.1.main.766.g560fe9bf",
		CommitURL:   commitURL,
		DownloadURL: dlURL,
	}
	a.Sync()
	tt.Frame()

	if !tt.HasText(locales.UpdatesAvailableDownload("Main · 560fe9bf")) || !tt.HasText(locales.UpdatesDownloadPackage()) || !tt.HasText(locales.UpdatesViewCommit()) {
		t.Fatalf("expected direct package download and View commit for read-only Main update: %q", tt.Texts())
	}
	act.openedURL = ""
	if err := tt.Click(locales.UpdatesDownloadPackage()); err != nil {
		t.Fatal(err)
	}
	if act.openedURL != dlURL {
		t.Fatalf("Download package opened %q, want %q", act.openedURL, dlURL)
	}
	act.openedURL = ""
	if err := tt.Click(locales.UpdatesViewCommit()); err != nil {
		t.Fatal(err)
	}
	if act.openedURL != commitURL {
		t.Fatalf("View commit opened %q, want %q", act.openedURL, commitURL)
	}
}

func TestSettingsUpdatesDevBuildKeepsPreferencesAndSkipsWaiting(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act := newTestApp(remoteSettings())
	u := updater.New(func(fn func()) { fn() }, updater.Deps{
		Enabled:        func() bool { return false },
		CurrentVersion: func() string { return "dev" },
		GOOS:           "linux",
		GOARCH:         "amd64",
	})
	t.Cleanup(u.Close)
	a.Updater = u
	a.GoSettings("updates")
	tt := stillTester(a.View, 1280, 900)
	defer tt.Close()
	for range 4 {
		tt.Frame()
	}

	if !tt.HasText("AMDL dev") || !tt.HasText(locales.UpdatesDevUnavailable()) {
		t.Fatalf("dev build status missing: %q", tt.Texts())
	}
	if tt.HasText(locales.UpdatesWaitingForChannel(locales.UpdatesChannelStable())) {
		t.Fatalf("dev build must not show lower-channel waiting message: %q", tt.Texts())
	}
	if err := tt.Click(locales.UpdatesChannelRC()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(locales.UpdatesSwitchChannel()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if act.applied == nil || act.applied.UpdateChannel != mode.UpdateChannelRC {
		t.Fatalf("dev build channel switch did not persist: %+v", act.applied)
	}
}

func TestSettingsUpdatesChannelConfirmation(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act := newTestApp(remoteSettings())
	a.Settings.UpdateChannel = mode.UpdateChannelStable
	u := updater.New(func(fn func()) { fn() }, updater.Deps{GOOS: "linux", GOARCH: "amd64"})
	t.Cleanup(u.Close)
	a.Updater = u
	a.GoSettings("updates")
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	for _, choice := range []struct{ label, warning string }{
		{locales.UpdatesChannelRC(), locales.UpdatesChannelRCWarning()},
		{locales.UpdatesChannelMain(), locales.UpdatesChannelMainWarning()},
	} {
		click(choice.label)
		if act.applied != nil || !tt.HasText(choice.warning) {
			t.Fatalf("%s changed before warning was accepted", choice.label)
		}
		click(locales.ActionCancel())
		if act.applied != nil || tt.HasText(choice.warning) || u.Channel() != updater.ChannelStable {
			t.Fatal("cancel must keep the original channel")
		}
	}
	click(locales.UpdatesChannelMain())
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if act.applied != nil || tt.HasText(locales.UpdatesChannelMainWarning()) {
		t.Fatal("Escape must dismiss the warning without applying")
	}
	click(locales.UpdatesChannelMain())
	click(locales.UpdatesSwitchChannel())
	if act.applied == nil || act.applied.UpdateChannel != mode.UpdateChannelMain {
		t.Fatal("confirmed Main was not applied")
	}
	a.Settings = *act.applied
	u.ApplyPreferences(updater.Preferences{Channel: updater.ChannelMain})
	a.Sync()
	tt.Frame()
	act.applied = nil
	click(locales.UpdatesChannelRC())
	if act.applied != nil || !tt.HasText(locales.UpdatesChannelRCWarning()) {
		t.Fatal("switching from Main to RC also needs confirmation")
	}
	// A concurrent channel probe must not be overridden by a stale confirmation.
	u.Switching = updater.ChannelStable
	a.SyncUpdater()
	tt.Frame()
	click(locales.UpdatesSwitchChannel())
	if act.applied != nil {
		t.Fatal("stale confirmation overrode a channel probe")
	}
	u.Switching = ""
	u.State = updater.PhaseIdle
	a.SyncUpdater()
	tt.Frame()
	click(locales.UpdatesChannelStable())
	if act.applied == nil || act.applied.UpdateChannel != mode.UpdateChannelStable || tt.HasText(locales.UpdatesSwitchChannel()) {
		t.Fatal("returning to Stable should apply immediately")
	}
}

func TestSettingsUpdatesRetryPreservesIntent(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, tc := range []struct {
		name            string
		dialog, install bool
	}{
		{"settings check", false, false},
		{"dialog check", true, false},
		{"dialog install", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posted := make(chan func(), 4)
			var checks, installs atomic.Int32
			install := func(context.Context, func(int64, int64)) (updater.Prepared, error) {
				installs.Add(1)
				return &testPrepared{}, nil
			}
			u := updater.New(func(fn func()) { posted <- fn }, updater.Deps{
				Enabled:        func() bool { return true },
				CurrentVersion: func() string { return "2.8.0" },
				Check: func(context.Context, updater.Channel) (*updater.Release, error) {
					if checks.Add(1) == 1 {
						return nil, context.DeadlineExceeded
					}
					return &updater.Release{Version: "2.8.5", Prepare: install}, nil
				},
			})
			defer u.Close()
			u.State = updater.PhaseAvailable
			u.Available = &updater.Release{Version: "2.8.1", Prepare: install}
			a, _ := newTestApp(remoteSettings())
			a.Updater = u
			a.GoSettings("updates")
			tt := stillTester(a.View, 1280, 900)
			defer tt.Close()
			if tc.dialog {
				a.OpenUpdateNotes()
			}
			tt.Frame()
			deliver := func() {
				t.Helper()
				select {
				case fn := <-posted:
					fn()
					a.SyncUpdater()
					tt.Frame()
				case <-time.After(3 * time.Second):
					t.Fatal("no updater result")
				}
			}
			if tc.install {
				u.Install()
			} else {
				u.CheckNow() // Menu check with an existing offer.
			}
			deliver()
			if err := tt.Click(locales.ActionTryAgain()); err != nil {
				t.Fatal(err)
			}
			deliver()
			if tc.install {
				deliver()
				if u.Installed != "2.8.5" || installs.Load() != 1 {
					t.Fatalf("retry installed %q %d times", u.Installed, installs.Load())
				}
			} else if u.State != updater.PhaseAvailable || u.Available.Version != "2.8.5" || installs.Load() != 0 {
				t.Fatalf("retrying a menu check must only show the new offer, phase=%v installs=%d", u.State, installs.Load())
			}
		})
	}
}

type testPrepared struct {
	commits, discards int
	err               error
}

func (p *testPrepared) Commit() error  { p.commits++; return p.err }
func (p *testPrepared) Discard() error { p.discards++; return nil }

func TestSettingsUpdatesDisableOnlyOlderChannel(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := remoteSettings()
	s.UpdateChannel = mode.UpdateChannelMain
	a, act := newTestApp(s)
	posted := make(chan func(), 6)
	now := time.Now()
	var older atomic.Value
	older.Store(updater.ChannelRC)
	u := updater.New(func(f func()) { posted <- f }, updater.Deps{
		GOOS: "linux", GOARCH: "amd64",
		Now:            func() time.Time { return now },
		CurrentVersion: func() string { return "2.8.2-main.789.g79b896c4" },
		Probe: func(ctx context.Context, current string, ch updater.Channel) (*updater.Release, error) {
			if ch == older.Load().(updater.Channel) {
				return nil, updater.ErrOlderChannel
			}
			return nil, nil
		},
	})
	t.Cleanup(u.Close)
	u.ApplyPreferences(updater.Preferences{Channel: updater.ChannelMain})
	u.State = updater.PhaseReadyToRestart
	u.Installed = "2.8.2-main.790.g55e90bde"
	u.Available = &updater.Release{Version: u.Installed}
	a.Updater = u
	a.GoSettings("updates")
	tt := stillTester(a.View, 1280, 900)
	defer tt.Close()
	for range 5 {
		tt.Frame()
	}
	deliver := func() {
		t.Helper()
		select {
		case f := <-posted:
			f()
			a.SyncUpdater()
			tt.Frame()
		case <-time.After(3 * time.Second):
			t.Fatal("visible choices were not checked")
		}
	}
	check := func(blocked, available string) {
		t.Helper()
		deliver()
		deliver()
		for _, l := range []string{blocked, available, locales.UpdatesChannelMain()} {
			n, ok := tt.AccessByRole(ui.RoleRadio, l)
			if !ok || n.Disabled != (l == blocked) {
				t.Fatalf("channel %q found=%v disabled=%v; blocked=%q", l, ok, n.Disabled, blocked)
			}
			if l == blocked {
				tt.ClickAt(n.Bounds.Center())
				tt.Frame()
			}
		}
		if act.applied != nil || u.Switching != "" || tt.HasText(locales.UpdatesSwitchChannel()) || u.State != updater.PhaseReadyToRestart {
			t.Fatal("disabled choice changed the pending update or opened confirmation")
		}
	}
	check(locales.UpdatesChannelRC(), locales.UpdatesChannelStable())
	older.Store(updater.ChannelStable)
	now = now.Add(updater.ChannelRefreshInterval)
	tt.Advance(updater.ChannelRefreshInterval)
	tt.Frame()
	check(locales.UpdatesChannelStable(), locales.UpdatesChannelRC())
	if err := tt.Click(locales.UpdatesChannelRC()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText(locales.UpdatesSwitchChannel()) {
		t.Fatal("available RC cannot be selected")
	}
}
