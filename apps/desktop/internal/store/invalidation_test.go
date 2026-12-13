package store

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func newInvalidationRig(t *testing.T) (*Store, func(func() bool), *time.Time, *sync.Mutex, map[string]int, *bool, *bool) {
	t.Helper()
	var mu sync.Mutex
	counts := map[string]int{}
	appleLib := true
	overwrite := false
	hooksEnabled := true

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.Method+" "+r.URL.Path]++
		al := appleLib
		ow := overwrite
		he := hooksEnabled
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/downloads":
			_ = json.NewEncoder(w).Encode(client.DownloadList{Downloads: []domain.Job{}, EventCursor: 1})
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case "/api/v1/accounts":
			_ = json.NewEncoder(w).Encode(client.AccountList{
				Accounts: []client.Account{{ID: "a1", Region: "jp", Default: true, Enabled: true, AppleLibrary: al, State: client.AccountActive}},
			})
		case "/api/v1/config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config":          map[string]any{"download": map[string]any{"overwrite_existing": ow}},
				"persisted":       true,
				"pending_restart": []string{},
			})
		case "/api/v1/health":
			_ = json.NewEncoder(w).Encode(client.Health{Status: "ok"})
		case "/api/v1/system":
			_ = json.NewEncoder(w).Encode(client.SystemInfo{Version: "2.5.3", Storage: []client.Storage{{Name: "downloads_dir", FreeBytes: 100, TotalBytes: 200}}})
		case "/api/v1/wrapper/status":
			_ = json.NewEncoder(w).Encode(client.WrapperStatus{Ready: true, LoggedIn: true})
		case "/api/v1/stats":
			_ = json.NewEncoder(w).Encode(client.Stats{Days: StatsDays})
		case "/api/v1/library-sync":
			_ = json.NewEncoder(w).Encode(client.LibrarySync{})
		case "/api/v1/hooks":
			_ = json.NewEncoder(w).Encode(client.Hooks{Enabled: he})
		case "/api/v1/hooks/presets":
			_ = json.NewEncoder(w).Encode(map[string]any{"presets": []client.HookPreset{}})
		case "/api/v1/logs":
			_ = json.NewEncoder(w).Encode(map[string]any{"logs": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	posted := make(chan func(), 128)
	s := New(func(fn func()) { posted <- fn }, nil)
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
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
	return s, settle, &now, &mu, counts, &appleLib, &overwrite
}

func TestWatchAccountsAndConfigZeroPollingWhenLive(t *testing.T) {
	t.Parallel()
	s, settle, now, mu, counts, appleLib, overwrite := newInvalidationRig(t)

	s.WatchAccounts()
	s.WatchConfig()
	settle(func() bool { return s.Server.Accounts != nil && s.Config.Values != nil })

	// Advance 5x ServerEvery while SSE is live: zero redundant polls.
	for range 5 {
		*now = now.Add(ServerEvery)
		s.WatchAccounts()
		s.WatchConfig()
	}
	mu.Lock()
	accBefore := counts["GET /api/v1/accounts"]
	cfgBefore := counts["GET /api/v1/config"]
	mu.Unlock()
	if accBefore != 1 || cfgBefore != 1 {
		t.Fatalf("idle live polls: accounts=%d config=%d, want 1 each", accBefore, cfgBefore)
	}

	// Mutate backend state and deliver SSE state_invalidated beacons: refreshes immediately.
	mu.Lock()
	*appleLib = false
	*overwrite = true
	mu.Unlock()
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "state_invalidated",
		Invalidation: &domain.StateInvalidation{Domain: domain.StateAccounts, Rev: 1},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "state_invalidated",
		Invalidation: &domain.StateInvalidation{Domain: domain.StateConfig, Rev: 1},
	})
	s.WatchAccounts()
	s.WatchConfig()
	settle(func() bool { return !s.AppleLibraryOn() && s.Config.Value("download.overwrite_existing") == true })

	mu.Lock()
	accAfter := counts["GET /api/v1/accounts"]
	cfgAfter := counts["GET /api/v1/config"]
	mu.Unlock()
	if accAfter != 2 || cfgAfter != 2 {
		t.Fatalf("post-invalidation reads: accounts=%d config=%d, want 2 each", accAfter, cfgAfter)
	}
}

