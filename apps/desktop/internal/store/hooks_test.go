package store

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestHooksLoadErrorCachePreservationAndRefreshRecovery(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		failMsg  = "hooks storage unavailable"
		hookList = client.Hooks{
			Enabled: true,
			Entries: []client.HookEntry{
				{Name: "notify", Type: "webhook", Enabled: true, Origin: "https://ntfy.sh", Events: []string{"job_finished"}},
			},
		}
		hookGets int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads":
			_ = json.NewEncoder(w).Encode(client.DownloadList{Downloads: []domain.Job{}, EventCursor: 1})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/health":
			_ = json.NewEncoder(w).Encode(client.Health{Status: "ok"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/system":
			_ = json.NewEncoder(w).Encode(client.SystemInfo{Version: "2.5.3"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/wrapper/status":
			_ = json.NewEncoder(w).Encode(client.WrapperStatus{Ready: true, LoggedIn: true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/accounts":
			_ = json.NewEncoder(w).Encode(client.AccountList{Accounts: []client.Account{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/stats":
			_ = json.NewEncoder(w).Encode(client.Stats{Days: StatsDays})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library-sync":
			_ = json.NewEncoder(w).Encode(client.LibrarySync{})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/rules":
			_ = json.NewEncoder(w).Encode(client.Rules{Rules: []client.Rule{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/rules/catalog":
			_ = json.NewEncoder(w).Encode(map[string]any{"processors": []client.RuleProcessor{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/hooks/presets":
			_ = json.NewEncoder(w).Encode(map[string]any{"presets": []client.HookPreset{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/logs":
			_ = json.NewEncoder(w).Encode(map[string]any{"logs": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/hooks":
			mu.Lock()
			hookGets++
			errText := failMsg
			snap := hookList
			mu.Unlock()
			if errText != "" {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"code": "internal_error", "message": errText},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(snap)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/hooks":
			var body struct {
				Enabled bool `json:"enabled"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			hookList.Enabled = body.Enabled
			snap := hookList
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(snap)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	posted := make(chan func(), 128)
	s := New(func(fn func()) { posted <- fn }, nil)
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.Connect(c)
	t.Cleanup(s.Close)

	settle := func(done func() bool) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for !done() {
			select {
			case fn := <-posted:
				fn()
			case <-deadline:
				t.Fatal("timed out waiting for store to settle")
			}
		}
	}
	settle(func() bool { return s.Conn.Phase == client.Live })

	// 1. Initial load fails: Hooks stays nil and HooksErr captures the backend error reason.
	s.WatchServer()
	settle(func() bool { return !s.Server.Read.IsZero() && !s.Server.reading })
	if s.Server.Hooks != nil {
		t.Fatalf("expected Server.Hooks nil on initial failure, got %+v", s.Server.Hooks)
	}
	if s.Server.HooksErr != "hooks storage unavailable" {
		t.Fatalf("Server.HooksErr = %q, want %q", s.Server.HooksErr, "hooks storage unavailable")
	}

	// 2. Backend recovers; RefreshHooks() + WatchServer() loads Hooks and clears HooksErr.
	mu.Lock()
	failMsg = ""
	mu.Unlock()
	s.RefreshHooks()
	if s.Server.DirtyDomains()&DomainHooks == 0 {
		t.Fatalf("RefreshHooks did not mark DomainHooks dirty")
	}
	s.WatchServer()
	settle(func() bool { return !s.Server.reading && s.Server.Hooks != nil })
	if s.Server.HooksErr != "" {
		t.Fatalf("expected Server.HooksErr cleared after recovery, got %q", s.Server.HooksErr)
	}
	if len(s.Server.Hooks.Entries) != 1 || s.Server.Hooks.Entries[0].Name != "notify" {
		t.Fatalf("unexpected Server.Hooks after recovery: %+v", s.Server.Hooks)
	}

	// 3. Subsequent transient failure preserves cached Hooks while recording HooksErr.
	mu.Lock()
	failMsg = "temporary hook read timeout"
	mu.Unlock()
	s.RefreshHooks()
	s.WatchServer()
	settle(func() bool { return !s.Server.reading && s.Server.HooksErr != "" })
	if s.Server.Hooks == nil || len(s.Server.Hooks.Entries) != 1 || s.Server.Hooks.Entries[0].Name != "notify" {
		t.Fatalf("transient fetch failure discarded cached Server.Hooks: %+v", s.Server.Hooks)
	}
	if s.Server.HooksErr != "temporary hook read timeout" {
		t.Fatalf("Server.HooksErr = %q, want %q", s.Server.HooksErr, "temporary hook read timeout")
	}

	// 4. Successful hook mutation clears HooksErr.
	s.SetHooksEnabled(false)
	settle(func() bool { return s.Server.HooksErr == "" && !s.Server.Hooks.Enabled })
	mu.Lock()
	gets := hookGets
	mu.Unlock()
	if gets != 3 {
		t.Fatalf("GET /api/v1/hooks count = %d, want 3", gets)
	}
}

func TestSidebarReadDoesNotBlockOpeningSettings(t *testing.T) {
	t.Parallel()
	s, settle, _, _, _, _, _ := newInvalidationRig(t)
	s.WatchHookRuns()
	s.WatchServer()
	settle(func() bool { return !s.Server.reading })
	if s.Server.Read.IsZero() || s.Server.Hooks == nil || s.Server.Health == nil {
		t.Fatal("sidebar request prevented initial settings load")
	}
}

func TestPutHookOfflineAndSupersededCallbacks(t *testing.T) {
	t.Parallel()

	// 1. Offline PutHook must immediately report StoreNotConnected instead of dropping done.
	sOffline := New(func(fn func()) { fn() }, nil)
	var offlineGot string
	var offlineCalled bool
	sOffline.PutHook("notify", client.HookWrite{}, func(reason string) {
		offlineCalled = true
		offlineGot = reason
	})
	if !offlineCalled || offlineGot != locales.StoreNotConnected() {
		t.Fatalf("offline PutHook callback = (%v, %q), want (true, %q)", offlineCalled, offlineGot, locales.StoreNotConnected())
	}

	// 2. Superseded PutHook must still invoke the earlier callback with ErrSaveSuperseded.
	firstEntered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var putMu sync.Mutex
	var putCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads":
			_ = json.NewEncoder(w).Encode(client.DownloadList{Downloads: []domain.Job{}, EventCursor: 1})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/hooks/notify":
			putMu.Lock()
			putCalls++
			call := putCalls
			putMu.Unlock()
			if call == 1 {
				firstEntered <- struct{}{}
				select {
				case <-releaseFirst:
				case <-r.Context().Done():
					return
				}
			}
			_ = json.NewEncoder(w).Encode(client.HookEntry{Name: "notify", Type: "webhook", Enabled: true})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	posted := make(chan func(), 64)
	s := New(func(fn func()) { posted <- fn }, nil)
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.Connect(c)
	t.Cleanup(s.Close)

	settle := func(done func() bool) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for !done() {
			select {
			case fn := <-posted:
				fn()
			case <-deadline:
				t.Fatal("timed out waiting for store")
			}
		}
	}

	var firstDone, secondDone bool
	var firstReason, secondReason string
	s.PutHook("notify", client.HookWrite{}, func(reason string) {
		firstDone = true
		firstReason = reason
	})
	select {
	case <-firstEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("first PutHook did not start")
	}
	s.PutHook("notify", client.HookWrite{}, func(reason string) {
		secondDone = true
		secondReason = reason
	})
	settle(func() bool { return secondDone })
	close(releaseFirst)
	settle(func() bool { return firstDone })

	if secondReason != "" {
		t.Fatalf("second PutHook reason = %q, want empty", secondReason)
	}
	if firstReason != ErrSaveSuperseded {
		t.Fatalf("superseded PutHook reason = %q, want %q", firstReason, ErrSaveSuperseded)
	}
}
