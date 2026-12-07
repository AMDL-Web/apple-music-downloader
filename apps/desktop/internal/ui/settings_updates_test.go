package ui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/updater"
)

func TestSettingsUpdatesInstallAndRestartFlow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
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
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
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
			time.Sleep(5 * time.Millisecond)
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
				Version:    "2.2.0",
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
	if err := tt.Click("Release notes"); err != nil {
		t.Fatal(err)
	}
	if act.openedURL != "https://github.com/AMDL-Web/apple-music-downloader/releases/tag/v2.2.0" {
		t.Fatalf("Release notes opened %q", act.openedURL)
	}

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

	if tt.HasText("Install update") || !tt.HasText("Open release") {
		t.Fatalf("read-only install should show Open release, not Install update: %q", tt.Texts())
	}
	if err := tt.Click("Open release"); err != nil {
		t.Fatal(err)
	}
	if act.openedURL != "https://example.test/v2.2.0" {
		t.Fatalf("Open release opened %q", act.openedURL)
	}
}

func TestSettingsUpdatesFailedCheckShowsFriendlyError(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var mu sync.Mutex
	var pending []func()
	post := func(fn func()) {
		mu.Lock()
		pending = append(pending, fn)
		mu.Unlock()
	}

	a, act := newTestApp(remoteSettings())
	u := updater.New(post, updater.Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.2.0-rc.2" },
		Check: func(context.Context) (*updater.Release, error) {
			return nil, errors.New("mygo: checking for updates: GET https://github.com/AMDL-Web/apple-music-downloader/releases/latest/download/update-darwin-arm64.json: 404 Not Found")
		},
	})
	t.Cleanup(u.Close)
	a.Updater = u
	a.GoSettings("updates")
	tt := stillTester(a.View, 1280, 900)
	for range 4 {
		tt.Frame()
	}

	if err := tt.Click("Check for updates"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		fns := pending
		pending = nil
		mu.Unlock()
		for _, fn := range fns {
			fn()
		}
		if len(fns) > 0 {
			a.Sync()
		}
		tt.Frame()
		if tt.HasText("Try again") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	texts := strings.Join(tt.Texts(), "\n")
	if strings.Contains(texts, "mygo:") || strings.Contains(texts, "https://") {
		t.Fatalf("raw updater error leaked to UI:\n%s", texts)
	}
	if !tt.HasText("Enable Include prereleases") || !tt.HasText("Releases") {
		t.Fatalf("expected friendly prerelease 404 hint and Releases button, got:\n%s", texts)
	}
	if err := tt.Click("Releases"); err != nil {
		t.Fatal(err)
	}
	if act.openedURL != "https://github.com/AMDL-Web/apple-music-downloader/releases" {
		t.Fatalf("Releases opened %q", act.openedURL)
	}
}
