package store

import (
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/shellcache"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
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
