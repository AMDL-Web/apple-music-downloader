package store

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/shellcache"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/themes"
)

func TestShellHydrationIsolatesDisplayFromAuthoritativeBusinessQueries(t *testing.T) {
	t.Parallel()
	s := New(func(fn func()) { fn() }, nil)
	s.HydrateShell(shellcache.ScopeSnapshot{
		HasAccounts:    true,
		LibraryVisible: true,
		LocalRegions:   []string{"jp", "us"},
		CloudVisible:   true,
		CloudTransferAccounts: []shellcache.CloudAccountHint{
			{ID: "a-jp", Region: "jp"},
			{ID: "a-us", Region: "us"},
		},
		HasWrapper:        true,
		WrapperRegions:    []string{"gb"},
		HasSystem:         true,
		DefaultStorefront: "gb",
		SearchRegion:      "us",
		HasThemes:         true,
		ThemeActive:       themes.Selection{ThemeID: "album-glass"},
	})

	// Display projections work on frame 0 before any backend connection.
	if !s.AppleLibraryOn() {
		t.Fatal("AppleLibraryOn() = false, want true from hydrated shell")
	}
	if s.AccountsConfirmed() {
		t.Fatal("AccountsConfirmed() must be false before authoritative accounts load")
	}
	if got := s.SearchRegions(); !slices.Equal(got, []string{"jp", "us", "gb"}) {
		t.Fatalf("SearchRegions() = %v, want [jp us gb]", got)
	}
	if got := s.SearchRegion(); got != "us" {
		t.Fatalf("SearchRegion() = %q, want persisted us", got)
	}
	if !s.CloudVisible() {
		t.Fatal("CloudVisible() = false, want true from hydrated shell")
	}
	if !s.CloudTransferVisible("a-jp", "jp") {
		t.Fatal("CloudTransferVisible excluding a-jp should still see a-us")
	}
	if s.CloudTransferVisible("", "us") == false {
		t.Fatal("CloudTransferVisible for us storefront should see a-jp")
	}
	if s.Themes.Active.ThemeID != "album-glass" || s.Themes.Loaded {
		t.Fatalf("hydrated theme unexpected: active=%q loaded=%v", s.Themes.Active.ThemeID, s.Themes.Loaded)
	}

	// Authoritative business queries must remain strictly untouched by cached hints.
	if s.Server.Accounts != nil {
		t.Fatalf("Server.Accounts polluted by hydration: %+v", s.Server.Accounts)
	}
	if got := s.CloudAccounts(); len(got) != 0 {
		t.Fatalf("CloudAccounts() polluted by hydration: %+v", got)
	}
	if s.CloudAccountEligible("a-jp") {
		t.Fatal("CloudAccountEligible() must not trust hydrated hints")
	}
	if s.AccountsKnown() {
		t.Fatal("AccountsKnown() must stay false until authoritative accounts/sync arrive")
	}
}

func TestShellHydrationCommitsOnlyConfirmedAndPreservesUnconfirmedWrapperRegions(t *testing.T) {
	t.Parallel()
	var (
		mu      sync.Mutex
		commits []shellcache.ScopeSnapshot
	)
	s := New(func(fn func()) { fn() }, nil)
	s.SetShellSnapshotSink(func(snap shellcache.ScopeSnapshot) {
		mu.Lock()
		commits = append(commits, snap)
		mu.Unlock()
	})
	s.HydrateShell(shellcache.ScopeSnapshot{
		HasAccounts:    true,
		LibraryVisible: true,
		LocalRegions:   []string{"jp"},
		HasWrapper:     true,
		WrapperRegions: []string{"gb"},
	})

	// Optimistic SetActiveTheme without backend must not persist a snapshot.
	s.SetActiveTheme(themes.Selection{ThemeID: "album-glass"})
	mu.Lock()
	if len(commits) != 0 {
		t.Fatalf("optimistic SetActiveTheme committed %d snapshots, want 0", len(commits))
	}
	mu.Unlock()

	// Confirming an empty authoritative account list clears LibraryVisible and
	// LocalRegions while preserving still-unconfirmed WrapperRegions ("gb").
	s.Server.Accounts = []client.Account{}
	s.confirmAccounts([]client.Account{})
	if s.AppleLibraryOn() {
		t.Fatal("AppleLibraryOn() should turn false after confirmed empty account list")
	}
	if !s.AccountsConfirmed() {
		t.Fatal("AccountsConfirmed() should be true after confirmAccounts")
	}
	if got := s.SearchRegions(); !slices.Equal(got, []string{"gb"}) {
		t.Fatalf("SearchRegions() = %v, want preserved unconfirmed wrapper [gb]", got)
	}
	mu.Lock()
	if len(commits) != 1 || commits[0].LibraryVisible || !slices.Equal(commits[0].WrapperRegions, []string{"gb"}) {
		t.Fatalf("unexpected confirmed commit: %+v", commits)
	}
	mu.Unlock()
}

