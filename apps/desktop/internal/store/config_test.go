package store

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// fakeBackend answers the configuration and login routes as the API
// contract describes them (internal/api/openapi.yaml), and 404 elsewhere.
type fakeBackend struct {
	mu     sync.Mutex
	config map[string]map[string]any
	bodies []string
	// old answers /config 404, as a backend older than the route.
	old   bool
	reads int
	// pending is the answers' pending_restart; down is how many reads of
	// /config fail after a restart request, as while the backend restarts.
	pending   []string
	down      int
	restarted bool
	// stall holds POST /wrapper/login until it is closed or the client
	// goes away; stalled and gone get a value as each happens.
	stall         chan struct{}
	stalled, gone chan struct{}
}

// body is the i-th request body the backend read.
func (f *fakeBackend) body(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.bodies) {
		return ""
	}
	return f.bodies[i]
}

func (f *fakeBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	stall := f.stall
	f.mu.Unlock()
	if stall != nil && r.URL.Path == "/api/v1/wrapper/login" {
		// A server sees the client go away only once the body is read, as
		// the backend's handler reads it before it calls the wrapper.
		_, _ = io.Copy(io.Discard, r.Body)
		f.stalled <- struct{}{}
		select {
		case <-stall:
		case <-r.Context().Done():
			f.gone <- struct{}{}
			return
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(status int, v any) { testkit.Reply(w, status, v) }
	fail := func(status int, code, msg string) { testkit.Fail(w, status, code, msg) }
	body, _ := io.ReadAll(r.Body)
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/config":
		f.reads++
		if f.old {
			http.NotFound(w, r)
			return
		}
		if f.restarted && f.down > 0 {
			f.down--
			fail(http.StatusServiceUnavailable, "unavailable", "restarting")
			return
		}
		reply(http.StatusOK, map[string]any{"config": f.config, "persisted": true, "pending_restart": f.pending})
	case "POST /api/v1/system/restart":
		f.restarted, f.pending = true, nil
		reply(http.StatusAccepted, map[string]string{"status": "restarting"})
	case "GET /api/v1/health":
		reply(http.StatusOK, client.Health{Status: "ok"})
	case "PUT /api/v1/config":
		f.bodies = append(f.bodies, string(body))
		var patch map[string]map[string]any
		_ = json.Unmarshal(body, &patch)
		if n, ok := patch["download"]["max_attempts"].(float64); ok && n > 10 {
			fail(http.StatusUnprocessableEntity, "invalid_config", "download.max_attempts must be between 1 and 10")
			return
		}
		for section, keys := range patch {
			for k, v := range keys {
				f.config[section][k] = v
			}
		}
		reply(http.StatusOK, map[string]any{"config": f.config, "persisted": true, "pending_restart": f.pending})
	case "POST /api/v1/wrapper/login":
		f.bodies = append(f.bodies, string(body))
		reply(http.StatusAccepted, map[string]string{"status": "needs_2fa", "login_id": "l-1"})
	case "POST /api/v1/wrapper/login/l-1/2fa":
		f.bodies = append(f.bodies, string(body))
		if string(body) == `{"two_step_code":"12345"}` {
			fail(http.StatusBadRequest, "invalid_request", "a two-step code is six digits")
			return
		}
		fail(http.StatusUnauthorized, "authentication_failed", "wrong code")
	default:
		http.NotFound(w, r)
	}
}

func TestSetConfigSendsOneKeyAndKeepsTheOldValueWhenRefused(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{
		"download": {"cover_size": "5000x5000", "max_attempts": 3, "embed_cover": true},
	}}
	s, settle := live(t, f)
	s.WatchConfig()
	settle(func() bool { return s.Config.Values != nil })

	s.SetConfig("download.cover_size", "3000x3000")
	if v := s.Config.Value("download.cover_size"); v != "3000x3000" {
		t.Errorf("while it saves the field shows %v; want the new value", v)
	}
	read := time.Now().Add(-time.Second)
	s.Server.Read = read
	settle(func() bool { return !s.Config.Saving["download.cover_size"] })
	// The server's state reads again at once, and the last read stays on
	// screen meanwhile: cards that show it do not drop out for a frame.
	if !s.Server.Read.Equal(read) || !s.Server.stale {
		t.Errorf("after a saved change: read %v (was %v), stale %v", s.Server.Read, read, s.Server.stale)
	}
	if got := f.body(0); got != `{"download":{"cover_size":"3000x3000"}}` {
		t.Errorf("PUT body %s; want the one key, which the backend merges", got)
	}
	if v := s.Config.Value("download.cover_size"); v != "3000x3000" {
		t.Errorf("saved %v", v)
	}

	s.SetConfig("download.max_attempts", 11)
	settle(func() bool { return !s.Config.Saving["download.max_attempts"] })
	if v := s.Config.Value("download.max_attempts"); v != 3.0 {
		t.Errorf("after a refusal the field shows %v; want the saved 3", v)
	}
	if msg := s.Config.Failed["download.max_attempts"]; msg != "download.max_attempts must be between 1 and 10" {
		t.Errorf("refusal reads %q; want the backend's message", msg)
	}
	if v := s.Config.Refused["download.max_attempts"]; v != 11 {
		t.Errorf("the refused value is %v; want 11, which the field shows with the reason", v)
	}
	s.SetConfig("download.max_attempts", 4)
	if _, ok := s.Config.Refused["download.max_attempts"]; ok || s.Config.Failed["download.max_attempts"] != "" {
		t.Errorf("a new change kept the old refusal: %q", s.Config.Failed["download.max_attempts"])
	}
	settle(func() bool { return !s.Config.Saving["download.max_attempts"] })
}

