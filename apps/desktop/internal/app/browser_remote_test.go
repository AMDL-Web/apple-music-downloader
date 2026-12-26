package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shell"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/updater"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestResolveBrowserRemote(t *testing.T) {
	t.Parallel()

	const origin = "http://localhost:18429"
	cases := []struct {
		name   string
		query  string
		origin string
		want   string
	}{
		{name: "empty query", query: "", origin: origin, want: ""},
		{name: "unrelated query", query: "?upgrade=ready", origin: origin, want: ""},
		{name: "slash uses page origin", query: "?remote=/", origin: origin, want: origin},
		{name: "same-origin keyword", query: "?remote=same-origin", origin: origin + "/", want: origin},
		{name: "origin keyword case-insensitive", query: "?remote=ORIGIN", origin: origin, want: origin},
		{name: "root-relative path uses page origin", query: "?remote=/api/v1", origin: origin, want: origin},
		{name: "root-relative with empty origin", query: "?remote=/", origin: "", want: ""},
		{name: "explicit url", query: "?remote=http%3A%2F%2F127.0.0.1%3A18570", origin: origin, want: "http://127.0.0.1:18570"},
		{name: "explicit host port", query: "remote=127.0.0.1:18570", origin: origin, want: "127.0.0.1:18570"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := resolveBrowserRemote(tc.query, tc.origin); got != tc.want {
				t.Fatalf("resolveBrowserRemote(%q, %q) = %q, want %q", tc.query, tc.origin, got, tc.want)
			}
		})
	}
}

func TestResolveBrowserConsoleBase(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"http://127.0.0.1:18080/wasm/":           "http://127.0.0.1:18080",
		"http://127.0.0.1:18080/wasm/index.html": "http://127.0.0.1:18080",
		"https://nas.example/amdl/wasm/":         "https://nas.example/amdl",
		"https://nas.example/a/b/wasm/?foo=1":    "https://nas.example/a/b",
		"file:///tmp/index.html":                 "",
	}
	for in, want := range cases {
		if got := resolveBrowserConsoleBase(in); got != want {
			t.Errorf("resolveBrowserConsoleBase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveBrowserTargetIgnoresQueryInHostedConsole(t *testing.T) {
	t.Parallel()
	// Hosted /wasm/ MUST ignore ?remote= so crafted links cannot divert credentials.
	got := resolveBrowserTarget(
		"https://nas.example/amdl/wasm/?remote=https://evil.example",
		"?remote=https://evil.example",
		"https://nas.example",
		true,
	)
	if got != "https://nas.example/amdl" {
		t.Fatalf("hosted resolveBrowserTarget = %q, want https://nas.example/amdl", got)
	}
	// Non-hosted dev preview still honors ?remote=.
	gotDev := resolveBrowserTarget(
		"http://localhost:18429/?remote=http://127.0.0.1:18570",
		"?remote=http://127.0.0.1:18570",
		"http://localhost:18429",
		false,
	)
	if gotDev != "http://127.0.0.1:18570" {
		t.Fatalf("dev resolveBrowserTarget = %q, want http://127.0.0.1:18570", gotDev)
	}
}

func TestResolveBrowserOptions(t *testing.T) {
	t.Parallel()

	t.Run("js without remote falls back to demo", func(t *testing.T) {
		t.Parallel()
		got := resolveBrowserOptions(Options{}, "js", func() string { return "" })
		if !got.Demo || got.Remote != "" {
			t.Fatalf("got %+v, want Demo=true Remote=\"\"", got)
		}
	})

	t.Run("js with remote disables demo", func(t *testing.T) {
		t.Parallel()
		got := resolveBrowserOptions(Options{}, "js", func() string { return "http://localhost:18429" })
		if got.Demo || got.Remote != "http://localhost:18429" {
			t.Fatalf("got %+v, want Demo=false Remote=http://localhost:18429", got)
		}
	})

	t.Run("js with explicit demo flag keeps demo", func(t *testing.T) {
		t.Parallel()
		got := resolveBrowserOptions(Options{Demo: true}, "js", func() string { return "http://localhost:18429" })
		if !got.Demo || got.Remote != "" {
			t.Fatalf("got %+v, want Demo=true Remote=\"\"", got)
		}
	})

	t.Run("non-js leaves options untouched", func(t *testing.T) {
		t.Parallel()
		called := false
		got := resolveBrowserOptions(Options{}, "linux", func() string {
			called = true
			return "http://localhost:18429"
		})
		if called || got.Demo || got.Remote != "" {
			t.Fatalf("called=%v got=%+v, want untouched", called, got)
		}
	})

	t.Run("standalone browser build defaults to in-process backend", func(t *testing.T) {
		t.Parallel()
		got := resolveBrowserOptionsWithStandalone(Options{}, "js", func() string { return "" }, true, func() bool { return false })
		if !got.BrowserStandalone || got.Demo || got.Remote != "" {
			t.Fatalf("got %+v, want BrowserStandalone=true Demo=false Remote=\"\"", got)
		}
	})

	t.Run("standalone browser build honors explicit demo query", func(t *testing.T) {
		t.Parallel()
		got := resolveBrowserOptionsWithStandalone(Options{}, "js", func() string { return "" }, true, func() bool { return true })
		if got.BrowserStandalone || !got.Demo {
			t.Fatalf("got %+v, want BrowserStandalone=false Demo=true", got)
		}
	})
}

func TestLoadBrowserRemoteSkipsDiskAndWelcome(t *testing.T) {
	t.Parallel()

	a := &App{
		opts:    Options{Remote: "http://localhost:18429"},
		updater: updater.New(func(func()) {}, updater.DemoDeps("2.5.0")),
	}
	defer a.updater.Close()
	a.loadBrowserRemote()

	if a.demo != nil {
		t.Fatalf("demo backend unexpectedly initialized")
	}
	if a.settings.Mode != mode.Remote || a.settings.RemoteURL != "http://localhost:18429" {
		t.Fatalf("settings = (%q, %q), want (remote, http://localhost:18429)", a.settings.Mode, a.settings.RemoteURL)
	}
	if !a.settings.V24UpgradeDismissed {
		t.Fatalf("expected V24UpgradeDismissed=true in browser remote mode")
	}
	if a.settings.ShouldShowReleaseWelcome("2.5.0") {
		t.Fatalf("expected release welcome guide to stay suppressed in browser remote mode")
	}
}

func TestLoadBrowserRemoteAppliesDefaultAtmos(t *testing.T) {
	t.Setenv("BROWSER_DEFAULT_ATMOS", "EC3")
	a := &App{
		opts:    Options{BrowserStandalone: true},
		updater: updater.New(func(func()) {}, updater.DemoDeps("2.6.0")),
	}
	defer a.updater.Close()
	a.loadBrowserRemote()
	if got := a.settings.AudioPreferences.Stream.Atmos; got != "ec3" {
		t.Fatalf("default browser Atmos = %q, want ec3", got)
	}

	t.Setenv("BROWSER_DEFAULT_ATMOS", "invalid")
	a.loadBrowserRemote()
	if got := a.settings.AudioPreferences.Stream.Atmos; got != "" {
		t.Fatalf("invalid browser Atmos = %q, want empty", got)
	}
}

func TestShouldShowWASMWelcome(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		browserConsole bool
		demo           bool
		shots          string
		seenVersion    string
		currentVersion string
		want           bool
	}{
		{name: "first visit in browser", browserConsole: true, currentVersion: "v2.6.0-beta.1", want: true},
		{name: "already seen for same version in this browser", browserConsole: true, seenVersion: "v2.6.0-beta.1", currentVersion: "v2.6.0-beta.1", want: false},
		{name: "trimmed version match", browserConsole: true, seenVersion: " v2.6.0-beta.1 ", currentVersion: "v2.6.0-beta.1", want: false},
		{name: "reappears after AMDL upgrade", browserConsole: true, seenVersion: "v2.6.0-beta.1", currentVersion: "v2.6.0", want: true},
		{name: "non-console desktop or remote preview stays off", browserConsole: false, currentVersion: "v2.6.0", want: false},
		{name: "demo mode stays off", browserConsole: true, demo: true, currentVersion: "v2.6.0", want: false},
		{name: "headless shots stay off", browserConsole: true, shots: "/tmp/out", currentVersion: "v2.6.0", want: false},
		{name: "empty current version still shows once", browserConsole: true, seenVersion: "v2.6.0", currentVersion: "", want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := shouldShowWASMWelcome(tc.browserConsole, tc.demo, tc.shots, tc.seenVersion, tc.currentVersion); got != tc.want {
				t.Fatalf("shouldShowWASMWelcome(%v, %v, %q, %q, %q) = %v, want %v",
					tc.browserConsole, tc.demo, tc.shots, tc.seenVersion, tc.currentVersion, got, tc.want)
			}
		})
	}
}

