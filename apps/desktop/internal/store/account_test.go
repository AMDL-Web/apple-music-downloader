package store

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
)

func TestEnsureAccountSubscriptionRetriesSoonAfterUnavailableOrError(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/accounts/a1/subscription", func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		switch n {
		case 1:
			// Transient unavailable probe (Active == nil).
			testkit.Reply(w, http.StatusOK, map[string]any{
				"state":  "unavailable",
				"source": "none",
				"reason": "subscription endpoint unavailable",
			})
		default:
			testkit.Reply(w, http.StatusOK, map[string]any{
				"active": true,
				"state":  "active",
				"source": "getSubscriptionStatusSrv",
			})
		}
	})

	s, settle := live(t, mux)
	now := time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })

	s.EnsureAccountSubscription("a1", false)
	settle(func() bool {
		st := s.AccountSubs["a1"]
		return !st.Loading && !st.CheckedAt.IsZero()
	})
	if st := s.AccountSubs["a1"]; st.Sub == nil || st.Sub.Active != nil {
		t.Fatalf("first probe = %+v, want unavailable (Active==nil)", st)
	}

	// Within subFailRetryTTL: throttled.
	now = now.Add(5 * time.Second)
	s.EnsureAccountSubscription("a1", false)
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls within fail-retry backoff = %d, want 1", got)
	}

	// After subFailRetryTTL (well before 10m subCacheTTL): retries and recovers.
	now = now.Add(subFailRetryTTL)
	s.EnsureAccountSubscription("a1", false)
	settle(func() bool {
		st := s.AccountSubs["a1"]
		return !st.Loading && st.Sub != nil && st.Sub.Active != nil
	})
	if st := s.AccountSubs["a1"]; st.Sub == nil || st.Sub.Active == nil || !*st.Sub.Active {
		t.Fatalf("retried probe = %+v, want active=true", st)
	}

	// Once a definitive active answer is cached, stay cached for full subCacheTTL.
	now = now.Add(time.Minute)
	s.EnsureAccountSubscription("a1", false)
	if got := calls.Load(); got != 2 {
		t.Fatalf("definitive answer re-fetched early: calls = %d, want 2", got)
	}
}

func TestLateAccountPollCannotUndoAcceptedSwitch(t *testing.T) {
	t.Parallel()
	for _, poll := range []string{"accounts", "server"} {
		t.Run(poll, func(t *testing.T) {
			t.Parallel()
			sent, release := make(chan struct{}), make(chan struct{})
			mux := http.NewServeMux()
			old := accountsIn("jp")[0]
			next := old
			next.Default, next.Enabled = false, false
			mux.HandleFunc("GET /api/v1/accounts", func(w http.ResponseWriter, r *http.Request) {
				close(sent)
				select {
				case <-r.Context().Done():
					return
				case <-release:
				}
				testkit.Reply(w, http.StatusOK, client.AccountList{Accounts: []client.Account{old}})
			})
			mux.HandleFunc("PATCH /api/v1/accounts/"+old.ID, func(w http.ResponseWriter, r *http.Request) {
				testkit.Reply(w, http.StatusOK, next)
			})
			s, settle := live(t, mux)
			s.Server.Accounts = []client.Account{old}
			if poll == "accounts" {
				s.WatchAccounts()
			} else {
				s.WatchServer()
			}
			select {
			case <-sent:
			case <-time.After(3 * time.Second):
				t.Fatal("poll never started")
			}
			s.SetAccountEnabled(old.ID, false)
			settle(func() bool { return !s.AccountChanging() })
			if s.Notice.Error || s.Server.Accounts[0].Enabled {
				t.Fatal("switch did not take effect")
			}
			close(release)
			settle(func() bool { return !s.accountsReading && !s.Server.reading })
			if s.Server.Accounts[0].Enabled {
				t.Fatal("an earlier poll undid a completed account switch")
			}
		})
	}
}

func TestOverlappingServerAndAccountPollsReadTheListOnce(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"server", "accounts"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/v1/accounts", func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				testkit.Reply(w, http.StatusOK, client.AccountList{Accounts: accountsIn("jp")})
			})
			s, settle := live(t, mux)
			if first == "accounts" {
				s.WatchAccounts()
				s.WatchServer()
			} else {
				s.WatchServer()
				s.WatchAccounts()
			}
			settle(func() bool { return !s.accountsReading && !s.Server.reading })
			if calls.Load() != 1 || len(s.Server.Accounts) != 1 || s.Server.Accounts[0].Region != "jp" {
				t.Fatalf("GETs=%d accounts=%v", calls.Load(), s.Server.Accounts)
			}
		})
	}
}

