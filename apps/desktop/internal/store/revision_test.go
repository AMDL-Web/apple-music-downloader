package store

import (
	"net/http"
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
	snapshot()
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
