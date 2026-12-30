package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shellcache"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestHydratedSidebarLibraryAppearsOnFrame0WithoutPopInOrPrematureRedirect(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, _ := newTestApp(prefs)
	a.Store.HydrateShell(shellcache.ScopeSnapshot{
		HasAccounts:    true,
		LibraryVisible: true,
	})
	a.Screen = ScreenLibrary

	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	if !tt.HasText(locales.NavLibrary()) {
		t.Fatal("expected sidebar Library item on frame 0 from hydrated shell snapshot")
	}
	if a.Screen != ScreenLibrary {
		t.Fatalf("screen redirected to %v before authoritative accounts arrived", a.Screen)
	}

	// Authoritative empty account list removes Library and redirects home.
	a.Store.Server.Accounts = []client.Account{}
	a.Sync()
	tt.Frame()
	tt.Frame()
	if a.Screen != ScreenHome || tt.HasText(locales.NavLibrary()) {
		t.Fatalf("after authoritative empty accounts: screen=%v hasLibrary=%v", a.Screen, tt.HasText(locales.NavLibrary()))
	}
}

func TestReadOnlyUpdaterHintShowsOnFrame0AndClearsWhenUpToDateOrSkipped(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	prefs.UpdateChannel = mode.UpdateChannelStable
	a, _ := newTestApp(prefs)
	a.AppVersion = "v2.8.2"
	deps := updater.DemoDeps("v2.8.2")
	u := updater.New(func(fn func()) { fn() }, deps)
	u.ApplyPreferences(updater.Preferences{Channel: updater.ChannelStable})
	a.Updater = u
	a.UpdaterHint = &shellcache.UpdaterHint{
		AppVersion: "v2.8.2",
		Channel:    mode.UpdateChannelStable,
		Version:    "v2.9.0",
	}

	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	if !tt.HasText(locales.SidebarUpdateAvailable()) || !tt.HasText("v2.9.0") {
		t.Fatal("expected cached read-only update card on frame 0")
	}
	if u.Available != nil {
		t.Fatal("cached hint must never inject into Updater.Available")
	}

	// Skipping the version immediately hides the read-only hint.
	u.ApplyPreferences(updater.Preferences{Channel: updater.ChannelStable, SkippedVersion: "v2.9.0"})
	a.SyncUpdater()
	tt.Frame()
	if tt.HasText(locales.SidebarUpdateAvailable()) {
		t.Fatal("skipped version must hide cached update hint")
	}
}

func TestConnGraceDelaysTransientYellowWarningWithoutHidingErrorsOrAccountAlerts(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, act := newTestApp(prefs)
	act.starting = true
	a.Store.Conn = client.ConnState{Phase: client.Connecting}
	a.BeginConnGrace(time.Second)

	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	if st := a.serverState(); st.Tone != toneNeutral {
		t.Fatalf("during startup grace tone = %v, want toneNeutral", st.Tone)
	}

	// Hydrated account issue surfaces immediately during grace instead of false calm.
	a.Store.HydrateShell(shellcache.ScopeSnapshot{
		HasAccounts:   true,
		AccountHealth: shellcache.AccountHealthHint{Issue: "needs_login"},
	})
	if st := a.serverState(); st.Tone != toneWait || st.Word != locales.SidebarAccountNeedsLogin() {
		t.Fatalf("with hydrated account alert: tone=%v word=%q", st.Tone, st.Word)
	}

	// Real start error always surfaces immediately regardless of grace window.
	act.startErr = "boom"
	if st := a.serverState(); st.Tone != toneBad {
		t.Fatalf("with StartErr during grace: tone=%v, want toneBad", st.Tone)
	}
	act.startErr = ""

	// Clear hydrated alert and let grace expire -> warning tone appears.
	a.Store.HydrateShell(shellcache.ScopeSnapshot{})
	tt.Advance(1100 * time.Millisecond)
	tt.Frame()
	if st := a.serverState(); st.Tone != toneWait {
		t.Fatalf("after grace expiry tone = %v, want toneWait", st.Tone)
	}
}
