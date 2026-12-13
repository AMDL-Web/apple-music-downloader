package store

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
)

// queuedStore lets a test hold a completed HTTP response at the UI boundary
// while a later operation finishes. No feed or timers compete for posts.
func queuedStore(t *testing.T, h http.Handler) (*Store, func() func()) {
	t.Helper()
	posts := make(chan func(), 8)
	s := New(func(f func()) { posts <- f }, nil)
	s.client, s.ctx = testkit.Serve(t, h), t.Context()
	s.SetAfter(func(time.Duration, func()) {})
	return s, func() func() {
		t.Helper()
		select {
		case f := <-posts:
			return f
		case <-time.After(testkit.Stall):
			t.Fatal("missing UI post")
			return nil
		}
	}
}

func TestConfigReadsCannotFinishALaterRestart(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{"download": {"max_attempts": 3}}}
	s, next := queuedStore(t, f)
	s.WatchConfig()
	old := next()
	s.RestartServer()
	next()()
	old()
	if !s.Config.Restarting || !s.Config.stale || s.Config.reading || s.Config.Values != nil {
		t.Fatalf("pre-restart read completed restart: %+v", s.Config)
	}
	s.SetClock(func() time.Time { return time.Now().Add(restartPoll) })
	s.WatchConfig()
	next()()
	if s.Config.Restarting || s.Config.Values == nil {
		t.Fatal("fresh read did not complete restart")
	}
}

func TestLateConfigFailureDoesNotMaskSave(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{old: true, config: map[string]map[string]any{"download": {}}}
	s, next := queuedStore(t, f)
	s.WatchConfig()
	old := next()
	s.SetConfig("download.max_attempts", 4)
	next()()
	old()
	if s.Config.Err != "" || s.Config.Value("download.max_attempts") != float64(4) {
		t.Fatalf("stale GET failure after save: %+v", s.Config)
	}
}

func TestConfigWritesKeepTheNewestSnapshotAndPendingEdit(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{"download": {}}}
	s, next := queuedStore(t, f)
	const key = "download.max_attempts"
	s.SetConfig(key, 11) // refused
	refused := next()
	s.SetConfig(key, 4)
	older := next()
	refused()
	if !s.Config.Saving[key] || s.Config.Failed[key] != "" || s.Config.Value(key) != 4 {
		t.Errorf("old refusal displaced a pending edit: %+v", s.Config)
	}
	s.SetConfig("download.max_running_jobs", 2)
	next()()
	older()
	if s.Config.Value("download.max_running_jobs") != float64(2) || s.Config.Value(key) != float64(4) || len(s.Config.Saving) != 0 {
		t.Errorf("older PUT rolled back another key: %+v", s.Config)
	}
}

func TestNetworkProbeCannotReviveAfterClearAndRetest(t *testing.T) {
	t.Parallel()
	s, next := queuedStore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]bool{"succeeded": true})
	}))
	const key = "catalog.proxy"
	s.TestNetwork(key, "catalog_proxy", "old")
	old := next()
	s.Config.ClearProbe(key)
	s.TestNetwork(key, "catalog_proxy", "new")
	next()()
	old()
	if p := s.Config.Probes[key]; p.Value != "new" || !p.Succeeded {
		t.Fatalf("late result overwrote the retest: %+v", p)
	}
}

func TestDirectoryChangeFencesStorageAndServerReads(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.Handle("/api/v1/config", &fakeBackend{config: map[string]map[string]any{"download": {}}})
	mux.HandleFunc("/api/v1/system/storage-probe", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.StorageProbeResult{Temp: client.StorageDirProbe{Path: "/old"}})
	})
	mux.HandleFunc("/api/v1/system", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.SystemInfo{Storage: []client.Storage{{Name: "temp_dir", Path: "/old"}}})
	})
	s, next := queuedStore(t, mux)
	s.WatchServer()
	snapshot := next()
	s.ProbeStorage(true)
	probe := next()
	s.SetConfig("download.temp_dir", "/new")
	next()()
	s.TakeDirty() // the save was painted while the server was still reading
	snapshot()
	if s.TakeDirty().Domains&DirtyServer == 0 {
		t.Error("stale read did not wake the retained view for a fresh poll")
	}
	probe()
	if s.Server.System != nil || !s.Server.Stale() || !s.Server.autoProbePending {
		t.Errorf("old system snapshot published after save: %+v", s.Server)
	}
	if p := s.Server.StorageProbe; p.Testing || p.Result != nil || p.Err != "" {
		t.Errorf("old probe survived a directory change: %+v", p)
	}
}