func TestShouldShowBrowserFirstSetup(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name              string
		browserStandalone bool
		hasBrowserHost    bool
		demo              bool
		shots             string
		setupDone         bool
		want              bool
	}{
		{name: "fresh browser standalone host opens setup", browserStandalone: true, hasBrowserHost: true, want: true},
		{name: "completed browser standalone host skips setup", browserStandalone: true, hasBrowserHost: true, setupDone: true, want: false},
		{name: "missing browser host skips setup", browserStandalone: true, hasBrowserHost: false, want: false},
		{name: "in-memory demo skips setup", browserStandalone: true, hasBrowserHost: true, demo: true, want: false},
		{name: "headless shots skip setup", browserStandalone: true, hasBrowserHost: true, shots: "/tmp/out", want: false},
		{name: "non-standalone build skips browser setup", browserStandalone: false, hasBrowserHost: true, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := shouldShowBrowserFirstSetup(tc.browserStandalone, tc.hasBrowserHost, tc.demo, tc.shots, tc.setupDone); got != tc.want {
				t.Fatalf("shouldShowBrowserFirstSetup(%v, %v, %v, %q, %v) = %v, want %v",
					tc.browserStandalone, tc.hasBrowserHost, tc.demo, tc.shots, tc.setupDone, got, tc.want)
			}
		})
	}
}

func TestResolveBrowserNotify(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		perm     shell.NotifyPermission
		saved    bool
		hasSaved bool
		want     bool
	}{
		{name: "prompt stays off even if saved true", perm: shell.NotifyPermPrompt, saved: true, hasSaved: true, want: false},
		{name: "denied stays off", perm: shell.NotifyPermDenied, saved: true, hasSaved: true, want: false},
		{name: "insecure stays off", perm: shell.NotifyPermInsecure, saved: true, hasSaved: true, want: false},
		{name: "unsupported stays off", perm: shell.NotifyPermUnsupported, saved: true, hasSaved: true, want: false},
		{name: "granted defaults on when unsaved", perm: shell.NotifyPermGranted, hasSaved: false, want: true},
		{name: "granted honors saved off", perm: shell.NotifyPermGranted, saved: false, hasSaved: true, want: false},
		{name: "granted honors saved on", perm: shell.NotifyPermGranted, saved: true, hasSaved: true, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := resolveBrowserNotify(tc.perm, tc.saved, tc.hasSaved); got != tc.want {
				t.Fatalf("resolveBrowserNotify(%v, %v, %v) = %v, want %v", tc.perm, tc.saved, tc.hasSaved, got, tc.want)
			}
		})
	}
}

func TestShouldPersistBrowserNotify(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		prev bool
		next bool
		perm shell.NotifyPermission
		want bool
	}{
		{name: "theme change while denied does not overwrite opt-in", prev: false, next: false, perm: shell.NotifyPermDenied, want: false},
		{name: "theme change while granted does not rewrite unchanged notify", prev: true, next: true, perm: shell.NotifyPermGranted, want: false},
		{name: "explicit opt-out while granted persists", prev: true, next: false, perm: shell.NotifyPermGranted, want: true},
		{name: "explicit opt-in after grant persists", prev: false, next: true, perm: shell.NotifyPermGranted, want: true},
		{name: "permission loss while denied does not persist opt-out", prev: true, next: false, perm: shell.NotifyPermDenied, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := shouldPersistBrowserNotify(tc.prev, tc.next, tc.perm); got != tc.want {
				t.Fatalf("shouldPersistBrowserNotify(%v, %v, %v) = %v, want %v", tc.prev, tc.next, tc.perm, got, tc.want)
			}
		})
	}
}