func TestCancelEndsTheLoginOnTheBackend(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{}, stall: make(chan struct{}),
		stalled: make(chan struct{}, 1), gone: make(chan struct{}, 1)}
	s, settle := live(t, f)
	s.StartLogin("someone@example.invalid", "not-a-real-password")
	if !s.Login.Busy {
		t.Fatal("the login is not under way")
	}
	wait := func(c chan struct{}, what string) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(testkit.Stall):
			t.Fatal(what)
		}
	}
	wait(f.stalled, "the login never reached the backend")
	s.CancelLogin()
	if s.Login.Busy || s.Login.LoginID != "" || s.Login.Err != "" {
		t.Fatalf("after Cancel %+v; want the form back", s.Login)
	}
	wait(f.gone, "the backend never saw the canceled request go away")
	// A retry right away is a login of its own: the canceled answer, posted
	// late, does not end it.
	f.mu.Lock()
	close(f.stall)
	f.stall = nil
	f.mu.Unlock()
	s.StartLogin("someone@example.invalid", "not-a-real-password")
	settle(func() bool { return !s.Login.Busy })
	if s.Login.LoginID != "l-1" || s.Login.Err != "" {
		t.Fatalf("the retry %+v; want the code step", s.Login)
	}
}

func TestLoginAsksForTheCodeAndSaysWhyItFailed(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{}}
	s, settle := live(t, f)
	s.StartLogin("someone@example.com", "not-a-real-password")
	settle(func() bool { return !s.Login.Busy })
	if s.Login.LoginID != "l-1" || s.Login.Err != "" {
		t.Fatalf("after the first step %+v; want the code step", s.Login)
	}
	// A local wrapper keeps the login waiting after a code that is not six
	// digits (internal/api/openapi.yaml, submitWrapperTwoStepCode).
	s.SubmitCode("12345")
	settle(func() bool { return !s.Login.Busy })
	if s.Login.LoginID != "l-1" || s.Login.Code != "invalid_request" {
		t.Fatalf("after a malformed code %+v; want the code step kept", s.Login)
	}
	s.SubmitCode("123456")
	settle(func() bool { return !s.Login.Busy })
	if s.Login.LoginID != "" || s.Login.Code != "authentication_failed" {
		t.Errorf("after a wrong code %+v; want the login over with authentication_failed", s.Login)
	}
	if got := f.body(2); got != `{"two_step_code":"123456"}` {
		t.Errorf("2fa body %s", got)
	}
}

func TestAFailedConfigReadWaitsBeforeTheNext(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{old: true}
	s, settle := live(t, f)
	now := time.Now()
	s.now = func() time.Time { return now }
	s.WatchConfig()
	settle(func() bool { return s.Config.Err != "" })
	// Views call WatchConfig every frame; hovering redraws many a second.
	for range 5 {
		s.WatchConfig()
	}
	now = now.Add(ServerEvery)
	s.WatchConfig()
	settle(func() bool { return !s.Config.reading })
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reads != 2 {
		t.Errorf("%d reads of /config; want one, then one more after ServerEvery", f.reads)
	}
}

