package local

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"amdl/internal/config"
)

func tempDirs(t *testing.T) Dirs {
	root := t.TempDir()
	return Dirs{Data: filepath.Join(root, "data"), Cache: filepath.Join(root, "cache"), Music: filepath.Join(root, "music")}
}

func TestWriteConfig(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)
	if err := (Backend{Dirs: d}).WriteConfig(); !errors.Is(err, ErrNoWrapper) {
		t.Fatalf("a first start without a wrapper: %v", err)
	}
	if err := (Backend{Dirs: d, Wrapper: "nas:30020"}).WriteConfig(); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(d.ServerDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Wrapper.Address != "http://nas:30020" || cfg.Download.DownloadsDir != filepath.Join(d.Music, "AMDL") ||
		cfg.Database.Path != filepath.Join(d.ServerDir(), "db", "amdl.db") || !filepath.IsAbs(cfg.Download.TempDir) {
		t.Errorf("first config = wrapper %q, downloads %q, db %q, temp %q", cfg.Wrapper.Address, cfg.Download.DownloadsDir, cfg.Database.Path, cfg.Download.TempDir)
	}
	// A new install numbers library tracks across discs, as the example does;
	// {TrackNumber} restarts on every disc and collides.
	if !strings.Contains(cfg.Download.LibraryPathFormat, "{SongNumber") {
		t.Errorf("first config library layout = %q", cfg.Download.LibraryPathFormat)
	}
	// A later start without settings keeps the file's.
	if err := (Backend{Dirs: d}).WriteConfig(); err != nil {
		t.Fatal(err)
	}
	if again, _ := config.Load(filepath.Join(d.ServerDir(), "config.yaml")); again.Wrapper.Address != "http://nas:30020" {
		t.Errorf("wrapper after a bare start = %q", again.Wrapper.Address)
	}
}

// A config.yaml an older version wrote still starts the backend, without
// the keys this version removed, and the log names them.
func TestWriteConfigDropsRemovedKeys(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)
	if err := (Backend{Dirs: d, Wrapper: "nas:30020"}).WriteConfig(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d.ServerDir(), "config.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Replace(string(raw), "download:\n", "download:\n    memory_mode: low\n", 1)
	if stale == string(raw) {
		t.Fatal("no download section to add to")
	}
	if err := os.WriteFile(path, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	if err := (Backend{Dirs: d, LogOutput: &log}).WriteConfig(); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Wrapper.Address != "http://nas:30020" || !strings.Contains(log.String(), "download.memory_mode") {
		t.Errorf("wrapper %q, log %q", cfg.Wrapper.Address, log.String())
	}
}

func TestStartFindStop(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)
	if _, ok := Find(context.Background(), d); ok {
		t.Fatal("nothing runs yet")
	}
	r, err := Backend{Dirs: d, Wrapper: "http://127.0.0.1:9"}.Start()
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := Find(context.Background(), d); !ok || u != r.Base {
		t.Errorf("Find = %q, %v; want %s", u, ok, r.Base)
	}
	if err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.ServerDir(), "runtime.json")); !os.IsNotExist(err) {
		t.Errorf("runtime file after Stop: %v", err)
	}
	if _, ok := Find(context.Background(), d); ok {
		t.Error("a stopped backend is not found")
	}
}