func TestDeviceSlotsReopenCancelAndAccountMatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		cancel     bool
		need2FA    bool
		loginUser  string
		wantReopen bool
	}{
		{"cancel before submit disarms", true, false, "c@icloud.com", false},
		{"different existing account clears", false, false, "b@icloud.com", false},
		{"new account clears", false, false, "c@icloud.com", false},
		{"matching account across 2FA reopens", false, true, " A@iCloud.com ", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var deviceReqs []string
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v1/wrapper/login" && tc.need2FA:
					testkit.Reply(w, http.StatusOK, loginAnswer{Status: "needs_2fa", LoginID: "lid-1"})
				case strings.HasPrefix(r.URL.Path, "/api/v1/wrapper/login"):
					testkit.Reply(w, http.StatusOK, loginAnswer{Status: "logged_in"})
				case r.URL.Path == "/api/v1/accounts":
					testkit.Reply(w, http.StatusOK, client.AccountList{Accounts: []client.Account{
						{ID: "a1", Name: "a@icloud.com", Region: "us", Default: true, Enabled: true, State: client.AccountActive},
						{ID: "a2", Name: "b@icloud.com", Region: "jp", Position: 1, Enabled: true, State: client.AccountActive},
						{ID: "a3", Name: "c@icloud.com", Region: "gb", Position: 2, Enabled: true, State: client.AccountActive},
					}})
				case strings.HasSuffix(r.URL.Path, "/devices"):
					id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/accounts/"), "/devices")
					mu.Lock()
					deviceReqs = append(deviceReqs, id)
					mu.Unlock()
					testkit.Reply(w, http.StatusOK, client.DeviceSlotList{Total: 2, Limit: 10})
				default:
					testkit.Reply(w, http.StatusOK, map[string]any{})
				}
			})
			s, settle := live(t, h)
			s.Server.Accounts = []client.Account{
				{ID: "a1", Name: "a@icloud.com", Region: "us", Default: true, Enabled: true, NeedsLogin: true, State: client.AccountActive},
				{ID: "a2", Name: "b@icloud.com", Region: "jp", Position: 1, Enabled: true, State: client.AccountActive},
			}
			s.DeviceSlots = DeviceSlotsState{Open: true, AccountID: "a1", Label: "a@icloud.com · US", AppleID: "a@icloud.com", ReauthRequired: true, Err: "expired"}
			s.ArmReopenDeviceSlots()
			_ = s.TakeDirty()
			if tc.cancel {
				s.CancelLogin()
				if d := s.TakeDirty(); d.Domains&DirtyServer == 0 || s.DeviceSlots.ReopenAfterLogin || s.DeviceSlots.AccountID != "" {
					t.Fatalf("CancelLogin did not clear staged DeviceSlots: %+v", s.DeviceSlots)
				}
			}
			s.StartLogin(tc.loginUser, "secret")
			if tc.need2FA {
				settle(func() bool { return !s.Login.Busy && s.Login.LoginID == "lid-1" })
				s.SubmitCode("123456")
			}
			settle(func() bool {
				return !s.Login.Busy && s.Login.LoginID == "" && (!tc.wantReopen || (s.DeviceSlots.Open && !s.DeviceSlots.Loading))
			})
			mu.Lock()
			gotReqs := append([]string(nil), deviceReqs...)
			mu.Unlock()
			if tc.wantReopen {
				if !s.DeviceSlots.Open || s.DeviceSlots.AccountID != "a1" || len(gotReqs) != 1 || gotReqs[0] != "a1" {
					t.Fatalf("expected a1 reopen, got slots=%+v reqs=%v", s.DeviceSlots, gotReqs)
				}
			} else if s.DeviceSlots.Open || s.DeviceSlots.ReopenAfterLogin || s.DeviceSlots.AccountID != "" || len(gotReqs) != 0 {
				t.Fatalf("unexpected device reopen: slots=%+v reqs=%v", s.DeviceSlots, gotReqs)
			}
		})
	}
}