// A key another client changed shows within ServerEvery, while a view that
// shows the configuration is on screen: the configuration is read again,
// not once per connection.
func TestAConfigChangedElsewhereShowsOnTheNextRead(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{"download": {"overwrite_existing": false}}}
	s, settle := live(t, f)
	now := time.Now()
	s.now = func() time.Time { return now }
	s.WatchConfig()
	settle(func() bool { return s.Config.Values != nil && !s.Config.reading })
	if s.Config.Value("download.overwrite_existing") != false {
		t.Fatalf("first read: %v", s.Config.Value("download.overwrite_existing"))
	}
	f.mu.Lock()
	f.config["download"]["overwrite_existing"] = true
	f.mu.Unlock()
	// Within the interval the views' every-frame calls read nothing.
	for range 5 {
		s.WatchConfig()
	}
	if s.Config.reading {
		t.Fatal("read again before ServerEvery")
	}
	now = now.Add(ServerEvery)
	s.WatchConfig()
	settle(func() bool { return !s.Config.reading })
	if got := s.Config.Value("download.overwrite_existing"); got != true {
		t.Errorf("after ServerEvery the setting reads %v, want the console's true", got)
	}
}

// A read sent before this app's own change was answered never puts the old
// value back.
func TestAConfigReadSentBeforeAChangeDoesNotUndoIt(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{"download": {"max_attempts": 3}}}
	s, settle := live(t, f)
	now := time.Now()
	s.now = func() time.Time { return now }
	s.WatchConfig()
	settle(func() bool { return s.Config.Values != nil && !s.Config.reading })
	now = now.Add(ServerEvery)
	s.WatchConfig()
	// The change is answered while that read is out.
	s.Config.edits++
	settle(func() bool { return !s.Config.reading })
	if v := s.Config.Value("download.max_attempts"); v != float64(3) {
		t.Fatalf("setup: %v", v)
	}
	f.mu.Lock()
	f.config["download"]["max_attempts"] = 9
	f.mu.Unlock()
	now = now.Add(ServerEvery)
	s.WatchConfig()
	s.Config.edits++
	settle(func() bool { return !s.Config.reading })
	if v := s.Config.Value("download.max_attempts"); v != float64(3) {
		t.Errorf("a read that left before the change landed set %v", v)
	}
}

// A restart keeps the configuration on screen while the backend is down: the
// reads that fail meanwhile set no Err and are retried, and the read that
// answers clears PendingRestart and Restarting together.
func TestRestartKeepsTheValuesUntilTheBackendAnswers(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{"download": {"max_running_jobs": 4}}, pending: []string{"download.max_running_jobs"}, down: 2}
	s, settle := live(t, f)
	now := time.Now()
	s.now = func() time.Time { return now }
	s.WatchConfig()
	settle(func() bool { return s.Config.Values != nil })
	if len(s.Config.PendingRestart) != 1 {
		t.Fatalf("pending %q; want the one key", s.Config.PendingRestart)
	}
	s.RestartServer()
	settle(func() bool { return s.Config.stale })
	for i := 0; i < 3; i++ {
		if s.Config.Values == nil || s.Config.Err != "" || !s.Config.Restarting {
			t.Fatalf("read %d while restarting: values %v, err %q, restarting %v", i, s.Config.Values, s.Config.Err, s.Config.Restarting)
		}
		now = now.Add(restartPoll)
		s.WatchConfig()
		settle(func() bool { return !s.Config.reading })
	}
	if s.Config.Restarting || s.Config.stale || len(s.Config.PendingRestart) != 0 || s.Config.Values == nil {
		t.Errorf("after the backend answered: restarting %v, stale %v, pending %q", s.Config.Restarting, s.Config.stale, s.Config.PendingRestart)
	}
}

