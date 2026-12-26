package app

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shell"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/updater"
	"amdl/internal/client"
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

func TestBrowserConnectivityOfflineAndOnlineRecovery(t *testing.T) {
	t.Parallel()

	var (
		songsOnce  sync.Once
		searchOnce sync.Once
		songsCh    = make(chan struct{})
		searchCh   = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/downloads":
			_, _ = w.Write([]byte(`{"downloads":[],"event_cursor":1,"status_counts":{}}`))
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case "/api/v1/accounts":
			_, _ = w.Write([]byte(`{"accounts":[]}`))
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

	// Simulate active live state with failed Library (non-default US account) and Search views.
	runUI(func() {
		s.Conn = client.ConnState{Phase: client.Live}
		s.Library.AppleKind = "songs"
		s.Library.AppleAccount = "us"
		s.Library.AppleStatus = store.SearchFailed
		s.Library.AppleErr = "network error"
		s.OpenLibrary()
		s.Library.AppleStatus = store.SearchFailed
		s.Library.AppleErr = "network error"
		s.Search.Term = "Taylor"
		s.Search.Status = store.SearchFailed
		s.Search.Err = "network error"

		if !hasFailedBrowserView(s) {
			t.Fatalf("expected hasFailedBrowserView=true for failed Library/Search")
		}

		// Browser offline event immediately turns Conn.Phase Offline without wiping views.
		a.applyBrowserOffline()
		if s.Conn.Phase != client.Offline {
			t.Fatalf("Conn.Phase after applyBrowserOffline = %v, want Offline", s.Conn.Phase)
		}
		if !s.Library.Open() || s.Library.AppleAccount != "us" || s.Search.Term != "Taylor" {
			t.Fatalf("applyBrowserOffline unexpectedly wiped view state: libOpen=%v acc=%q term=%q",
				s.Library.Open(), s.Library.AppleAccount, s.Search.Term)
		}

		// Browser online event reconnects immediately and re-fetches active Library (US songs) & Search.
		a.applyBrowserOnline()
	})
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	for _, wait := range []struct {
		name string
		ch   <-chan struct{}
	}{
		{name: "apple-library/songs?account=us", ch: songsCh},
		{name: "search?term=Taylor", ch: searchCh},
	} {
		select {
		case <-wait.ch:
		case <-timeout.C:
			t.Fatalf("online recovery did not re-fetch %s", wait.name)
		}
	}
	runUI(func() {
		if !s.Library.Open() || s.Library.Kind() != "songs" || s.Library.AppleAccount != "us" {
			t.Fatalf("restored Library state = (open=%v, kind=%q, acc=%q), want (true, songs, us)",
				s.Library.Open(), s.Library.Kind(), s.Library.AppleAccount)
		}
		// Resume while already Live also retries any view left in SearchFailed.
		s.Conn = client.ConnState{Phase: client.Live}
		s.Library.AppleStatus = store.SearchFailed
		s.Library.AppleErr = "transient"
		a.applyBrowserResume()
		if s.Library.AppleStatus == store.SearchFailed {
			t.Fatalf("applyBrowserResume did not trigger retry for failed Library")
		}
	})
}
