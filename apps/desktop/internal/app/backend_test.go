//go:build !js

package app

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"amdl/apps/desktop/internal/mode"
	"amdl/internal/local"
	localffmpeg "amdl/internal/local/ffmpeg"
)

func TestStandaloneAttachesOrRunsTheOneBackend(t *testing.T) {
	root := t.TempDir()
	d := local.Dirs{Data: filepath.Join(root, "data"), Cache: filepath.Join(root, "cache"), Music: filepath.Join(root, "music")}
	b := local.Backend{Dirs: d, Wrapper: "http://127.0.0.1:9"}

	// Another program, such as amdl service, runs the backend: the app uses it.
	service, err := b.Start()
	if err != nil {
		t.Fatal(err)
	}
	own, shared, err := startOrAttach(b)
	if err != nil || own != nil || shared.URL != service.Base {
		t.Fatalf("with a backend running: own %v, shared %q, %v; want to attach to %s", own, shared.URL, err, service.Base)
	}
	if err := service.Stop(); err != nil {
		t.Fatal(err)
	}

	// Nothing runs: the app runs its own, which other clients find.
	own, _, err = startOrAttach(b)
	if err != nil || own == nil {
		t.Fatalf("with nothing running: own %v, %v", own, err)
	}
	defer func() {
		if err := own.Stop(); err != nil {
			t.Error(err)
		}
		if err := own.log.Close(); err != nil {
			t.Error(err)
		}
	}()
	if u, ok := local.Find(context.Background(), d); !ok || u != own.Base {
		t.Errorf("another client finds %q, %v; want %s", u, ok, own.Base)
	}
}

func TestFollowsARestartingServiceBeforeTakingOver(t *testing.T) {
	const url = "http://127.0.0.1:52011"
	start := time.Date(2026, 10, 30, 21, 0, 0, 0, time.UTC)
	var gone time.Time
	if replaceShared(local.Runtime{URL: url}, true, url, &gone, start) {
		t.Fatal("left a backend that answers")
	}
	// The service stops; launchd and systemd start it again 10 s later.
	for _, after := range []time.Duration{0, 3 * time.Second, 12 * time.Second} {
		if replaceShared(local.Runtime{}, false, url, &gone, start.Add(after)) {
			t.Fatalf("took the data directory %s after the service stopped, inside its restart delay", after)
		}
	}
	if replaceShared(local.Runtime{URL: url}, true, url, &gone, start.Add(13*time.Second)) || !gone.IsZero() {
		t.Fatal("did not follow the service once it answered again")
	}
	// Stopped for good: after the grace the app runs the backend itself.
	replaceShared(local.Runtime{}, false, url, &gone, start.Add(time.Minute))
	if !replaceShared(local.Runtime{}, false, url, &gone, start.Add(time.Minute+takeoverGrace)) {
		t.Fatal("never took over from a service that stays stopped")
	}
	// Another backend took its place: the app attaches at once.
	gone = time.Time{}
	if !replaceShared(local.Runtime{URL: "http://127.0.0.1:52012"}, true, url, &gone, start) {
		t.Fatal("kept following a backend that was replaced")
	}
}

func TestLocalBackendResolvesManagedFFmpegOnReResolve(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	a := &App{
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		dirs: mode.Dirs{
			Data:      dataDir,
			Cache:     filepath.Join(root, "cache"),
			Music:     filepath.Join(root, "music"),
			Resources: filepath.Join(root, "resources"),
		},
		settings: mode.DefaultSettings(),
	}
	binName := localffmpeg.BinaryName(runtime.GOOS)
	rel := "versions/ffmpeg-8.1.4-amdl.1/" + binName
	managedBin := filepath.Join(localffmpeg.Dir(dataDir), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(managedBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := localffmpeg.WriteRecord(dataDir, localffmpeg.Record{Version: "8.1.4", RelPath: rel}); err != nil {
		t.Fatal(err)
	}

	b := a.localBackend()
	if b.FFmpeg != managedBin {
		t.Fatalf("localBackend FFmpeg = %q, want %q", b.FFmpeg, managedBin)
	}

	// Demo/screenshot mode must not read managed FFmpeg from user data dir.
	a.opts.Shots = t.TempDir()
	if got := a.ffmpegDataDir(); got != "" {
		t.Fatalf("Shots ffmpegDataDir = %q, want empty", got)
	}
	a.opts.Shots = ""

	// Applying a new external wrapper captures b.Wrapper and clears wrapperApplied;
	// refreshing FFmpeg for takeover keeps b.Wrapper intact.
	a.settings.WrapperAddress = "http://127.0.0.1:41234"
	a.settings.WrapperElsewhere = true
	a.wrapperApplied = true
	b2 := a.localBackend()
	if b2.Wrapper != "http://127.0.0.1:41234" || a.wrapperApplied {
		t.Fatalf("initial localBackend: Wrapper=%q wrapperApplied=%v", b2.Wrapper, a.wrapperApplied)
	}
	b2.FFmpeg = a.resolveFFmpegPath()
	if b2.Wrapper != "http://127.0.0.1:41234" || b2.FFmpeg != managedBin {
		t.Fatalf("after takeover refresh: Wrapper=%q FFmpeg=%q", b2.Wrapper, b2.FFmpeg)
	}
}

func TestPostQueuesBeforeWindowReady(t *testing.T) {
	a := &App{}
	called := false
	// Calling post before a.win exists must queue rather than panic on nil window.
	a.post(func() { called = true })
	a.postMu.Lock()
	queued := len(a.pendingPosts)
	a.postMu.Unlock()
	if queued != 1 || called {
		t.Fatalf("queued=%d called=%v, want 1 and false", queued, called)
	}
	a.markWindowReady() // nil win in unit test still marks ready and drains without panic
	if !a.winReady {
		t.Fatal("markWindowReady did not set winReady")
	}
}