func TestAutoRestartPreservesServerHealthAndRefreshesImmediatelyOnRecovery(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{"catalog": {"language": ""}}, pending: []string{"catalog.language"}, down: 2}
	s, settle := live(t, f)
	s.AutoRestart = true
	now := time.Now()
	s.now = func() time.Time { return now }

	// Seed a healthy server snapshot as Settings already has on screen.
	s.Server.Health = &client.Health{Status: "ok"}
	s.Server.Read = now

	s.SetConfig("catalog.language", "zh-Hans_CN")
	settle(func() bool { return s.Config.Restarting && s.Config.stale })

	// While restarting, WatchServer must not overwrite the healthy state with
	// connection-refused errors.
	s.WatchServer()
	if s.Server.reading || s.Server.Health == nil || s.Server.HealthErr != "" {
		t.Fatalf("during restart, server snapshot was disrupted: reading=%v health=%v err=%q", s.Server.reading, s.Server.Health, s.Server.HealthErr)
	}

	// Poll config until the restarted backend comes back.
	for range 3 {
		now = now.Add(restartPoll)
		s.WatchConfig()
		settle(func() bool { return !s.Config.reading })
	}
	if s.Config.Restarting || s.Config.stale || len(s.Config.PendingRestart) != 0 {
		t.Fatalf("after restart recovery: restarting=%v stale=%v pending=%q", s.Config.Restarting, s.Config.stale, s.Config.PendingRestart)
	}
	// WatchConfig recovery immediately triggers a fresh server read (even within ServerEvery).
	settle(func() bool { return !s.Server.reading })
	if s.Server.Read.Before(now) {
		t.Errorf("server state was not immediately refreshed after restart recovery (read=%v, now=%v)", s.Server.Read, now)
	}
}

func TestLoginKeepsTheLastErrorUntilTheNextAnswer(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{}}
	s, settle := live(t, f)
	s.Login = Login{Err: "wrong", Code: "authentication_failed"}
	s.StartLogin("someone@example.com", "not-a-real-password")
	if !s.Login.Busy || s.Login.Err != "wrong" || s.Login.Since.IsZero() {
		t.Fatalf("while the step runs %+v; want the last error kept and the start noted", s.Login)
	}
	settle(func() bool { return !s.Login.Busy })
	if s.Login.LoginID != "l-1" || s.Login.Err != "" || s.Login.Code != "" {
		t.Errorf("after the answer %+v; want the code step with the error gone", s.Login)
	}
}

// EnableLibrarySync resets stale anchors strictly before enabling account
// switches and library_sync.enabled so no watcher tick can read an old anchor.
func TestEnableLibrarySyncResetsAnchorBeforeEnabling(t *testing.T) {
	t.Parallel()
	var (
		mu    sync.Mutex
		order []string
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/library-sync/reset":
			mu.Lock()
			order = append(order, r.Method+" "+r.URL.Path)
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, map[string]any{"account": "a1", "cleared": 50})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/accounts/a1":
			mu.Lock()
			order = append(order, r.Method+" "+r.URL.Path)
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, client.Account{ID: "a1", Enabled: true, LibrarySync: true, AppleLibrary: true, State: client.AccountActive})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
			mu.Lock()
			order = append(order, r.Method+" "+r.URL.Path)
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, map[string]any{
				"config":    map[string]any{"library_sync": map[string]any{"enabled": true}},
				"persisted": true,
			})
		default:
			http.NotFound(w, r)
		}
	})
	s, settle := live(t, mux)
	s.Server.Accounts = []client.Account{{ID: "a1", Enabled: true, LibrarySync: false, AppleLibrary: true, State: client.AccountActive}}
	s.Server.Sync = &client.LibrarySync{Accounts: []client.LibrarySyncAccount{{AccountID: "a1", AnchorSize: 50}}}
	s.Config.Values = map[string]any{"library_sync": map[string]any{"enabled": false}}

	s.EnableLibrarySync(true, []string{"a1"}, nil, []string{"a1"})
	settle(func() bool {
		enabled, _ := s.Config.Value("library_sync.enabled").(bool)
		return !s.AccountChanging() && s.Config.edits > 0 && !s.Config.Saving["library_sync.enabled"] && enabled && s.Server.Accounts[0].LibrarySync
	})

	mu.Lock()
	got := append([]string(nil), order...)
	mu.Unlock()
	want := []string{
		"POST /api/v1/library-sync/reset",
		"PATCH /api/v1/accounts/a1",
		"PUT /api/v1/config",
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("request order = %v, want %v", got, want)
	}
	if s.Server.Sync.Accounts[0].AnchorSize != 0 {
		t.Errorf("cached AnchorSize = %d, want 0 after reset", s.Server.Sync.Accounts[0].AnchorSize)
	}
}