func TestNewVolumeRetiresRunningStorageProbe(t *testing.T) {
	t.Parallel()
	system := func(volume string) *client.SystemInfo {
		return &client.SystemInfo{Storage: []client.Storage{
			{Name: "downloads_dir", Path: "/downloads", VolumeID: volume},
			{Name: "temp_dir", Path: "/temp", VolumeID: volume},
		}}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/system", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, system("new"))
	})
	mux.HandleFunc("/api/v1/system/storage-probe", func(w http.ResponseWriter, r *http.Request) {
		testkit.Fail(w, http.StatusServiceUnavailable, "unavailable", "old mount")
	})
	s, next := queuedStore(t, mux)
	s.Server.System = system("old")
	s.ProbeStorage(true)
	old := next()
	s.WatchServer()
	next()()
	old()
	if p := s.Server.StorageProbe; p.Testing || p.Err != "" {
		t.Fatalf("old mount error survived the new system snapshot: %+v", p)
	}
}

func TestRestartRecoverySupersedesOldConfigWrite(t *testing.T) {
	t.Parallel()
	f := &fakeBackend{config: map[string]map[string]any{"download": {}}, pending: []string{"download.max_running_jobs"}}
	s, next := queuedStore(t, f)
	s.SetConfig("download.max_running_jobs", 4)
	old := next()
	s.RestartServer()
	next()()
	s.WatchConfig()
	next()()
	old()
	if s.Config.Restarting || len(s.Config.PendingRestart) != 0 || len(s.Config.Saving) != 0 {
		t.Fatalf("pre-restart write restored pending keys: %+v", s.Config)
	}
	next()() // automatic server refresh
}

func TestSubscriptionCannotReviveDeletedAccount(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/accounts/a/subscription", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AccountSubscription{State: "active"})
	})
	mux.HandleFunc("DELETE /api/v1/accounts/a", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AccountDeleted{Deleted: "a"})
	})
	s, next := queuedStore(t, mux)
	s.Server.Accounts = []client.Account{{ID: "a", Enabled: true}}
	s.EnsureAccountSubscription("a", false)
	old := next()
	s.OpenDeviceSlots("a", "A", "")
	devices := next()
	s.DeleteAccount("a", "A")
	next()()
	old()
	devices()
	if s.DeviceSlots.Open || s.DeviceSlots.Err != "" {
		t.Error("device dialog survived account deletion")
	}
	if _, ok := s.AccountSubs["a"]; ok || s.account("a") != nil {
		t.Fatal("subscription reappeared after deletion")
	}
}

func TestSubscriptionResultBelongsToOneActivation(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/accounts/a/subscription", func(w http.ResponseWriter, r *http.Request) {
		testkit.Fail(w, http.StatusUnauthorized, "session_expired", "previous login")
	})
	var changes atomic.Int32
	mux.HandleFunc("PATCH /api/v1/accounts/a", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.Account{ID: "a", Enabled: changes.Add(1) == 2})
	})
	s, next := queuedStore(t, mux)
	s.Server.Accounts = []client.Account{{ID: "a", Enabled: true}}
	s.EnsureAccountSubscription("a", false)
	old := next()
	s.SetAccountEnabled("a", false)
	next()()
	s.SetAccountEnabled("a", true)
	next()()
	s.EnsureAccountSubscription("a", true)
	old()
	if st := s.AccountSubs["a"]; !st.Loading || st.Err != "" {
		t.Fatalf("old response displaced new subscription: %+v", st)
	}
	next()()
}

func TestDeviceRepliesBelongToOneOpening(t *testing.T) {
	t.Parallel()
	for _, remove := range []bool{false, true} {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/v1/accounts/a/devices", func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.DeviceSlotList{Total: 1})
		})
		mux.HandleFunc("DELETE /api/v1/accounts/a/devices/slot", func(w http.ResponseWriter, r *http.Request) {
			testkit.Fail(w, http.StatusUnauthorized, "reauth_required", "previous login")
		})
		s, next := queuedStore(t, mux)
		s.OpenDeviceSlots("a", "A", "")
		if remove {
			next()()
			s.RemoveDeviceSlot("slot", "old device")
		}
		old := next()
		s.CloseDeviceSlots()
		s.OpenDeviceSlots("a", "A", "")
		fresh := next()
		old()
		if d := s.DeviceSlots; !d.Loading || d.List != nil || d.ReauthRequired || d.Err != "" || s.Notice.Error {
			t.Errorf("old reply mutated reopened dialog (remove=%t): %+v", remove, d)
		}
		fresh()
		if d := s.DeviceSlots; d.Loading || d.List == nil || d.List.Total != 1 || d.Err != "" {
			t.Errorf("reopened dialog did not settle: %+v", d)
		}
	}
}

