package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestSetupContainmentBlocksGlobalShortcutsAndSidebar(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	s := mode.DefaultSettings()
	a, act, tt, _, _ := setupApp(t, s, mode.Standalone)
	defer tt.Close()
	a.Store.Server.Accounts = []client.Account{{
		ID:      "acc-1",
		Name:    "user@icloud.com",
		Region:  "us",
		Enabled: true,
		State:   client.AccountActive,
	}}
	a.Sync()
	tt.Frame()

	if !a.SetupBlocksNavigation() {
		t.Fatalf("expected SetupBlocksNavigation=true during first-run setup")
	}

	keys := []struct {
		name string
		mods ui.Modifiers
		key  ui.Key
	}{
		{"Cmd+L", ui.Cmd, ui.KeyL},
		{"Cmd+1", ui.Cmd, ui.Key1},
		{"Cmd+2", ui.Cmd, ui.Key2},
		{"Cmd+3", ui.Cmd, ui.Key3},
		{"Cmd+,", ui.Cmd, ui.KeyComma},
		{"SidebarToggle", sidebarMods, ui.KeyS},
	}
	for _, tc := range keys {
		tt.Key(tc.mods, tc.key)
		tt.Frame()
		if a.Screen != ScreenSetup {
			t.Fatalf("%s left ScreenSetup: got %v", tc.name, a.Screen)
		}
		if a.Settings.HideSidebar {
			t.Fatalf("%s mutated HideSidebar during ScreenSetup", tc.name)
		}
		if act.applied != nil {
			t.Fatalf("%s called ApplySettings during ScreenSetup: %+v", tc.name, act.applied)
		}
	}

	// Re-opened setup (configured, !first) also ignores global shortcuts and
	// sidebarToggleAction (both desktop and tablet drawer) while keeping Escape.
	reopenSettings := remoteSettings()
	a2, act2 := newTestApp(reopenSettings)
	a2.Screen = ScreenSettings
	a2.OpenSetup(mode.Remote)
	tt2 := stillTester(a2.View, 900, 800) // tablet width
	defer tt2.Close()

	if a2.SetupBlocksNavigation() {
		t.Fatalf("expected unlocked re-opened setup not to block external navigation")
	}
	for _, tc := range keys {
		tt2.Key(tc.mods, tc.key)
		tt2.Frame()
		if a2.Screen != ScreenSetup {
			t.Fatalf("re-opened setup: %s left ScreenSetup: got %v", tc.name, a2.Screen)
		}
	}
	a2.sidebarToggleAction()
	if a2.sig.drawerOpen.Peek() {
		t.Fatalf("sidebarToggleAction opened tablet drawer while ScreenSetup was active")
	}
	a2.ToggleSidebar()
	if a2.Settings.HideSidebar || act2.applied != nil {
		t.Fatalf("ToggleSidebar mutated HideSidebar while ScreenSetup was active")
	}

	// Escape still closes re-opened setup cleanly to a.su.back.
	tt2.Key(0, ui.KeyEscape)
	tt2.Frame()
	if a2.Screen != ScreenSettings {
		t.Fatalf("Escape on re-opened setup: got %v, want ScreenSettings", a2.Screen)
	}

	// Once out of ScreenSetup, global shortcuts work normally again.
	tt2.Key(ui.Cmd, ui.Key2)
	tt2.Frame()
	if a2.Screen != ScreenQueue {
		t.Fatalf("Cmd+2 after leaving setup: got %v, want ScreenQueue", a2.Screen)
	}
}

func TestSetupContainmentBlocksRoutingDuringFirstRunAndLockedUpgrade(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	assertBlocked := func(t *testing.T, label string, a *App, act *fakeActions) {
		t.Helper()
		if !a.SetupBlocksNavigation() {
			t.Fatalf("%s: expected SetupBlocksNavigation=true", label)
		}
		a.Go(ScreenHome)
		a.Go(ScreenQueue)
		a.goScreen(ScreenLibrary, false)
		a.FocusField()
		a.GoSettings("updates")
		a.push(ScreenAlbum)
		a.OpenJob("job-1")
		a.ToggleSidebar()
		a.sidebarToggleAction()

		if a.Screen != ScreenSetup {
			t.Fatalf("%s: routing call escaped ScreenSetup to %v", label, a.Screen)
		}
		if a.Settings.HideSidebar || act.applied != nil {
			t.Fatalf("%s: sidebar toggle mutated settings during containment", label)
		}
		if a.set.pinSet {
			t.Fatalf("%s: blocked GoSettings mutated pinned settings section", label)
		}
		if a.Store.DetailID != "" {
			t.Fatalf("%s: blocked OpenJob opened detail %q", label, a.Store.DetailID)
		}
	}

	t.Run("first-run empty mode", func(t *testing.T) {
		a, act := newTestApp(mode.DefaultSettings())
		a.Store.ApplySnapshot(client.DownloadList{
			Downloads: []domain.Job{{ID: "job-1", Type: "album", Status: domain.JobCompleted, Title: "Album"}},
		})
		a.OpenSetup(mode.Standalone)
		assertBlocked(t, "first-run empty mode", a, act)
	})

	t.Run("OpenFirstSetup with Standalone mode already set", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		a, act := newTestApp(s)
		a.OpenFirstSetup()
		assertBlocked(t, "OpenFirstSetup", a, act)
	})

	t.Run("locked upgrade wizard running", func(t *testing.T) {
		a, act := newTestApp(remoteSettings())
		a.Store.Upgrades.Loaded = true
		a.Store.Upgrades.Tools = []client.UpgradeTool{{
			ID:    client.UpgradeToolFaststartM4A,
			State: client.UpgradeStateRunning,
		}}
		a.OpenUpgradeToolGuide(client.UpgradeToolFaststartM4A, false)
		assertBlocked(t, "locked running upgrade", a, act)
	})

	t.Run("locked upgrade wizard done", func(t *testing.T) {
		a, act := newTestApp(remoteSettings())
		a.Store.Upgrades.Loaded = true
		a.Store.Upgrades.Tools = []client.UpgradeTool{{
			ID:    client.UpgradeToolALACToFLAC,
			State: client.UpgradeStateDone,
		}}
		a.OpenUpgradeToolGuide(client.UpgradeToolALACToFLAC, false)
		assertBlocked(t, "locked done upgrade", a, act)
	})

	t.Run("locked legacy upgrade busy", func(t *testing.T) {
		a, act := newTestApp(remoteSettings())
		a.OpenUpgradePipeline(&mode.LegacyWrapper{HasWrapperDir: true}, false, false)
		a.su.upgradeBusy = true
		assertBlocked(t, "locked legacy busy", a, act)
	})
}

