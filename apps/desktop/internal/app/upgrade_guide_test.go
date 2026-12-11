package app

import (
	"log/slog"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/internal/updater"
)

func newInitialScreenTestApp(t *testing.T, s mode.Settings, version string) *App {
	t.Helper()
	dir := t.TempDir()
	noopPost := func(fn func()) { fn() }
	st := store.New(noopPost, nil)
	up := updater.New(noopPost, updater.DemoDeps(version))
	a := &App{
		headless: &headlessLoop{},
		log:      slog.New(slog.DiscardHandler),
		dirs:     mode.Dirs{Data: dir, Cache: dir, Music: dir},
		settings: s,
		store:    st,
		updater:  up,
		view: &appui.App{
			Store:      st,
			Settings:   s,
			Updater:    up,
			AppVersion: version,
		},
	}
	a.view.Act = a
	return a
}

func TestApplyInitialScreenOpensWelcomeBeforeHomeAfterUpdate(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	t.Run("upgrading existing install lands on ScreenSetup frame 1", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		s.V24UpgradeDismissed = true

		a := newInitialScreenTestApp(t, s, "2.5.0")
		a.applyInitialScreen()

		if a.view.Screen != appui.ScreenSetup {
			t.Fatalf("expected frame-1 ScreenSetup after update, got %v", a.view.Screen)
		}
		if !a.welcomeBoot || a.pendingUpgrade {
			t.Fatalf("expected welcomeBoot=true pendingUpgrade=false, got welcome=%v pending=%v", a.welcomeBoot, a.pendingUpgrade)
		}
	})

	t.Run("pending relaunch welcome flag overrides seen minor", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		s.V24UpgradeDismissed = true
		s.LastSeenVersion = "2.5"
		s.PendingWelcomeVersion = "2.5"

		a := newInitialScreenTestApp(t, s, "2.5.0")
		a.applyInitialScreen()

		if a.view.Screen != appui.ScreenSetup || !a.welcomeBoot {
			t.Fatalf("expected relaunch welcome to open ScreenSetup, screen=%v welcomeBoot=%v", a.view.Screen, a.welcomeBoot)
		}
	})

	t.Run("already seen 2.5 launch goes straight to ScreenHome", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		s.V24UpgradeDismissed = true
		s.LastSeenVersion = "2.5"

		a := newInitialScreenTestApp(t, s, "2.5.0")
		a.applyInitialScreen()

		if a.view.Screen != appui.ScreenHome || a.welcomeBoot {
			t.Fatalf("expected ScreenHome after 2.5 already seen, screen=%v welcomeBoot=%v", a.view.Screen, a.welcomeBoot)
		}
	})

	t.Run("fresh install records LastSeenVersion so next launch skips update welcome", func(t *testing.T) {
		a := newInitialScreenTestApp(t, mode.DefaultSettings(), "2.5.0")
		a.applyInitialScreen()

		if a.view.Screen != appui.ScreenSetup || a.welcomeBoot {
			t.Fatalf("expected fresh setup screen without welcomeBoot, screen=%v welcomeBoot=%v", a.view.Screen, a.welcomeBoot)
		}
		if a.settings.LastSeenVersion != "2.5" {
			t.Fatalf("expected fresh install to stamp LastSeenVersion=2.5, got %q", a.settings.LastSeenVersion)
		}
		loaded, err := mode.LoadSettings(a.dirs.Data)
		if err != nil {
			t.Fatalf("load saved settings: %v", err)
		}
		if loaded.LastSeenVersion != "2.5" {
			t.Fatalf("expected persisted LastSeenVersion=2.5, got %q", loaded.LastSeenVersion)
		}
	})
}
