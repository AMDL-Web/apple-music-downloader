package ui

import (
	"context"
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
	installGate := make(chan struct{})
	u := updater.New(post, updater.Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.1.2" },
		Check: func(context.Context) (*updater.Release, error) {
			return &updater.Release{
				Version: "2.2.0",
				Notes: `<!-- amdl-release: {"schema":1,"version":"v2.2.0","level":"standard","auto_install":true} -->
## English

AMDL 2.2.0 improves playback.

### New Features

- Faster queue downloads (#123).

---

## 简体中文

AMDL 2.2.0 优化了播放体验。

### 新功能

- 更快的队列下载（#123）。
`,
				ReleaseURL: "https://github.com/AMDL-Web/apple-music-downloader/releases/tag/v2.2.0",
				Install: func(_ context.Context, progress func(downloaded, total int64)) error {
					progress(2<<20, 4<<20)
					<-installGate
					progress(4<<20, 4<<20)
					return nil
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

	if err := tt.Click("Install update"); err != nil {
		t.Fatal(err)
	}
	drain(tt, func() bool { return tt.HasText("Cancel") })

	close(installGate)
	drain(tt, func() bool { return tt.HasText("Restart now") })

	if !tt.HasText("Update ready") {
		t.Fatalf("expected sidebar ready prompt: %q", tt.Texts())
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
		Install:    func(context.Context, func(int64, int64)) error { return nil },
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
		Prereleases:    a.Settings.IncludePrereleases,
		SkippedVersion: a.Settings.SkippedVersion,
	})
	a.Sync()
	tt.Frame()
	if tt.HasText("Update available") || !tt.HasText("Skipped v2.2.0 for background checks") {
		t.Fatalf("expected sidebar prompt hidden and skip row shown: %q", tt.Texts())
	}

	// Clear restores background prompts.
	if err := tt.Click("Clear"); err != nil {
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

	if err := tt.Click("Include prereleases"); err != nil {
		t.Fatal(err)
	}
	if !act.applied.IncludePrereleases {
		t.Fatalf("Include prereleases did not toggle on: %+v", act.applied)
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
	if tt.HasText(locales.UpdatesAutoDownloadTitle()) || !tt.HasText(locales.UpdatesPrereleasesTitle()) || !a.Settings.AutoDownloadUpdates {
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
		CheckFallback: func(context.Context, string, bool) (*updater.Release, error) {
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
	u := updater.New(func(fn func()) {
		select {
		case posted <- fn:
		default:
		}
	}, updater.Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.7.0" },
	})
	t.Cleanup(u.Close)
	u.ApplyPreferences(updater.Preferences{AutoCheck: true, AutoDownload: true})
	u.State = updater.PhaseAvailable
	u.Available = &updater.Release{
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
		Install: func(context.Context, func(int64, int64)) error {
			installed.Store(true)
			select {
			case installedCh <- struct{}{}:
			default:
			}
			return nil
		},
	}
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