func TestBrowserThemeUnifiedKeyAndLegacyMigration(t *testing.T) {
	t.Parallel()

	if browserThemeKey != "amdl.theme" {
		t.Fatalf("browserThemeKey = %q, want amdl.theme", browserThemeKey)
	}
	readFrom := func(m map[string]string) string {
		return resolveBrowserTheme(func(k string) (string, bool) {
			v, ok := m[k]
			return v, ok
		})
	}

	if got := readFrom(map[string]string{"amdl.console.theme": "dark"}); got != "dark" {
		t.Fatalf("console fallback = %q, want dark", got)
	}
	if got := readFrom(map[string]string{"amdl:wasm:theme": "light"}); got != "light" {
		t.Fatalf("wasm fallback = %q, want light", got)
	}
	if got := readFrom(map[string]string{"amdl.theme": "system", "amdl:wasm:theme": "dark", "amdl.console.theme": "light"}); got != "system" {
		t.Fatalf("unified key precedence = %q, want system", got)
	}

	// N1: Conflicting legacy keys follow the exact same precedence as Console
	// (amdl.console.theme before amdl:wasm:theme) and eagerly write back amdl.theme.
	migrated := map[string]string{
		"amdl.console.theme": "light",
		"amdl:wasm:theme":    "dark",
	}
	got := resolveAndMigrateBrowserTheme(
		func(k string) (string, bool) {
			v, ok := migrated[k]
			return v, ok
		},
		func(k, v string) { migrated[k] = v },
		func(k string) { delete(migrated, k) },
	)
	if got != "light" {
		t.Fatalf("conflicting legacy precedence = %q, want light (matching console prefs.js)", got)
	}
	if migrated["amdl.theme"] != "light" {
		t.Fatalf("eagerly migrated amdl.theme = %q, want light", migrated["amdl.theme"])
	}
	if _, ok := migrated["amdl.console.theme"]; ok {
		t.Fatalf("legacy amdl.console.theme should be removed after migration")
	}
	if _, ok := migrated["amdl:wasm:theme"]; ok {
		t.Fatalf("legacy amdl:wasm:theme should be removed after migration")
	}

	kv := map[string]string{
		"amdl:wasm:theme":    "light",
		"amdl.console.theme": "light",
	}
	persistBrowserTheme("dark",
		func(k, v string) { kv[k] = v },
		func(k string) { delete(kv, k) },
	)
	if kv["amdl.theme"] != "dark" {
		t.Fatalf("persisted amdl.theme = %q, want dark", kv["amdl.theme"])
	}
	if _, ok := kv["amdl:wasm:theme"]; ok {
		t.Fatalf("legacy amdl:wasm:theme should be removed on save")
	}
	if _, ok := kv["amdl.console.theme"]; ok {
		t.Fatalf("legacy amdl.console.theme should be removed on save")
	}
}