func TestSetupAuthorizedExitsRunHooksAndLeaveSetup(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	t.Run("finishFirstSetup runs MarkBrowserSetupDone and navigates to Home", func(t *testing.T) {
		a, _ := newTestApp(mode.DefaultSettings())
		marked := false
		a.MarkBrowserSetupDone = func() { marked = true }
		a.OpenFirstSetup()

		a.finishFirstSetup()
		if !marked {
			t.Fatalf("expected MarkBrowserSetupDone to run on finishFirstSetup")
		}
		if a.Screen != ScreenHome {
			t.Fatalf("expected ScreenHome after finishFirstSetup, got %v", a.Screen)
		}
		if a.SetupBlocksNavigation() {
			t.Fatalf("expected SetupBlocksNavigation=false after leaving setup")
		}
	})

	t.Run("closeSetup returns to su.back", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.Screen = ScreenQueue
		a.OpenSetup(mode.Remote)

		a.closeSetup()
		if a.Screen != ScreenQueue {
			t.Fatalf("expected ScreenQueue after closeSetup, got %v", a.Screen)
		}
	})

	t.Run("leaveUpgradeGuide clears pipeline and exits first-run welcome", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.OpenReleaseWelcome(false, true)
		if !a.SetupBlocksNavigation() {
			t.Fatalf("expected first-run release welcome to block external navigation")
		}

		a.leaveUpgradeGuide()
		if a.Screen != ScreenHome {
			t.Fatalf("expected ScreenHome after leaveUpgradeGuide, got %v", a.Screen)
		}
		if a.upgradePipelineActive() {
			t.Fatalf("expected upgrade pipeline to be cleared after leaveUpgradeGuide")
		}
	})

	t.Run("finishWelcomeToSettings opens requested settings section from first-run welcome", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.OpenReleaseWelcome(false, true)

		a.finishWelcomeToSettings("music_video")
		if a.Screen != ScreenSettings {
			t.Fatalf("expected ScreenSettings after finishWelcomeToSettings, got %v", a.Screen)
		}
		if a.set.pin != "music_video" {
			t.Fatalf("expected pinned section music_video, got %q", a.set.pin)
		}
	})

	t.Run("Escape blocked on locked upgrade wizard even when first is false", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.Store.Upgrades.Loaded = true
		a.Store.Upgrades.Tools = []client.UpgradeTool{{
			ID:    client.UpgradeToolFaststartM4A,
			State: client.UpgradeStateRunning,
		}}
		a.Screen = ScreenSettings
		a.OpenUpgradeToolGuide(client.UpgradeToolFaststartM4A, false)
		tt := stillTester(a.View, 1280, 800)
		defer tt.Close()

		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if a.Screen != ScreenSetup {
			t.Fatalf("Escape left locked upgrade wizard: got %v", a.Screen)
		}
	})

	t.Run("WatchChrome notifies when setup containment changes", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.Store.Upgrades.Loaded = true
		a.Store.Upgrades.Tools = []client.UpgradeTool{{
			ID:    client.UpgradeToolFaststartM4A,
			State: client.UpgradeStateIdle,
		}}
		a.OpenUpgradeToolGuide(client.UpgradeToolFaststartM4A, false)

		calls := 0
		tt := stillTester(func() {
			a.View()
			a.WatchChrome(func() { calls++ })
		}, 1280, 800)
		defer tt.Close()

		before := calls
		a.Store.Upgrades.Tools[0].State = client.UpgradeStateRunning
		a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyServer})
		tt.Frame()
		if calls <= before {
			t.Fatalf("expected WatchChrome to fire when upgrade wizard became locked (calls=%d, before=%d)", calls, before)
		}
	})
}