// When resetting a stale anchor fails, EnableLibrarySync aborts without
// turning on the account or master switch so historical albums cannot be queued.
func TestEnableLibrarySyncAbortsWhenAnchorResetFails(t *testing.T) {
	t.Parallel()
	var (
		mu    sync.Mutex
		calls []string
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/library-sync/reset":
			mu.Lock()
			calls = append(calls, r.Method+" "+r.URL.Path)
			mu.Unlock()
			testkit.Fail(w, http.StatusInternalServerError, "internal_error", "db locked")
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/accounts/a1",
			r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
			mu.Lock()
			calls = append(calls, r.Method+" "+r.URL.Path)
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, map[string]any{})
		default:
			http.NotFound(w, r)
		}
	})
	s, settle := live(t, mux)
	s.Server.Accounts = []client.Account{{ID: "a1", Enabled: true, LibrarySync: false, State: client.AccountActive}}
	s.Config.Values = map[string]any{"library_sync": map[string]any{"enabled": false}}

	s.EnableLibrarySync(true, []string{"a1"}, nil, []string{"a1"})
	settle(func() bool { return !s.AccountChanging() && s.Notice.Error })

	mu.Lock()
	got := append([]string(nil), calls...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "POST /api/v1/library-sync/reset" {
		t.Fatalf("expected abort after failed reset, got calls=%v", got)
	}
	if enabled, _ := s.Config.Value("library_sync.enabled").(bool); enabled {
		t.Errorf("library_sync.enabled flipped true despite failed anchor reset")
	}
	if s.Server.Accounts[0].LibrarySync {
		t.Errorf("account LibrarySync flipped true despite failed anchor reset")
	}
}

func TestAutoRestartReconcilesOutOfOrderRestartRequiredSave(t *testing.T) {
	t.Parallel()
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var (
		mu             sync.Mutex
		maxJobs        = 2
		maxAttempts    = 3
		pendingRestart []string
		restarts       int
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
			var body map[string]map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if jobsPatch, ok := body["jobs"]; ok {
				if _, isRestart := jobsPatch["max_running_jobs"]; isRestart {
					close(firstEntered)
					<-releaseFirst
					mu.Lock()
					maxJobs = 4
					pendingRestart = []string{"jobs.max_running_jobs"}
					cfgSnap := map[string]any{"jobs": map[string]any{"max_running_jobs": maxJobs, "max_attempts": maxAttempts}}
					prSnap := append([]string(nil), pendingRestart...)
					mu.Unlock()
					testkit.Reply(w, http.StatusOK, map[string]any{"config": cfgSnap, "persisted": true, "pending_restart": prSnap})
					return
				}
				mu.Lock()
				maxAttempts = 5
				cfgSnap := map[string]any{"jobs": map[string]any{"max_running_jobs": maxJobs, "max_attempts": maxAttempts}}
				prSnap := append([]string(nil), pendingRestart...)
				mu.Unlock()
				testkit.Reply(w, http.StatusOK, map[string]any{"config": cfgSnap, "persisted": true, "pending_restart": prSnap})
				return
			}
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/config":
			mu.Lock()
			cfgSnap := map[string]any{"jobs": map[string]any{"max_running_jobs": maxJobs, "max_attempts": maxAttempts}}
			prSnap := append([]string(nil), pendingRestart...)
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, map[string]any{"config": cfgSnap, "persisted": true, "pending_restart": prSnap})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/system/restart":
			mu.Lock()
			restarts++
			pendingRestart = nil
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, map[string]any{"status": "restarting"})
		case r.URL.Path == "/api/v1/health":
			testkit.Reply(w, http.StatusOK, client.Health{Status: "ok"})
		default:
			testkit.Reply(w, http.StatusOK, map[string]any{})
		}
	})
	s, settle := live(t, mux)
	s.AutoRestart = true
	now := time.Now()
	s.now = func() time.Time { return now }

	s.SetConfig("jobs.max_running_jobs", 4)
	<-firstEntered
	s.SetConfig("jobs.max_attempts", 5)
	settle(func() bool { return !s.Config.Saving["jobs.max_attempts"] })

	close(releaseFirst)
	settle(func() bool { return !s.Config.Saving["jobs.max_running_jobs"] })

	// WatchConfig reconciles the out-of-order save and triggers the deferred auto-restart.
	s.WatchConfig()
	settle(func() bool { return s.Config.Restarting && s.Config.stale })

	now = now.Add(restartPoll)
	s.WatchConfig()
	settle(func() bool { return !s.Config.reading && !s.Config.Restarting })

	mu.Lock()
	gotRestarts := restarts
	mu.Unlock()
	if gotRestarts != 1 {
		t.Fatalf("restarts = %d, want 1", gotRestarts)
	}
}