func TestBrowserConnectivityNonDestructiveRecoveryAndProbeFencing(t *testing.T) {
	t.Parallel()

	var (
		sseOnce      sync.Once
		songsOnce    sync.Once
		searchOnce   sync.Once
		queueOnce    sync.Once
		accountsOnce sync.Once
		sseCh        = make(chan struct{})
		songsCh      = make(chan struct{})
		searchCh     = make(chan struct{})
		queueCh      = make(chan struct{})
		accountsCh   = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/health":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/api/v1/downloads":
			_, _ = w.Write([]byte(`{"downloads":[{"id":"job-snap-1","type":"album","status":"running","title":"Recovered Snapshot"}],"event_cursor":5,"status_counts":{"running":1,"total":1}}`))
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			sseOnce.Do(func() { close(sseCh) })
			<-r.Context().Done()
		case "/api/v1/accounts":
			accountsOnce.Do(func() { close(accountsCh) })
			_, _ = w.Write([]byte(`{"accounts":[]}`))
		case "/api/v1/library/albums":
			queueOnce.Do(func() { close(queueCh) })
			_, _ = w.Write([]byte(`{"items":[],"total":0}`))
		case "/api/v1/apple-library/status":
			_, _ = w.Write([]byte(`{"accounts":[{"account_id":"us","name":"us@example.com","region":"us","enabled":true,"available":true,"state":"idle"}]}`))
		case "/api/v1/apple-library/songs":
			if r.URL.Query().Get("account") == "us" {
				songsOnce.Do(func() { close(songsCh) })
			}
			_, _ = w.Write([]byte(`{"items":[],"total":0}`))
		case "/api/v1/search":
			if r.URL.Query().Get("term") == "Taylor" {
				searchOnce.Do(func() { close(searchCh) })
			}
			_, _ = w.Write([]byte(`{"albums":{"items":[]},"songs":{"items":[]},"playlists":{"items":[]},"artists":{"items":[]},"music_videos":{"items":[]}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	var postMu sync.Mutex
	runUI := func(fn func()) {
		postMu.Lock()
		defer postMu.Unlock()
		fn()
	}
	s := store.New(runUI, nil)
	s.SetAfter(func(_ time.Duration, fn func()) { go fn() })
	defer func() {
		runUI(func() { s.Close() })
	}()

	a := &App{
		store:    s,
		settings: mode.Settings{Mode: mode.Remote, RemoteURL: srv.URL},
	}
	connState := &browserConnState{}

	var (
		origClient  *client.Client
		origConnGen uint64
		onlineAct   browserProbeAction
	)

	// R5: Connect once and populate active Search, Library (US), Queue, Detail & Jobs.
	runUI(func() {
		s.Connect(c)
		origClient = s.Client()
		origConnGen = s.ConnGen()
		s.Conn = client.ConnState{Phase: client.Live}
		s.ConnChanged = time.Now().Add(-5 * time.Second)
		s.DetailID = "job-snap-1"
		s.Library.AppleKind = "songs"
		s.Library.AppleAccount = "us"
		s.OpenLibrary()
		s.Library.AppleStatus = store.SearchFailed
		s.Library.AppleErr = "network error"
		s.Search.Term = "Taylor"
		s.Search.Status = store.SearchFailed
		s.Search.Err = "network error"
		s.Search.Sent = time.Now().Add(-2 * time.Second)
		s.Queue.List(store.TabAll).Status = store.SearchFailed
		s.Queue.List(store.TabAll).Err = "queue network error"

		if !hasFailedBrowserView(s) {
			t.Fatalf("expected hasFailedBrowserView=true for failed Library/Search/Queue")
		}

		// Offline marks Store.Conn Offline without wiping any view state.
		a.applyBrowserOffline(connState)
		if s.Conn.Phase != client.Offline {
			t.Fatalf("Conn.Phase after applyBrowserOffline = %v, want Offline", s.Conn.Phase)
		}

		// Online recovery MUST NOT call connect()/store.Connect(nil); client & connGen stay identical.
		onlineAct = a.beginBrowserOnlineRecovery(connState)
		if onlineAct.kind != browserProbeUp || onlineAct.client != origClient || onlineAct.connGen != origConnGen {
			t.Fatalf("beginBrowserOnlineRecovery = %+v, want browserProbeUp on same client/connGen", onlineAct)
		}
		if s.Client() != origClient || s.ConnGen() != origConnGen {
			t.Fatalf("R5: online recovery unexpectedly reset Store connection (client/connGen changed)")
		}
		if s.DetailID != "job-snap-1" || !s.Library.Open() || s.Library.AppleAccount != "us" || s.Search.Term != "Taylor" {
			t.Fatalf("R5: online recovery unexpectedly wiped view state: detail=%q libOpen=%v acc=%q term=%q",
				s.DetailID, s.Library.Open(), s.Library.AppleAccount, s.Search.Term)
		}
	})

	// Run bounded health + snapshot probe and commit on UI thread.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	list, probeErr := executeBrowserOnlineProbe(ctx, onlineAct.client)
	if probeErr != nil || list == nil {
		t.Fatalf("executeBrowserOnlineProbe failed: err=%v list=%v", probeErr, list)
	}
	runUI(func() {
		if !a.finishBrowserOnlineRecovery(connState, onlineAct, false, list, nil) {
			t.Fatalf("finishBrowserOnlineRecovery returned false for valid current probe")
		}
		if s.Conn.Phase != client.Live {
			t.Fatalf("Conn.Phase after recovery = %v, want Live", s.Conn.Phase)
		}
		if s.Job("job-snap-1") == nil || s.Counts.Running != 1 {
			t.Fatalf("R5: ApplySnapshot did not update jobs/counts in place (job=%v running=%d)", s.Job("job-snap-1"), s.Counts.Running)
		}
		if s.Client() != origClient || s.ConnGen() != origConnGen {
			t.Fatalf("R5: finishBrowserOnlineRecovery changed client or connGen")
		}
		if s.DetailID != "job-snap-1" || !s.Library.Open() || s.Library.AppleAccount != "us" || s.Search.Term != "Taylor" {
			t.Fatalf("R5: finishBrowserOnlineRecovery did not preserve active view state")
		}
	})

	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	for _, wait := range []struct {
		name string
		ch   <-chan struct{}
	}{
		{name: "downloads SSE open", ch: sseCh},
		{name: "apple-library/songs?account=us", ch: songsCh},
		{name: "search?term=Taylor", ch: searchCh},
		{name: "library/albums (queue tab)", ch: queueCh},
		{name: "accounts refresh", ch: accountsCh},
	} {
		select {
		case <-wait.ch:
		case <-timeout.C:
			t.Fatalf("online recovery did not re-fetch %s", wait.name)
		}
	}

	// Wait for FollowFeed's initial SSE Live callback to settle on the UI thread
	// so it cannot advance s.ConnChanged mid-way through R6-2 and look like a
	// fresh Connecting -> Live reconnect blip.
	deadline := time.Now().Add(2 * time.Second)
	for {
		settled := false
		runUI(func() {
			if s.Loaded && s.Conn.Phase == client.Live {
				connState.observed = true
				connState.prevPhase = s.Conn.Phase
				connState.lastConnChanged = s.ConnChanged
				connState.lastConnGen = s.ConnGen()
				connState.lastDBEpoch = s.DBEpoch()
				settled = true
			}
		})
		if settled || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// R6-1: Stale down-probe from an older client/connGen/seq MUST NOT mark the live connection Offline.
	runUI(func() {
		staleClient, _ := client.New("http://127.0.0.1:1")
		if a.finishBrowserDownProbe(connState, browserProbeAction{
			kind:    browserProbeDown,
			client:  staleClient,
			connGen: origConnGen,
			dbEpoch: s.DBEpoch(),
			seq:     connState.probeSeq,
		}, false, errors.New("stale network error")) {
			t.Fatalf("R6: stale client probe should be rejected")
		}
		if a.finishBrowserDownProbe(connState, browserProbeAction{
			kind:    browserProbeDown,
			client:  origClient,
			connGen: origConnGen - 1,
			dbEpoch: s.DBEpoch(),
			seq:     connState.probeSeq,
		}, false, errors.New("stale gen error")) {
			t.Fatalf("R6: stale connGen probe should be rejected")
		}
		if a.finishBrowserDownProbe(connState, browserProbeAction{
			kind:    browserProbeDown,
			client:  origClient,
			connGen: origConnGen,
			dbEpoch: s.DBEpoch(),
			seq:     connState.probeSeq - 1,
		}, false, errors.New("stale seq error")) {
			t.Fatalf("R6: stale probeSeq probe should be rejected")
		}
		if s.Conn.Phase != client.Live {
			t.Fatalf("R6: stale probes corrupted Conn.Phase = %v, want Live", s.Conn.Phase)
		}

		// R6-2: Persistent SearchFailed under healthy backend is probed ONCE, not repeatedly.
		s.Search.Term = "PersistentFail"
		s.Search.Status = store.SearchFailed
		s.Search.Err = "catalog 502"
		s.Search.Sent = time.Unix(1700000000, 0)
		act1 := a.planBrowserConnTick(connState, false)
		if act1.kind != browserProbeDown || act1.failSig == "" {
			t.Fatalf("R6: first tick with SearchFailed = %+v, want browserProbeDown", act1)
		}
		// Backend Health succeeded -> fingerprint recorded -> next tick must NOT re-probe!
		if a.finishBrowserDownProbe(connState, act1, false, nil) {
			t.Fatalf("healthy down-probe must not mark Offline")
		}
		act2 := a.planBrowserConnTick(connState, false)
		if act2.kind != browserProbeNone {
			t.Fatalf("R6: persistent SearchFailed under healthy backend re-probed: %+v, want browserProbeNone", act2)
		}
		// A brand-new failed search attempt (newer Sent timestamp) IS probed once again.
		s.Search.Sent = time.Unix(1700000010, 0)
		act3 := a.planBrowserConnTick(connState, false)
		if act3.kind != browserProbeDown {
			t.Fatalf("R6: new failed search attempt should trigger a fresh down-probe, got %+v", act3)
		}

		// R6-3: Brief Connecting -> Live blip between 2s ticks advances ConnChanged -> retries failed views!
		s.Conn = client.ConnState{Phase: client.Live}
		s.ConnChanged = s.ConnChanged.Add(500 * time.Millisecond)
		s.Library.AppleStatus = store.SearchFailed
		s.Library.AppleErr = "blip error"
		_ = a.planBrowserConnTick(connState, false)
		if s.Library.AppleStatus == store.SearchFailed {
			t.Fatalf("R6: short disconnect (ConnChanged advanced while Live) did not retry failed Library view")
		}

		// Resume while Live also retries any remaining failed view without resetting connection.
		s.Library.AppleStatus = store.SearchFailed
		s.Library.AppleErr = "transient"
		if resumeAct := a.applyBrowserResume(connState); resumeAct.kind != browserProbeNone {
			t.Fatalf("applyBrowserResume while Live returned %+v, want none", resumeAct)
		}
		if s.Library.AppleStatus == store.SearchFailed {
			t.Fatalf("applyBrowserResume did not retry failed Library view")
		}
	})
}

func TestBrowserStandaloneIgnoresBrowserOffline(t *testing.T) {
	t.Parallel()

	var postMu sync.Mutex
	runUI := func(fn func()) {
		postMu.Lock()
		defer postMu.Unlock()
		fn()
	}
	s := store.New(runUI, nil)
	defer func() {
		runUI(func() { s.Close() })
	}()

	a := &App{
		store:    s,
		settings: mode.Settings{Mode: mode.Standalone},
	}
	connState := &browserConnState{}

	runUI(func() {
		s.Conn = client.ConnState{Phase: client.Live}
		s.ApplySnapshot(client.DownloadList{
			Downloads: []domain.Job{{ID: "local-1", Status: domain.JobRunning}},
		})

		// R6-4: BrowserStandalone runs an in-process backend; browser offline MUST NOT stick Store.Conn in Offline.
		a.applyBrowserOffline(connState)
		if s.Conn.Phase != client.Live {
			t.Fatalf("R6: BrowserStandalone Conn.Phase after offline = %v, want Live", s.Conn.Phase)
		}
		if act := a.planBrowserConnTick(connState, true); act.kind != browserProbeNone {
			t.Fatalf("R6: BrowserStandalone tick unexpectedly scheduled probe %+v", act)
		}
		if act := a.beginBrowserOnlineRecovery(connState); act.kind != browserProbeNone {
			t.Fatalf("R6: BrowserStandalone online unexpectedly scheduled remote probe %+v", act)
		}
		if s.Conn.Phase != client.Live {
			t.Fatalf("R6: BrowserStandalone Conn.Phase after online = %v, want Live", s.Conn.Phase)
		}
	})
}

func TestBrowserRecoverySnapshotCursorGuardOutOfWindowDetailAndSameClientProbeFence(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		default:
			_, _ = w.Write([]byte(`{"downloads":[],"event_cursor":0,"status_counts":{}}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	var postMu sync.Mutex
	runUI := func(fn func()) {
		postMu.Lock()
		defer postMu.Unlock()
		fn()
	}
	s := store.New(runUI, nil)
	defer func() {
		runUI(func() { s.Close() })
	}()

	a := &App{
		store:    s,
		settings: mode.Settings{Mode: mode.Remote, RemoteURL: srv.URL},
	}
	connState := &browserConnState{}

	runUI(func() {
		s.Connect(c)

		// B2: Initial snapshot at cursor 5 (queued), followed by live SSE cursor 6 (completed).
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  5,
			StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
			Downloads:    []domain.Job{{ID: "job-b2", Status: domain.JobQueued}},
		})
		completed := domain.Job{ID: "job-b2", Status: domain.JobCompleted}
		s.ApplyMessage(domain.DownloadFeedMessage{
			Type:         "download_upserted",
			EventID:      6,
			StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
			Job:          &completed,
		})
		if got := s.Job("job-b2"); got == nil || got.Status != domain.JobCompleted {
			t.Fatalf("precondition failed: job-b2 = %+v, want completed", got)
		}

		// Delayed browser recovery returns older cursor 5 (queued) -> MUST NOT roll back cursor 6!
		a.applyBrowserOffline(connState)
		recAct := a.beginBrowserOnlineRecovery(connState)
		staleSnap := &client.DownloadList{
			EventCursor:  5,
			StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
			Downloads:    []domain.Job{{ID: "job-b2", Status: domain.JobQueued}},
		}
		if !a.finishBrowserOnlineRecovery(connState, recAct, false, staleSnap, nil) {
			t.Fatalf("finishBrowserOnlineRecovery unexpectedly returned false")
		}
		if s.Conn.Phase != client.Live {
			t.Fatalf("Conn.Phase = %v, want Live", s.Conn.Phase)
		}
		if got := s.Job("job-b2"); got == nil || got.Status != domain.JobCompleted {
			t.Fatalf("B2: stale cursor-5 recovery snapshot rolled back cursor-6 job: got %+v, want completed", got)
		}
		if s.Counts.Completed != 1 || s.Counts.Queued != 0 {
			t.Fatalf("B2: stale cursor-5 recovery snapshot rolled back Counts: %+v", s.Counts)
		}

		// #7 + Round-3 #4: 201 jobs exist; user has open DetailID on job #201 outside the 200-job window.
		// A 200-job paginated recovery snapshot (Total=201 > len=200) must preserve DetailID, whereas
		// an exact 200/200 complete snapshot (Total=200 == len=200) after job-201 was deleted must clear DetailID.
		all201 := make([]domain.Job, 0, 201)
		for i := 1; i <= 201; i++ {
			all201 = append(all201, domain.Job{ID: fmt.Sprintf("job-%03d", i), Status: domain.JobCompleted})
		}
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  9,
			Total:        201,
			StatusCounts: domain.JobStatusCounts{Completed: 201, Total: 201},
			Downloads:    all201,
		})
		s.DetailID = "job-201"
		a.applyBrowserOffline(connState)
		recAct2 := a.beginBrowserOnlineRecovery(connState)
		page200 := &client.DownloadList{
			EventCursor:  10,
			Total:        201,
			StatusCounts: domain.JobStatusCounts{Completed: 201, Total: 201},
			Downloads:    all201[:client.SnapshotLimit],
		}
		if !a.finishBrowserOnlineRecovery(connState, recAct2, false, page200, nil) {
			t.Fatalf("finishBrowserOnlineRecovery for 200-job page returned false")
		}
		if s.DetailID != "job-201" || s.Detail() == nil || s.Detail().ID != "job-201" {
			t.Fatalf("#7: paginated 200/201 recovery cleared out-of-window DetailID=%q Detail=%v", s.DetailID, s.Detail())
		}

		// Exact 200/200 complete snapshot after deleting job-201 must clear DetailID.
		a.applyBrowserOffline(connState)
		recActExact200 := a.beginBrowserOnlineRecovery(connState)
		exact200 := &client.DownloadList{
			EventCursor:  11,
			Total:        200,
			StatusCounts: domain.JobStatusCounts{Completed: 200, Total: 200},
			Downloads:    all201[:client.SnapshotLimit],
		}
		if !a.finishBrowserOnlineRecovery(connState, recActExact200, false, exact200, nil) {
			t.Fatalf("finishBrowserOnlineRecovery for exact 200/200 snapshot returned false")
		}
		if s.DetailID != "" || s.Detail() != nil {
			t.Fatalf("Round-3 #4: complete 200/200 snapshot failed to clear deleted DetailID=%q Detail=%v", s.DetailID, s.Detail())
		}

		// #8: Same-client stale Health down-probe timing out AFTER SSE reconnected (ConnChanged advanced)
		// must NOT overwrite recovered Live with Offline — both before and after planBrowserConnTick runs.
		t0 := time.Now().Add(-4 * time.Second)
		s.Conn = client.ConnState{Phase: client.Live}
		s.ConnChanged = t0
		s.LastLive = t0
		// First observe steady Live at t0, then introduce SearchFailed to trigger a down-probe.
		_ = a.planBrowserConnTick(connState, false)
		s.Search.Term = "TimeoutTest"
		s.Search.Status = store.SearchFailed
		s.Search.Err = "transient"
		s.Search.Sent = t0
		downAct := a.planBrowserConnTick(connState, false)
		if downAct.kind != browserProbeDown {
			t.Fatalf("#8 precondition: expected browserProbeDown, got %+v", downAct)
		}

		// Case 8a: SSE reconnects on the SAME client BEFORE the next 2s tick runs.
		t1 := t0.Add(1500 * time.Millisecond)
		s.Conn = client.ConnState{Phase: client.Live}
		s.ConnChanged = t1
		s.LastLive = t1
		if a.finishBrowserDownProbe(connState, downAct, false, errors.New("stale health timeout")) {
			t.Fatalf("#8a: stale same-client down-probe must be rejected once ConnChanged advanced")
		}
		if s.Conn.Phase != client.Live {
			t.Fatalf("#8a: stale same-client down-probe overwrote recovered Live with %v", s.Conn.Phase)
		}

		// Case 8b: planBrowserConnTick observes the ConnChanged transition and increments probeSeq.
		seqBefore := connState.probeSeq
		_ = a.planBrowserConnTick(connState, false)
		if connState.probeSeq <= seqBefore {
			t.Fatalf("#8b: planBrowserConnTick did not advance probeSeq on ConnChanged transition")
		}
		if a.finishBrowserDownProbe(connState, downAct, false, errors.New("stale health timeout")) {
			t.Fatalf("#8b: stale down-probe should remain rejected after tick bumped probeSeq")
		}
		if s.Conn.Phase != client.Live {
			t.Fatalf("#8b: Conn.Phase = %v, want Live", s.Conn.Phase)
		}
	})
}