func TestWatchAccountsInitialFailureRetriesWithBoundedBackoffWhileLive(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/accounts", func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "temporary failure", http.StatusServiceUnavailable)
			return
		}
		testkit.Reply(w, http.StatusOK, client.AccountList{
			Accounts: []client.Account{{
				ID:           "a1",
				Region:       "jp",
				Enabled:      true,
				Default:      true,
				AppleLibrary: true,
				State:        client.AccountActive,
			}},
		})
	})
	c := testkit.Serve(t, mux)

	doneCh := make(chan func(), 16)
	s := New(func(fn func()) { doneCh <- fn }, nil)
	now := time.Unix(1000, 0)
	s.SetClock(func() time.Time { return now })
	s.client = c
	s.ctx = t.Context()
	s.Conn = client.ConnState{Phase: client.Live}

	drain := func(cond func() bool) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for !cond() {
			select {
			case fn := <-doneCh:
				fn()
			case <-deadline:
				t.Fatal("timed out waiting for store post")
			}
		}
	}

	s.WatchAccounts()
	drain(func() bool {
		_, ok := s.AccountsRetryIn(now)
		return !s.accountsReading && ok
	})
	if s.AccountsConfirmed() {
		t.Fatal("failed accounts read must not mark accounts confirmed")
	}
	// Before backoff expires, WatchAccounts does not hammer the backend.
	s.WatchAccounts()
	if calls.Load() != 1 {
		t.Fatalf("calls before backoff expiry = %d, want 1", calls.Load())
	}

	// Once backoff elapses, a retry succeeds and clears retry state (zero idle polling).
	wait, _ := s.AccountsRetryIn(now)
	now = now.Add(wait)
	s.WatchAccounts()
	drain(func() bool { return !s.accountsReading && s.AccountsConfirmed() })
	if !s.AppleLibraryOn() {
		t.Fatal("expected AppleLibraryOn() true after retry succeeded")
	}
	if _, ok := s.AccountsRetryIn(now); ok {
		t.Fatal("retry timer must clear after accounts confirm")
	}
	// Subsequent Live calls without dirty invalidation do zero polling.
	now = now.Add(10 * time.Minute)
	s.WatchAccounts()
	if calls.Load() != 2 {
		t.Fatalf("idle live calls = %d, want 2", calls.Load())
	}
}

func TestConnectWithShellCancelsPendingSubmitsInsteadOfLeakingToNewTarget(t *testing.T) {
	t.Parallel()
	var postCount atomic.Int32
	muxB := http.NewServeMux()
	muxB.HandleFunc("POST /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		postCount.Add(1)
		http.Error(w, "should not receive target A submit", http.StatusBadRequest)
	})
	muxB.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	muxB.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	muxB.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "default"}})
	})

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)

	// Target A has not connected yet; user buffers a share link and omni text.
	s.SetOmniText("draft for target A")
	var submitErr error
	var called bool
	s.SubmitDirect([]string{"https://music.apple.com/us/album/leak-check/12345"}, func(_ domain.BatchSubmitResponse, err error) {
		called = true
		submitErr = err
	})

	// Switching targets via ConnectWithShell cancels A's pending submits and sends 0 POSTs to B.
	snapB := shellcache.ScopeSnapshot{HasAccounts: true, LibraryVisible: true}
	cB := testkit.Serve(t, muxB)
	t.Cleanup(s.Close)
	s.ConnectWithShell(cB, &snapB)
	th.Until(func() bool { return s.snapshotIn })

	if !called || !errors.Is(submitErr, context.Canceled) {
		t.Fatalf("pending submit callback = (called=%v err=%v), want context.Canceled", called, submitErr)
	}
	if postCount.Load() != 0 {
		t.Fatalf("target B received %d POST /downloads leaked from target A, want 0", postCount.Load())
	}
	if s.Omni.Text != "" {
		t.Fatalf("target A Omni.Text leaked across target switch: %q", s.Omni.Text)
	}
}