func TestWatchServerTargetedInvalidationAndDriftOnly(t *testing.T) {
	t.Parallel()
	s, settle, now, mu, counts, _, _ := newInvalidationRig(t)

	// Initial load reads all server domains once.
	s.WatchServer()
	settle(func() bool { return !s.Server.Read.IsZero() && !s.Server.reading })

	snapshotCounts := func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		cp := make(map[string]int, len(counts))
		for k, v := range counts {
			cp[k] = v
		}
		return cp
	}
	base := snapshotCounts()

	// Single-domain SSE invalidation (hooks) must fetch ONLY /api/v1/hooks.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "state_invalidated",
		Invalidation: &domain.StateInvalidation{Domain: domain.StateHooks, Rev: 1},
	})
	s.WatchServer()
	settle(func() bool { return !s.Server.reading })

	afterHooks := snapshotCounts()
	if afterHooks["GET /api/v1/hooks"]-base["GET /api/v1/hooks"] != 1 {
		t.Fatalf("hooks delta = %d, want 1", afterHooks["GET /api/v1/hooks"]-base["GET /api/v1/hooks"])
	}
	for _, ep := range []string{"GET /api/v1/health", "GET /api/v1/system", "GET /api/v1/accounts", "GET /api/v1/stats", "GET /api/v1/library-sync", "GET /api/v1/wrapper/status", "GET /api/v1/logs"} {
		if d := afterHooks[ep] - base[ep]; d != 0 {
			t.Errorf("single-domain hooks invalidation unexpectedly called %s (%d times)", ep, d)
		}
	}

	// Periodic idle drift tick (SystemDriftEvery) must fetch ONLY /health and /system.
	*now = now.Add(SystemDriftEvery)
	s.WatchServer()
	settle(func() bool { return !s.Server.reading })

	afterDrift := snapshotCounts()
	if afterDrift["GET /api/v1/health"]-afterHooks["GET /api/v1/health"] != 1 ||
		afterDrift["GET /api/v1/system"]-afterHooks["GET /api/v1/system"] != 1 {
		t.Fatalf("drift tick did not read health & system: %+v vs %+v", afterDrift, afterHooks)
	}
	for _, ep := range []string{"GET /api/v1/accounts", "GET /api/v1/stats", "GET /api/v1/library-sync", "GET /api/v1/wrapper/status", "GET /api/v1/hooks", "GET /api/v1/logs"} {
		if d := afterDrift[ep] - afterHooks[ep]; d != 0 {
			t.Errorf("idle drift tick unexpectedly called %s (%d times)", ep, d)
		}
	}
}

func TestWatchSystemOnlyReadsSystemAndPreservesUnloadedServerRead(t *testing.T) {
	t.Parallel()
	s, settle, now, mu, counts, _, _ := newInvalidationRig(t)

	s.WatchSystem(SystemDriftEvery)
	settle(func() bool { return s.Server.System != nil && !s.Server.reading })

	if !s.Server.Read.IsZero() {
		t.Fatalf("WatchSystem stamped Server.Read = %v, want zero until full Settings load", s.Server.Read)
	}
	mu.Lock()
	sysCalls := counts["GET /api/v1/system"]
	healthCalls := counts["GET /api/v1/health"]
	hooksCalls := counts["GET /api/v1/hooks"]
	mu.Unlock()
	if sysCalls != 1 || healthCalls != 0 || hooksCalls != 0 {
		t.Fatalf("WatchSystem calls: system=%d health=%d hooks=%d, want 1/0/0", sysCalls, healthCalls, hooksCalls)
	}

	// Within SystemDriftEvery, no extra calls.
	*now = now.Add(ServerEvery)
	s.WatchSystem(SystemDriftEvery)
	mu.Lock()
	sysMid := counts["GET /api/v1/system"]
	mu.Unlock()
	if sysMid != 1 {
		t.Fatalf("WatchSystem polled early at ServerEvery: calls=%d, want 1", sysMid)
	}

	// Reconnect invalidates loaded control-plane slices cleanly.
	s.setConn(client.ConnState{Phase: client.Offline})
	s.setConn(client.ConnState{Phase: client.Live})
	if !s.Server.SystemStale() {
		t.Fatal("expected SystemStale after SSE reconnect")
	}
}