func TestPerJobDetailSSEAdvancesFeedCursorAgainstStaleRecoverySnapshot(t *testing.T) {
	t.Parallel()

	detailDone := make(chan struct{})
	var detailOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case "/api/v1/downloads/job-detail-2":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"job":{"id":"job-detail-2","status":"completed"},"items":[],"hooks":[],"event_cursor":8}`))
			detailOnce.Do(func() { close(detailDone) })
		case "/api/v1/downloads/job-detail-2/events":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"downloads":[],"event_cursor":0,"status_counts":{}}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	var (
		postMu      sync.Mutex
		appliedOnce sync.Once
		appliedCh   = make(chan struct{})
	)
	var s *store.Store
	runUI := func(fn func()) {
		postMu.Lock()
		defer postMu.Unlock()
		fn()
		if s != nil {
			if j := s.Job("job-detail-2"); j != nil && j.Status == domain.JobCompleted {
				appliedOnce.Do(func() { close(appliedCh) })
			}
		}
	}
	s = store.New(runUI, nil)
	defer func() {
		runUI(func() { s.Close() })
	}()

	a := &App{
		store:    s,
		settings: mode.Settings{Mode: mode.Remote, RemoteURL: srv.URL},
	}
	connState := &browserConnState{}

	// Part 1: Per-job SSE event (ApplyEvent) at event ID 6 finishes job-detail-1;
	// stale cursor-5 recovery snapshot MUST NOT roll job-detail-1 back to running.
	runUI(func() {
		s.Connect(c)
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  5,
			Total:        2,
			StatusCounts: domain.JobStatusCounts{Running: 2, Total: 2},
			Downloads: []domain.Job{
				{ID: "job-detail-1", Status: domain.JobRunning},
				{ID: "job-detail-2", Status: domain.JobRunning},
			},
		})
		payload, _ := json.Marshal(domain.Job{ID: "job-detail-1", Status: domain.JobCompleted})
		s.ApplyEvent("job-detail-1", domain.Event{
			ID:      6,
			JobID:   "job-detail-1",
			Type:    domain.EventJobFinished,
			Payload: payload,
		})
		if got := s.Job("job-detail-1"); got == nil || got.Status != domain.JobCompleted {
			t.Fatalf("precondition failed: job-detail-1 = %+v, want completed", got)
		}

		a.applyBrowserOffline(connState)
		recAct := a.beginBrowserOnlineRecovery(connState)
		staleSnap5 := &client.DownloadList{
			EventCursor:  5,
			Total:        2,
			StatusCounts: domain.JobStatusCounts{Running: 2, Total: 2},
			Downloads: []domain.Job{
				{ID: "job-detail-1", Status: domain.JobRunning},
				{ID: "job-detail-2", Status: domain.JobRunning},
			},
		}
		if !a.finishBrowserOnlineRecovery(connState, recAct, false, staleSnap5, nil) {
			t.Fatalf("finishBrowserOnlineRecovery returned false")
		}
		if got := s.Job("job-detail-1"); got == nil || got.Status != domain.JobCompleted {
			t.Fatalf("Round-3 Blocker #1 (ApplyEvent): cursor-5 snapshot overwrote cursor-6 detail SSE completion: %+v", got)
		}

		// Part 2: Opening detail fetches GET /downloads/job-detail-2 (event_cursor: 8, completed).
		s.OpenDetail("job-detail-2")
	})

	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-detailDone:
	case <-timer.C:
		t.Fatalf("timed out waiting for GET /downloads/job-detail-2")
	}

	// Wait for applyDetail to land on UI thread and verify stale cursor-7 recovery cannot roll back cursor 8.
	select {
	case <-appliedCh:
	case <-timer.C:
		t.Fatalf("timed out waiting for applyDetail to mark job-detail-2 completed")
	}

	runUI(func() {
		a.applyBrowserOffline(connState)
		recAct := a.beginBrowserOnlineRecovery(connState)
		staleSnap7 := &client.DownloadList{
			EventCursor:  7,
			Total:        2,
			StatusCounts: domain.JobStatusCounts{Running: 1, Completed: 1, Total: 2},
			Downloads: []domain.Job{
				{ID: "job-detail-1", Status: domain.JobCompleted},
				{ID: "job-detail-2", Status: domain.JobRunning},
			},
		}
		if !a.finishBrowserOnlineRecovery(connState, recAct, false, staleSnap7, nil) {
			t.Fatalf("finishBrowserOnlineRecovery returned false")
		}
		if got := s.Job("job-detail-2"); got == nil || got.Status != domain.JobCompleted {
			t.Fatalf("Round-3 Blocker #1 (applyDetail): cursor-7 snapshot overwrote cursor-8 detail completion: %+v", got)
		}

		// Direct stale ApplySnapshot (same backend/DB, cursor 7 < 8) must also not roll back cursor 8.
		s.ApplySnapshot(*staleSnap7)
		if got := s.Job("job-detail-2"); got == nil || got.Status != domain.JobCompleted {
			t.Fatalf("B2 (ApplySnapshot): direct cursor-7 snapshot overwrote cursor-8 completion: %+v", got)
		}

		// Switching backend via Connect resets feedCursor so a lower cursor on the new backend is accepted.
		c2, err := client.New(srv.URL)
		if err != nil {
			t.Fatalf("client.New(c2): %v", err)
		}
		s.Connect(c2)
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  1,
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
			Downloads:    []domain.Job{{ID: "job-new-backend", Status: domain.JobQueued}},
		})
		if got := s.Job("job-new-backend"); got == nil || got.Status != domain.JobQueued {
			t.Fatalf("B2 (backend switch): Connect did not reset feedCursor for new backend: %+v", got)
		}
	})
}

func TestFollowFeedDBReplacementResetsFeedCursor(t *testing.T) {
	t.Parallel()

	var (
		mu          sync.Mutex
		dbReplaced  bool
		streamCount int
		firstStream = make(chan struct{})
		closeFirst  = make(chan struct{})
		replacedCh  = make(chan struct{})
		replOnce    sync.Once
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads":
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			rep := dbReplaced
			mu.Unlock()
			if !rep {
				_, _ = w.Write([]byte(`{"downloads":[{"id":"old-db-job","status":"completed"}],"event_cursor":50,"total":1,"status_counts":{"completed":1,"total":1}}`))
			} else {
				_, _ = w.Write([]byte(`{"downloads":[{"id":"new-db-job","status":"queued"}],"event_cursor":1,"total":1,"status_counts":{"queued":1,"total":1}}`))
			}
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			mu.Lock()
			streamCount++
			n := streamCount
			mu.Unlock()
			if n == 1 {
				close(firstStream)
				select {
				case <-closeFirst:
				case <-r.Context().Done():
				}
				return
			}
			<-r.Context().Done()
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	c.RetryMin = 5 * time.Millisecond
	c.RetryMax = 10 * time.Millisecond

	var (
		postMu sync.Mutex
		s      *store.Store
	)
	runUI := func(fn func()) {
		postMu.Lock()
		defer postMu.Unlock()
		fn()
		if s != nil && s.Job("new-db-job") != nil && s.Job("old-db-job") == nil {
			replOnce.Do(func() { close(replacedCh) })
		}
	}
	s = store.New(runUI, nil)
	defer func() {
		runUI(func() { s.Close() })
	}()

	runUI(func() { s.Connect(c) })

	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-firstStream:
	case <-timer.C:
		t.Fatalf("timed out waiting for initial SSE stream")
	}

	// Simulate backend database replacement (event cursor resets from 50 -> 1) and close stream 1.
	mu.Lock()
	dbReplaced = true
	mu.Unlock()
	close(closeFirst)

	select {
	case <-replacedCh:
	case <-timer.C:
		t.Fatalf("DB replacement snapshot (cursor 1 < 50) did not reset feedCursor and replace jobs")
	}
}

func TestFollowFeedSameDB429DoesNotRollBackDetailCursor(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		dlCalls        int
		streamCalls    int
		allowSecondDl  = make(chan struct{})
		secondDlServed = make(chan struct{})
		secondStream   = make(chan struct{})
		secondDlOnce   sync.Once
		secondStrmOnce sync.Once
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads":
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			dlCalls++
			n := dlCalls
			mu.Unlock()
			if n == 1 {
				// Initial snapshot at cursor 6 has job-429 and job-deleted.
				_, _ = w.Write([]byte(`{"downloads":[{"id":"job-429","status":"queued"},{"id":"job-deleted","status":"queued"}],"event_cursor":6,"total":2,"status_counts":{"queued":2,"total":2}}`))
				return
			}
			select {
			case <-allowSecondDl:
			case <-r.Context().Done():
				return
			}
			secondDlOnce.Do(func() { close(secondDlServed) })
			// During 429 retry, job-deleted was removed at event 7 while job-429 finished at event 8
			// on its detail SSE stream. Snapshot #2 at cursor 7 MUST remove job-deleted without
			// rolling job-429 back from event 8 completed to queued.
			_, _ = w.Write([]byte(`{"downloads":[{"id":"job-429","status":"queued"}],"event_cursor":7,"total":1,"status_counts":{"queued":1,"total":1}}`))
		case "/api/v1/downloads/events":
			mu.Lock()
			streamCalls++
			n := streamCalls
			mu.Unlock()
			if n == 1 {
				// Trigger FollowFeed 4xx snapshot refetch on the same DB.
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			secondStrmOnce.Do(func() { close(secondStream) })
			<-r.Context().Done()
		case "/api/v1/downloads/job-429":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"job":{"id":"job-429","status":"queued"},"items":[],"hooks":[],"event_cursor":7}`))
		case "/api/v1/downloads/job-429/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("id: 8\nevent: job_finished\ndata: {\"id\":8,\"job_id\":\"job-429\",\"type\":\"job_finished\",\"payload\":{\"id\":\"job-429\",\"status\":\"completed\"}}\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	c.RetryMin = 5 * time.Millisecond
	c.RetryMax = 10 * time.Millisecond

	var (
		postMu      sync.Mutex
		s           *store.Store
		queuedCh    = make(chan struct{})
		queuedOnce  sync.Once
		completedCh = make(chan struct{})
		compOnce    sync.Once
	)
	runUI := func(fn func()) {
		postMu.Lock()
		defer postMu.Unlock()
		fn()
		if s != nil {
			if j := s.Job("job-429"); j != nil {
				queuedOnce.Do(func() { close(queuedCh) })
				if j.Status == domain.JobCompleted {
					compOnce.Do(func() { close(completedCh) })
				}
			}
		}
	}
	s = store.New(runUI, nil)
	defer func() {
		runUI(func() { s.Close() })
	}()

	runUI(func() { s.Connect(c) })

	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-queuedCh:
	case <-timer.C:
		t.Fatalf("timed out waiting for initial snapshot of job-429")
	}

	// Open detail so per-job SSE advances Store to event 8 (completed) while
	// FollowFeed's HTTP 429 retry snapshot (cursor 7 queued) is still in flight.
	runUI(func() { s.OpenDetail("job-429") })

	select {
	case <-completedCh:
	case <-timer.C:
		t.Fatalf("timed out waiting for job-429 detail SSE (event 8 completed)")
	}

	// Release the stale same-DB 429 retry snapshot (cursor 7 queued) and wait until FollowFeed
	// moves past it onto stream #2.
	close(allowSecondDl)
	select {
	case <-secondDlServed:
	case <-timer.C:
		t.Fatalf("timed out waiting for second /downloads snapshot")
	}
	select {
	case <-secondStream:
	case <-timer.C:
		t.Fatalf("timed out waiting for second SSE stream after 429 retry")
	}

	// Synchronize with UI queue to verify stale cursor-7 snapshot:
	// 1. did NOT roll back job-429's cursor-8 detail completion, AND
	// 2. DID apply job-deleted's removal at cursor 7 so len(Jobs) == 1 and Counts match.
	runUI(func() {
		j := s.Job("job-429")
		if j == nil || j.Status != domain.JobCompleted {
			t.Fatalf("same-DB 429 retry snapshot (cursor 7) rolled back detail completion (cursor 8): got %+v", j)
		}
		if gone := s.Job("job-deleted"); gone != nil {
			t.Fatalf("same-DB 429 retry snapshot (cursor 7) failed to drop job-deleted: got %+v", gone)
		}
		if len(s.Jobs) != 1 || s.Counts.Total != 1 || s.Counts.Completed != 1 || s.Counts.Queued != 0 {
			t.Fatalf("unexpected jobs/counts after 429 retry merge: len(Jobs)=%d counts=%+v", len(s.Jobs), s.Counts)
		}
	})
}