func TestAttachInitialResumesFrame0LibraryAndSearchReadsAndReconcilesWrapper(t *testing.T) {
	t.Parallel()
	var (
		libCalls     atomic.Int32
		searchCalls  atomic.Int32
		wrapperCalls atomic.Int32
		healthCalls  atomic.Int32
		wrapperFail  atomic.Bool
	)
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
		libCalls.Add(1)
		testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{Total: 0})
	})
	mux.HandleFunc("GET /api/v1/apple-library/status", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{})
	})
	mux.HandleFunc("GET /api/v1/search", func(w http.ResponseWriter, r *http.Request) {
		searchCalls.Add(1)
		testkit.Reply(w, http.StatusOK, client.SearchResult{
			Storefront: r.URL.Query().Get("storefront"),
			Albums: &client.HitGroup{
				Items: []client.SearchHit{{Type: "album", ID: "alb-1", Name: "Resumed Hit"}},
			},
		})
	})
	mux.HandleFunc("GET /api/v1/wrapper/status", func(w http.ResponseWriter, _ *http.Request) {
		wrapperCalls.Add(1)
		if wrapperFail.Load() {
			http.Error(w, "temporary wrapper outage", http.StatusServiceUnavailable)
			return
		}
		// Authoritative backend revoked previously hydrated JP region.
		testkit.Reply(w, http.StatusOK, client.WrapperStatus{Ready: true, LoggedIn: true, Regions: nil})
	})
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		healthCalls.Add(1)
		testkit.Reply(w, http.StatusOK, client.Health{Status: "ok"})
	})

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)

	s.HydrateShell(shellcache.ScopeSnapshot{
		HasAccounts:    true,
		LibraryVisible: true,
		LocalRegions:   []string{"us"},
		HasWrapper:     true,
		WrapperRegions: []string{"jp"},
		SearchRegion:   "jp",
	})

	// User navigates into Library and types a search term on frame 0 before client binds.
	s.OpenLibrary()
	s.WantSearch("yorushika")
	if s.Search.Status != SearchFailed {
		t.Fatalf("offline WantSearch status = %v, want SearchFailed before connect", s.Search.Status)
	}

	// Attaching initial client immediately resumes Library, Search, and targeted Wrapper reconciliation.
	c := testkit.Serve(t, mux)
	t.Cleanup(s.Close)
	s.AttachInitial(c)
	th.Until(func() bool {
		return libCalls.Load() > 0 &&
			searchCalls.Load() > 0 &&
			wrapperCalls.Load() > 0 &&
			s.Search.Status == SearchReady &&
			s.WrapperConfirmed()
	})
	if healthCalls.Load() != 0 {
		t.Fatalf("targeted shell reconciliation unexpectedly triggered full Settings health fetch (%d)", healthCalls.Load())
	}
	if got := s.SearchRegion(); got != "us" {
		t.Fatalf("SearchRegion() after wrapper revoked JP = %q, want us", got)
	}

	// Subsequent transient wrapper error triggered by SSE invalidation must preserve previous Wrapper value.
	// Also set Server.Read non-zero (simulating Settings visited previously) to verify Home still reconciles.
	s.Server.Read = time.Now()
	wrapperFail.Store(true)
	prevCalls := wrapperCalls.Load()
	s.applyStateInvalidation(domain.StateInvalidation{Domain: domain.StateWrapper})
	th.Until(func() bool { return wrapperCalls.Load() > prevCalls && s.Server.WrapperErr != "" })
	if s.Server.Wrapper == nil {
		t.Fatal("transient wrapper error wiped last confirmed Server.Wrapper value")
	}
}

func TestSSEReconnectReconcilesConfirmedWrapperRegionRevocationOnHome(t *testing.T) {
	t.Parallel()
	var (
		revoked      atomic.Bool
		wrapperCalls atomic.Int32
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "default"}})
	})
	mux.HandleFunc("GET /api/v1/wrapper/status", func(w http.ResponseWriter, _ *http.Request) {
		wrapperCalls.Add(1)
		if revoked.Load() {
			testkit.Reply(w, http.StatusOK, client.WrapperStatus{Ready: true, LoggedIn: true, Regions: nil})
			return
		}
		testkit.Reply(w, http.StatusOK, client.WrapperStatus{Ready: true, LoggedIn: true, Regions: []string{"jp"}})
	})

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	s.HydrateShell(shellcache.ScopeSnapshot{
		HasAccounts:    true,
		LocalRegions:   []string{"us"},
		HasWrapper:     true,
		WrapperRegions: []string{"jp"},
		SearchRegion:   "jp",
	})

	c := testkit.Serve(t, mux)
	t.Cleanup(s.Close)
	s.AttachInitial(c)
	th.Until(func() bool { return s.everLive && s.WrapperConfirmed() && s.SearchRegion() == "jp" })

	// Simulate SSE outage during which backend revokes JP region without delivering
	// an invalidation event to the disconnected client; reconnect must reconcile
	// Wrapper on Home without opening Settings.
	revoked.Store(true)
	before := wrapperCalls.Load()
	s.setConn(client.ConnState{Phase: client.Offline})
	s.setConn(client.ConnState{Phase: client.Live})
	th.Until(func() bool { return wrapperCalls.Load() > before && s.SearchRegion() == "us" })
	if s.Server.Wrapper == nil || len(s.Server.Wrapper.Regions) != 0 {
		t.Fatalf("unexpected wrapper after SSE reconnect reconciliation: %+v", s.Server.Wrapper)
	}
}