func TestReloginRetiresOnlyThatUsersSubscription(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/accounts/a/subscription", func(w http.ResponseWriter, r *http.Request) {
		testkit.Fail(w, http.StatusUnauthorized, "session_expired", "previous login")
	})
	mux.HandleFunc("POST /api/v1/wrapper/login", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, loginAnswer{Status: "logged_in"})
	})
	s, next := queuedStore(t, mux)
	s.Server.Accounts = []client.Account{{ID: "a", Name: "A", Enabled: true, State: client.AccountActive}, {ID: "b", Name: "B", Enabled: true}}
	s.AccountSubs["b"] = AccountSubState{Sub: &client.AccountSubscription{State: "active"}}
	s.EnsureAccountSubscription("a", false)
	old := next()
	s.StartLogin("A", "fake")
	next()()
	old()
	if !s.AccountSubs["a"].Loading || s.AccountSubs["a"].Err != "" || s.AccountSubs["b"].Sub == nil {
		t.Fatalf("wrong subscription after login: %+v", s.AccountSubs)
	}
	next()()
}

func TestRemovalSupersedesDeviceRefresh(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/accounts/a/devices", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DeviceSlotList{Total: 2 - int(reads.Add(1))})
	})
	mux.HandleFunc("DELETE /api/v1/accounts/a/devices/slot", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DeviceSlotRemoved{Removed: "slot"})
	})
	s, next := queuedStore(t, mux)
	s.OpenDeviceSlots("a", "A", "")
	old := next()
	s.RemoveDeviceSlot("slot", "old device")
	next()()
	old()
	if d := s.DeviceSlots; !d.Loading || d.List != nil {
		t.Fatalf("pre-removal read won: %+v", d)
	}
	next()()
	if d := s.DeviceSlots; d.Loading || d.List == nil || d.List.Total != 0 {
		t.Fatalf("missing post-removal list: %+v", d)
	}
}

func TestHookDeletionRetiresPendingTestAndServerList(t *testing.T) {
	t.Parallel()
	hooks := client.Hooks{Entries: []client.HookEntry{{Name: "notify"}}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/hooks", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, hooks)
	})
	mux.HandleFunc("POST /api/v1/hooks/notify/test", func(w http.ResponseWriter, r *http.Request) {
		testkit.Fail(w, http.StatusBadGateway, "unavailable", "deleted hook")
	})
	mux.HandleFunc("DELETE /api/v1/hooks/notify", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	s, next := queuedStore(t, mux)
	s.Server.Hooks = &hooks
	s.WatchServer()
	list := next()
	s.TestHook("notify")
	test := next()
	s.DeleteHook("notify")
	next()()
	if len(s.Server.Hooks.Entries) != 0 {
		t.Fatal("delete failed")
	}
	list()
	test()
	if len(s.Server.Hooks.Entries) != 0 || len(s.HookTests) != 0 || s.Notice.Error {
		t.Fatalf("deleted hook revived: %+v tests=%+v", s.Server.Hooks, s.HookTests)
	}
}

func TestHookSwitchBeatsPollAndEarlierWrite(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/hooks", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.Hooks{})
	})
	mux.HandleFunc("PUT /api/v1/hooks", func(w http.ResponseWriter, r *http.Request) {
		var h client.Hooks
		if err := json.NewDecoder(r.Body).Decode(&h); err != nil {
			t.Error(err)
		}
		testkit.Reply(w, http.StatusOK, h)
	})
	s, next := queuedStore(t, mux)
	s.Server.Hooks = &client.Hooks{}
	s.SetHooksEnabled(false)
	first := next()
	s.SetHooksEnabled(true)
	last := next()
	s.WatchServer()
	next()()
	if !s.Server.Hooks.Enabled {
		t.Error("poll erased optimistic switch")
	}
	last()
	first()
	if !s.Server.Hooks.Enabled {
		t.Fatal("old PUT erased accepted switch")
	}
}

func TestUpgradeMutationSupersedesLoadAndPoll(t *testing.T) {
	t.Parallel()
	for _, poll := range []bool{false, true} {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/v1/system/upgrades", func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.UpgradeList{Tools: []client.UpgradeTool{{ID: "tool", State: client.UpgradeStateIdle}}})
		})
		mux.HandleFunc("POST /api/v1/system/upgrades/tool/scan", func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusAccepted, client.UpgradeTool{ID: "tool", State: client.UpgradeStateScanning})
		})
		s, next := queuedStore(t, mux)
		var scheduled func()
		s.SetAfter(func(_ time.Duration, f func()) { scheduled = f })
		if poll {
			s.scheduleUpgradePoll(s.ctx)
			f := scheduled
			scheduled = nil
			f()
		} else {
			s.LoadUpgrades(nil)
		}
		old := next()
		s.ScanUpgrade("tool", client.UpgradeOptions{})
		next()()
		old()
		if !s.Upgrades.HasActive() || s.Upgrades.Loading || scheduled == nil {
			t.Errorf("old read erased the scan or stopped polling (poll=%t): %+v", poll, s.Upgrades)
		}
	}
}