func TestBrowserRecoveryAndDownProbesRejectedAcrossRealFollowFeedCursorReset(t *testing.T) {
	t.Parallel()

	var (
		dlCount    atomic.Int32
		sseCount   atomic.Int32
		allowReset = make(chan struct{})
		closeReset sync.Once
	)
	t.Cleanup(func() { closeReset.Do(func() { close(allowReset) }) })

	firstSnapApplied := make(chan struct{}, 1)
	resetApplied := make(chan struct{}, 1)
	secondStreamOpen := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads":
			w.Header().Set("Content-Type", "application/json")
			if dlCount.Add(1) == 1 {
				// Old DB at cursor 10 holding j-old.
				_, _ = w.Write([]byte(`{"downloads":[{"id":"j-old","status":"queued","type":"album"}],"total":1,"event_cursor":10,"status_counts":{"queued":1,"total":1}}`))
				return
			}
			// New replaced DB at cursor 1 (empty), confirming CursorReset.
			_, _ = w.Write([]byte(`{"downloads":[],"total":0,"event_cursor":1,"status_counts":{}}`))
		case "/api/v1/downloads/events":
			if sseCount.Add(1) == 1 {
				// Hold initial stream open until test releases DB replacement, then
				// expire cursor 10 with 410 Gone so FollowFeed probes the new DB.
				<-allowReset
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusGone)
				_, _ = w.Write([]byte(`{"error":{"code":"cursor_expired","message":"cursor expired"}}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case secondStreamOpen <- struct{}{}:
			default:
			}
			<-r.Context().Done()
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}

	var (
		postMu      sync.Mutex
		s           *store.Store
		initialOnce sync.Once
		resetOnce   sync.Once
		oldEpoch    atomic.Uint64
	)
	runUI := func(fn func()) {
		postMu.Lock()
		defer postMu.Unlock()
		fn()
		if s != nil {
			if s.Job("j-old") != nil {
				initialOnce.Do(func() {
					oldEpoch.Store(s.DBEpoch())
					close(firstSnapApplied)
				})
			}
			if e := oldEpoch.Load(); e > 0 && s.DBEpoch() > e && s.Job("j-old") == nil {
				resetOnce.Do(func() { close(resetApplied) })
			}
		}
	}

	s = store.New(runUI, nil)
	defer func() {
		closeReset.Do(func() { close(allowReset) })
		runUI(func() { s.Close() })
	}()

	a := &App{
		store:    s,
		settings: mode.Settings{Mode: mode.Remote, RemoteURL: srv.URL},
	}
	connState := &browserConnState{}

	runUI(func() { s.Connect(c) })

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-firstSnapApplied:
	case <-timer.C:
		t.Fatal("timed out waiting for initial old-DB snapshot (j-old)")
	}

	// Capture both a browser recovery probe and a down-probe on the OLD dbEpoch
	// before FollowFeed discovers the DB replacement.
	var recAct, downAct browserProbeAction
	runUI(func() {
		downAct = browserProbeAction{
			kind:    browserProbeDown,
			client:  c,
			connGen: s.ConnGen(),
			dbEpoch: s.DBEpoch(),
		}
		a.applyBrowserOffline(connState)
		recAct = a.beginBrowserOnlineRecovery(connState)
		if recAct.kind != browserProbeUp || recAct.dbEpoch != oldEpoch.Load() {
			t.Fatalf("unexpected recovery probe action: %+v (oldEpoch=%d)", recAct, oldEpoch.Load())
		}
	})

	// Release DB replacement and wait for REAL FollowFeed CursorReset + cursor-1 empty snapshot.
	closeReset.Do(func() { close(allowReset) })
	select {
	case <-resetApplied:
	case <-timer.C:
		t.Fatal("timed out waiting for FollowFeed CursorReset to advance DBEpoch")
	}
	select {
	case <-secondStreamOpen:
	case <-timer.C:
		t.Fatal("timed out waiting for new-DB SSE stream to become Live")
	}

	runUI(func() {
		if s.DBEpoch() <= recAct.dbEpoch {
			t.Fatalf("DBEpoch did not advance across CursorReset: got %d, old %d", s.DBEpoch(), recAct.dbEpoch)
		}
		// Release the stale cursor-10 browser recovery probe containing j-old:
		// dbEpoch fence MUST reject it (return false) and never resurrect j-old!
		staleOldDBList := &client.DownloadList{
			EventCursor:  10,
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
			Downloads:    []domain.Job{{ID: "j-old", Type: "album", Status: domain.JobQueued}},
		}
		if a.finishBrowserOnlineRecovery(connState, recAct, false, staleOldDBList, nil) {
			t.Fatal("stale old-DB browser recovery probe was accepted after CursorReset")
		}
		if s.Job("j-old") != nil || len(s.Jobs) != 0 || s.Counts.Total != 0 {
			t.Fatalf("stale old-DB browser recovery probe resurrected j-old: jobs=%+v counts=%+v", s.Jobs, s.Counts)
		}

		// Stale old-DB down-probe must also be rejected even with st == nil.
		s.Conn = client.ConnState{Phase: client.Live}
		if a.finishBrowserDownProbe(nil, downAct, false, errors.New("stale old-DB timeout")) {
			t.Fatal("stale old-DB browser down-probe was accepted after CursorReset")
		}
		if s.Conn.Phase != client.Live {
			t.Fatalf("stale old-DB down-probe overwrote Live phase with %v", s.Conn.Phase)
		}
	})
}