func TestSetConfigSerializesAndCoalescesSameKeyWrites(t *testing.T) {
	t.Parallel()
	var (
		mu             sync.Mutex
		inFlight       int
		maxConcurrent  int
		sentTags       [][]string
		serverTags     []string
		firstEntered   = make(chan struct{})
		releaseFirst   = make(chan struct{})
		firstEnteredOK bool
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
			var body struct {
				Download struct {
					DisabledTags []string `json:"disabled_tags"`
				} `json:"download"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			inFlight++
			if inFlight > maxConcurrent {
				maxConcurrent = inFlight
			}
			first := !firstEnteredOK
			if first {
				firstEnteredOK = true
			}
			mu.Unlock()
			if first {
				close(firstEntered)
				<-releaseFirst
			}
			mu.Lock()
			inFlight--
			serverTags = append([]string(nil), body.Download.DisabledTags...)
			sentTags = append(sentTags, append([]string(nil), serverTags...))
			snap := append([]string(nil), serverTags...)
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, map[string]any{
				"config":    map[string]any{"download": map[string]any{"disabled_tags": snap}},
				"persisted": true,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/config":
			mu.Lock()
			snap := append([]string(nil), serverTags...)
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, map[string]any{
				"config":    map[string]any{"download": map[string]any{"disabled_tags": snap}},
				"persisted": true,
			})
		default:
			testkit.Reply(w, http.StatusOK, map[string]any{})
		}
	})
	s, settle := live(t, mux)
	const key = "download.disabled_tags"
	s.SetConfig(key, []string{"TITLESORT"})
	<-firstEntered

	// Rapid toggles while the first PUT is still in flight must update the
	// optimistic value immediately, never fire concurrent PUTs for the same key,
	// and coalesce into one follow-up PUT with the latest value.
	s.SetConfig(key, []string{"TITLESORT", "ARTISTSORT"})
	s.SetConfig(key, []string{"TITLESORT", "ARTISTSORT", "ALBUMARTISTSORT"})
	if got := s.Config.Value(key); !reflect.DeepEqual(got, []string{"TITLESORT", "ARTISTSORT", "ALBUMARTISTSORT"}) {
		t.Fatalf("optimistic value while queued = %v, want 3 tags", got)
	}

	close(releaseFirst)
	settle(func() bool { return !s.Config.Saving[key] })

	mu.Lock()
	gotMax := maxConcurrent
	gotSent := sentTags
	gotServer := serverTags
	mu.Unlock()
	if gotMax != 1 {
		t.Fatalf("max concurrent same-key PUTs = %d, want 1", gotMax)
	}
	wantSent := [][]string{
		{"TITLESORT"},
		{"TITLESORT", "ARTISTSORT", "ALBUMARTISTSORT"},
	}
	if !reflect.DeepEqual(gotSent, wantSent) {
		t.Fatalf("PUT sequence = %v, want %v", gotSent, wantSent)
	}
	wantFinal := []string{"TITLESORT", "ARTISTSORT", "ALBUMARTISTSORT"}
	if !reflect.DeepEqual(gotServer, wantFinal) {
		t.Fatalf("server disabled_tags = %v, want %v", gotServer, wantFinal)
	}
	if got := s.Config.Value(key); !reflect.DeepEqual(got, []any{"TITLESORT", "ARTISTSORT", "ALBUMARTISTSORT"}) {
		t.Fatalf("client final disabled_tags = %v, want %v", got, wantFinal)
	}
}

func TestClearRemoteWrapperDiscardsQueuedTokenSave(t *testing.T) {
	t.Parallel()
	var (
		mu             sync.Mutex
		addr           = "https://wrapper.example.com"
		token          = "initial"
		sentTokens     []string
		firstEntered   = make(chan struct{})
		releaseFirst   = make(chan struct{})
		firstEnteredOK bool
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
			var body struct {
				Wrapper map[string]string `json:"wrapper"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			tok, hasTok := body.Wrapper["token"]
			_, hasAddr := body.Wrapper["address"]
			mu.Lock()
			hold := hasTok && !hasAddr && !firstEnteredOK
			if hold {
				firstEnteredOK = true
			}
			if a, ok := body.Wrapper["address"]; ok {
				addr = a
			}
			if hasTok {
				token = tok
				sentTokens = append(sentTokens, tok)
			}
			snap := map[string]any{"wrapper": map[string]any{"address": addr, "token": token}}
			mu.Unlock()
			if hold {
				close(firstEntered)
				<-releaseFirst
			}
			testkit.Reply(w, http.StatusOK, map[string]any{"config": snap, "persisted": true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/config":
			mu.Lock()
			snap := map[string]any{"wrapper": map[string]any{"address": addr, "token": token}}
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, map[string]any{"config": snap, "persisted": true})
		default:
			testkit.Reply(w, http.StatusOK, map[string]any{})
		}
	})
	s, settle := live(t, mux)
	s.SetConfig("wrapper.token", "tok-a")
	<-firstEntered
	// Queue a second token while tok-a is still in flight, then clear wrapper.
	s.SetConfig("wrapper.token", "tok-b")
	s.ClearRemoteWrapper()
	settle(func() bool { return !s.Config.Saving["wrapper.address"] })

	// Release tok-a; the superseded tok-b must never be flushed afterward.
	close(releaseFirst)
	settle(func() bool { return !s.Config.inFlight["wrapper.token"] })

	mu.Lock()
	gotSent := append([]string(nil), sentTokens...)
	gotAddr := addr
	gotToken := token
	mu.Unlock()
	if !reflect.DeepEqual(gotSent, []string{"tok-a", ""}) {
		t.Fatalf("wrapper.token PUTs = %v, want [tok-a \"\"]", gotSent)
	}
	if gotAddr != "" || gotToken != "" {
		t.Fatalf("server wrapper = (%q, %q), want both empty", gotAddr, gotToken)
	}
	if got := s.Config.Value("wrapper.token"); got != "" {
		t.Fatalf("client wrapper.token = %v, want empty", got)
	}
}