func TestOneBackendPerDataDirectory(t *testing.T) {
	// The backend runs on a real listener, so this cannot use a synctest
	// bubble; a short lock poll keeps the wait for the lock brief instead.
	defer func(prev time.Duration) { lockPoll = prev }(lockPoll)
	lockPoll = 10 * time.Millisecond
	d := tempDirs(t)
	b := Backend{Dirs: d, Wrapper: "http://127.0.0.1:9"}
	first, err := b.Start()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Start(); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second Start: %v, want ErrBusy", err)
	}
	// Serve waits for the lock, then takes over.
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- b.Serve(ctx, "127.0.0.1:0") }()
	time.Sleep(3 * lockPoll) // Serve finds the lock taken a few times
	if u, _ := Find(context.Background(), d); u != first.Base {
		t.Fatalf("while the first runs, Find = %q", u)
	}
	if err := first.Stop(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(healthDeadline)
	for {
		if u, ok := Find(context.Background(), d); ok && u != first.Base {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Serve did not take over")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if _, ok := Find(context.Background(), d); ok {
		t.Error("the runtime file outlived Serve")
	}
}

func makeFakeExecutable(t *testing.T, dir, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// RuntimeFFmpeg pins the bundled ffmpeg for the desktop app's own backend
// across startup and API restarts without overwriting tools.ffmpeg in the
// shared config.yaml, so CLI and service runs keep working after the app moves.
func TestRuntimeFFmpegPreservesSharedConfigAcrossRestart(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)
	root := t.TempDir()
	serviceFFmpeg := makeFakeExecutable(t, filepath.Join(root, "service-bin"), "ffmpeg")
	bundleDir := filepath.Join(root, "desktop-resources")
	bundledFFmpeg := makeFakeExecutable(t, filepath.Join(bundleDir, "bin"), "ffmpeg")

	// Pre-existing shared config pointing at the service's ffmpeg.
	if err := (Backend{Dirs: d, Wrapper: "http://127.0.0.1:9", FFmpeg: serviceFFmpeg}).WriteConfig(); err != nil {
		t.Fatal(err)
	}

	type systemResp struct {
		Tools []struct {
			Name      string `json:"name"`
			Available bool   `json:"available"`
			Path      string `json:"path"`
		} `json:"tools"`
		PendingRestart []string `json:"pending_restart"`
	}
	type configResp struct {
		PendingRestart []string `json:"pending_restart"`
	}
	fetchJSON := func(url string, dst any) {
		t.Helper()
		resp, err := http.Get(url)
		if err != nil {
			t.Fatalf("GET %s: %v", url, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", url, resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			t.Fatalf("decode %s: %v", url, err)
		}
	}
	checkFFmpeg := func(base, wantPath string) {
		t.Helper()
		var sys systemResp
		fetchJSON(base+"/api/v1/system", &sys)
		if len(sys.Tools) != 1 || sys.Tools[0].Name != "ffmpeg" || !sys.Tools[0].Available || sys.Tools[0].Path != wantPath {
			t.Fatalf("/api/v1/system tools = %+v, want available ffmpeg at %q", sys.Tools, wantPath)
		}
		if len(sys.PendingRestart) != 0 {
			t.Fatalf("/api/v1/system pending_restart = %v, want empty", sys.PendingRestart)
		}
		var cfgResp configResp
		fetchJSON(base+"/api/v1/config", &cfgResp)
		if len(cfgResp.PendingRestart) != 0 {
			t.Fatalf("/api/v1/config pending_restart = %v, want empty", cfgResp.PendingRestart)
		}
	}

	// Start the desktop-owned backend with RuntimeFFmpeg.
	desktopRun, err := (Backend{Dirs: d, RuntimeFFmpeg: bundledFFmpeg}).Start()
	if err != nil {
		t.Fatal(err)
	}
	checkFFmpeg(desktopRun.Base, bundledFFmpeg)

	// Shared config.yaml still holds the service's ffmpeg path.
	onDisk, err := config.Load(filepath.Join(d.ServerDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.Tools.FFmpeg != serviceFFmpeg {
		t.Fatalf("config.yaml tools.ffmpeg = %q, want %q", onDisk.Tools.FFmpeg, serviceFFmpeg)
	}

	// Trigger an in-process restart via API; RuntimeFFmpeg must re-apply.
	req, err := http.NewRequest(http.MethodPost, desktopRun.Base+"/api/v1/system/restart", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/v1/system/restart status = %d, want 202", resp.StatusCode)
	}
	// Wait briefly for the restart cycle to settle and answer health again.
	time.Sleep(150 * time.Millisecond)
	deadline := time.Now().Add(healthDeadline)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		ok := healthy(ctx, desktopRun.Base)
		cancel()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("backend did not come back after POST /api/v1/system/restart")
		}
		time.Sleep(50 * time.Millisecond)
	}
	checkFFmpeg(desktopRun.Base, bundledFFmpeg)

	if err := desktopRun.Stop(); err != nil {
		t.Fatal(err)
	}

	// Simulate moving or removing the desktop app bundle; CLI/service starts
	// must still run cleanly with the shared config.yaml's ffmpeg path.
	if err := os.RemoveAll(bundleDir); err != nil {
		t.Fatal(err)
	}
	serviceRun, err := (Backend{Dirs: d}).Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := serviceRun.Stop(); err != nil {
			t.Error(err)
		}
	}()
	checkFFmpeg(serviceRun.Base, serviceFFmpeg)
}
