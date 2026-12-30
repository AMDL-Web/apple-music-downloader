package ui

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shellcache"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/themes"
)

func TestHydratedSidebarLibraryAppearsOnFrame0WithoutPopInOrPrematureRedirect(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var libFetches atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "default"}})
	})
	mux.HandleFunc("GET /api/v1/apple-library/albums", func(w http.ResponseWriter, _ *http.Request) {
		libFetches.Add(1)
		testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{Total: 0})
	})
	mux.HandleFunc("GET /api/v1/apple-library/status", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{})
	})

	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, _ := newTestApp(prefs)
	th := testkit.NewThread(t)
	a.Store = store.New(th.Post, nil)
	a.Store.SetAfter(testkit.Soon)
	a.Store.HydrateShell(shellcache.ScopeSnapshot{
		HasAccounts:    true,
		LibraryVisible: true,
	})
	a.Screen = ScreenHome

	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	// Start on ScreenHome so HasText(NavLibrary()) proves the actual sidebar nav item rendered.
	if !tt.HasText(locales.NavLibrary()) {
		t.Fatal("expected sidebar Library nav item on frame 0 from hydrated shell snapshot")
	}
	if err := tt.Click(locales.NavLibrary()); err != nil {
		t.Fatalf("failed to click hydrated sidebar Library nav item on frame 0: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenLibrary {
		t.Fatalf("clicking hydrated Library nav landed on %v, want ScreenLibrary", a.Screen)
	}
	if !a.Store.Library.Open() {
		t.Fatal("entering ScreenLibrary before connect did not mark Library.Open()")
	}

	// Delayed AttachInitial immediately triggers Apple library fetch without waiting for 15s poll.
	c := testkit.Serve(t, mux)
	t.Cleanup(a.Store.Close)
	a.Store.AttachInitial(c)
	th.Until(func() bool { return libFetches.Load() > 0 })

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

	// Offline always takes precedence over Starting grace.
	a.Store.Conn = client.ConnState{Phase: client.Offline}
	if st := a.serverState(); st.Tone != toneBad || st.Word != locales.SidebarOffline() {
		t.Fatalf("Offline during Starting grace: tone=%v word=%q, want toneBad/Offline", st.Tone, st.Word)
	}
	a.Store.Conn = client.ConnState{Phase: client.Connecting}

	// Confirming clean Accounts first must NOT drop an unconfirmed hydrated WrapperSignedOut warning.
	a.Store.HydrateShell(shellcache.ScopeSnapshot{
		HasAccounts:   true,
		HasWrapper:    true,
		AccountHealth: shellcache.AccountHealthHint{WrapperSignedOut: true},
	})
	a.Store.Server.Accounts = []client.Account{{
		ID: "a1", Region: "us", Enabled: true, Default: true, State: client.AccountActive,
	}}
	if st := a.serverState(); st.Tone != toneWait || st.Word != locales.StatusSignedOut() {
		t.Fatalf("confirming accounts first dropped unconfirmed wrapper alert: tone=%v word=%q", st.Tone, st.Word)
	}

	// Same-target DetachForRebind keeps cloud button visible (CloudAvailable) while gating actions (CanOpenCloud=false).
	a.Store.Server.Accounts = []client.Account{{
		ID: "a1", Region: "us", Enabled: true, Default: true, AppleLibrary: true, State: client.AccountActive,
	}}
	if !a.canOpenCloud() {
		t.Fatal("confirmed eligible account should allow CanOpenCloud()")
	}
	a.Store.DetachForRebind()
	if a.canOpenCloud() {
		t.Fatal("CanOpenCloud() must return false while accounts are pending reconfirmation after DetachForRebind")
	}

	// Clear hydrated alert and let grace expire -> warning tone appears.
	a.Store.Server.Accounts = nil
	a.Store.HydrateShell(shellcache.ScopeSnapshot{})
	tt.Advance(1100 * time.Millisecond)
	tt.Frame()
	if st := a.serverState(); st.Tone != toneWait {
		t.Fatalf("after grace expiry tone = %v, want toneWait", st.Tone)
	}
}