func TestClearRemoteWrapperRestoresEnabledWhenPaused(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		gotPatch map[string]any
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
			var body struct {
				Wrapper map[string]any `json:"wrapper"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotPatch = body.Wrapper
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, map[string]any{
				"config":    map[string]any{"wrapper": map[string]any{"enabled": true, "address": "", "token": ""}},
				"persisted": true,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/config":
			testkit.Reply(w, http.StatusOK, map[string]any{
				"config":    map[string]any{"wrapper": map[string]any{"enabled": false, "address": "https://wrapper.example.com", "token": "secret"}},
				"persisted": true,
			})
		default:
			testkit.Reply(w, http.StatusOK, map[string]any{})
		}
	})
	s, settle := live(t, mux)
	s.WatchConfig()
	settle(func() bool { return s.Config.Values != nil })

	s.ClearRemoteWrapper()
	settle(func() bool { return !s.Config.Saving["wrapper.address"] })

	mu.Lock()
	patch := gotPatch
	mu.Unlock()
	if patch["address"] != "" || patch["token"] != "" || patch["enabled"] != true {
		t.Fatalf("ClearRemoteWrapper patch = %v, want address=\"\" token=\"\" enabled=true", patch)
	}
	if got := s.Config.Value("wrapper.enabled"); got != true {
		t.Fatalf("wrapper.enabled after clear = %v, want true", got)
	}
}

func TestEnableLibrarySyncToastReflectsMasterState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		initialOn    bool
		enableMaster bool
		want         string
	}{
		{"master stays off", false, false, locales.SyncGuideAlsoEnableMasterHelp()},
		{"master already on", true, false, locales.StoreLibrarySyncEnabled()},
		{"master turned on", false, true, locales.StoreLibrarySyncEnabled()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/accounts/a1":
					testkit.Reply(w, http.StatusOK, client.Account{ID: "a1", Enabled: true, LibrarySync: true, State: client.AccountActive})
				case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
					testkit.Reply(w, http.StatusOK, map[string]any{"config": map[string]any{"library_sync": map[string]any{"enabled": true}}, "persisted": true})
				default:
					testkit.Reply(w, http.StatusOK, map[string]any{})
				}
			})
			s, settle := live(t, mux)
			s.Server.Accounts = []client.Account{{ID: "a1", Enabled: true, State: client.AccountActive}}
			s.Config.Values = map[string]any{"library_sync": map[string]any{"enabled": tc.initialOn}}
			s.EnableLibrarySync(tc.enableMaster, []string{"a1"}, nil, nil)
			settle(func() bool {
				return !s.AccountChanging() && !s.Config.Saving["library_sync.enabled"] && s.Notice.Text != ""
			})
			if s.Notice.Error || s.Notice.Text != tc.want {
				t.Fatalf("notice = %+v, want %q", s.Notice, tc.want)
			}
		})
	}
}

func TestEnableLibrarySyncDeduplicatesAndPreservesVersion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var resetCalls, patchCalls, putCalls, listCalls atomic.Int32
		resetHit, listHit := make(chan struct{}, 4), make(chan struct{}, 2)
		resetGate, listGate := make(chan struct{}), make(chan struct{})
		var relReset, relList sync.Once
		acc := func(on bool) client.Account {
			return client.Account{ID: "a1", Enabled: true, LibrarySync: on, AppleLibrary: true, State: client.AccountActive}
		}
		s, th := liveInProc(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/accounts":
				stale := listCalls.Add(1) == 1
				if stale {
					listHit <- struct{}{}
					<-listGate
				}
				testkit.Reply(w, http.StatusOK, client.AccountList{Accounts: []client.Account{acc(!stale)}})
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/library-sync/reset":
				n := resetCalls.Add(1)
				resetHit <- struct{}{}
				if n == 1 {
					<-resetGate
					testkit.Fail(w, http.StatusInternalServerError, "internal_error", "reset failed")
					return
				}
				testkit.Reply(w, http.StatusOK, map[string]any{"account": "a1", "cleared": 50})
			case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/accounts/a1":
				patchCalls.Add(1)
				testkit.Reply(w, http.StatusOK, acc(true))
			case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
				putCalls.Add(1)
				testkit.Reply(w, http.StatusOK, map[string]any{"config": map[string]any{"library_sync": map[string]any{"enabled": true}}, "persisted": true})
			default:
				testkit.Reply(w, http.StatusOK, map[string]any{})
			}
		}))
		settle := th.Until
		t.Cleanup(func() {
			relReset.Do(func() { close(resetGate) })
			relList.Do(func() { close(listGate) })
		})
		s.Server.Accounts = []client.Account{acc(false)}
		s.Server.Sync = &client.LibrarySync{Accounts: []client.LibrarySyncAccount{{AccountID: "a1", AnchorSize: 50}}}
		s.Config.Values = map[string]any{"library_sync": map[string]any{"enabled": false}}

		s.WatchAccounts()
		testkit.Await(t, listHit)
		s.EnableLibrarySync(true, []string{"a1"}, nil, []string{"a1"})
		testkit.Await(t, resetHit)
		s.EnableLibrarySync(true, []string{"a1"}, nil, []string{"a1"})
		synctest.Wait()
		select {
		case <-resetHit:
			t.Fatal("duplicate concurrent EnableLibrarySync fired")
		default:
		}
		relReset.Do(func() { close(resetGate) })
		settle(func() bool { return !s.AccountChanging() && s.Notice.Error })
		s.EnableLibrarySync(true, []string{"a1"}, nil, []string{"a1"})
		settle(func() bool {
			on, _ := s.Config.Value("library_sync.enabled").(bool)
			return !s.AccountChanging() && on && !s.Config.Saving["library_sync.enabled"] && s.Server.Accounts[0].LibrarySync
		})
		relList.Do(func() { close(listGate) })
		settle(func() bool { return !s.accountsReading })
		if !s.Server.Accounts[0].LibrarySync || resetCalls.Load() != 2 || patchCalls.Load() != 1 || putCalls.Load() != 1 {
			t.Fatalf("post-retry: sync=%v calls=%d/%d/%d", s.Server.Accounts[0].LibrarySync, resetCalls.Load(), patchCalls.Load(), putCalls.Load())
		}
	})
}

func TestSetRemoteWrapperSupersededStillNotifiesDone(t *testing.T) {
	t.Parallel()
	firstHit, firstGate := make(chan struct{}, 2), make(chan struct{})
	var rel sync.Once
	var puts atomic.Int32
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/api/v1/config" {
			if puts.Add(1) == 1 {
				firstHit <- struct{}{}
				<-firstGate
			}
			testkit.Reply(w, http.StatusOK, map[string]any{"config": map[string]any{"wrapper": map[string]any{"address": ""}}, "persisted": true})
			return
		}
		testkit.Reply(w, http.StatusOK, map[string]any{})
	}))
	t.Cleanup(func() { rel.Do(func() { close(firstGate) }) })

	var gotErr string
	var called bool
	s.SetRemoteWrapper("https://first.example.com", "tok1", func(err string) {
		called = true
		gotErr = err
	})
	testkit.Await(t, firstHit)
	s.ClearRemoteWrapper()
	settle(func() bool { return !s.Config.Saving["wrapper.address"] })
	rel.Do(func() { close(firstGate) })
	settle(func() bool { return called })
	if gotErr != ErrSaveSuperseded {
		t.Fatalf("superseded done err = %q, want %q", gotErr, ErrSaveSuperseded)
	}
}
