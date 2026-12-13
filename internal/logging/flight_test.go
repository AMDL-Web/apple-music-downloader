package logging

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amdl/internal/config"
)

func TestFlightRecorderCapturesDebugAtInfoLevelWhileKeepingConsoleAndPerfQuiet(t *testing.T) {
	t.Parallel()
	var console bytes.Buffer
	cfg := config.Default().Logging
	cfg.Level = "info"
	cfg.Console = true
	cfg.BufferSize = 16

	sys, err := NewWithOptions(cfg, Options{
		Console:        &console,
		FlightCapacity: 32,
		ErrorCapacity:  8,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()

	sys.Logger.Debug("codec decision", "component", "media", "codec", "alac")
	sys.Logger.Info("track started", "component", "media")

	// PerfSpan must stay a zero-cost no-op at info level even though FlightRecorder captures debug.
	span := BeginPerfSpan(t.Context(), sys.Logger, "cdn_download")
	if span.log != nil {
		t.Fatal("PerfSpan must stay disabled at logging.level=info")
	}
	span.End()

	// Console and live Store see only info+.
	if strings.Contains(console.String(), "codec decision") {
		t.Fatalf("debug record leaked to info console: %s", console.String())
	}
	if !strings.Contains(console.String(), "track started") {
		t.Fatalf("info record missing from console: %s", console.String())
	}
	livePage := sys.Store.List(Filter{Limit: 10})
	if len(livePage.Entries) != 1 || livePage.Entries[0].Message != "track started" {
		t.Fatalf("live store = %#v, want only info record", livePage.Entries)
	}

	// FlightRecorder holds both debug and info records.
	snap := sys.Flight.Snapshot(Filter{})
	if len(snap) != 2 || snap[0].Message != "codec decision" || snap[1].Message != "track started" {
		t.Fatalf("flight snapshot = %#v, want [codec decision, track started]", snap)
	}

	// Switching to explicit debug activates PerfSpan and live Store debug visibility.
	if err := sys.SetLevel("debug"); err != nil {
		t.Fatal(err)
	}
	span2 := BeginPerfSpan(t.Context(), sys.Logger, "decrypt_mux")
	if span2.log == nil {
		t.Fatal("PerfSpan must activate when logging.level=debug")
	}
	span2.End()
	if !strings.Contains(console.String(), "perf span") {
		t.Fatalf("perf span missing at explicit debug level: %s", console.String())
	}
}

func TestFlightRecorderProtectsErrorsFromDebugBursts(t *testing.T) {
	t.Parallel()
	cfg := config.Default().Logging
	cfg.Level = "info"
	cfg.Console = false
	cfg.BufferSize = 4

	sys, err := NewWithOptions(cfg, Options{
		FlightCapacity: 4,
		ErrorCapacity:  4,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()

	sys.Logger.Error("initial wrapper auth failed", "component", "wrapper")
	for i := range 20 {
		sys.Logger.Debug("noisy breadcrumb", "seq", i)
	}

	snap := sys.Flight.Snapshot(Filter{})
	var sawError bool
	for _, e := range snap {
		if e.Message == "initial wrapper auth failed" {
			sawError = true
			break
		}
	}
	if !sawError {
		t.Fatalf("earlier error was evicted by debug burst: %#v", snap)
	}
}

func TestFlightRecorderRollingDiskPersistenceAcrossRestarts(t *testing.T) {
	t.Parallel()
	diskPath := filepath.Join(t.TempDir(), "logs", "diagnostics.jsonl")
	cfg := config.Default().Logging
	cfg.Level = "info"
	cfg.Console = false

	// Session 1: write enough entries to force at least one rotation.
	sys1, err := NewWithOptions(cfg, Options{
		DiskPath:       diskPath,
		DiskMaxBytes:   512,
		FlightCapacity: 4,
		ErrorCapacity:  4,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		sys1.Logger.Debug(fmt.Sprintf("session1-msg-%02d", i), "padding", strings.Repeat("x", 40))
	}
	if err := sys1.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(diskPath + ".1"); err != nil {
		t.Fatalf("expected rotated backup %s.1: %v", diskPath, err)
	}

	// Session 2: fresh process opens the same diskPath and sees prior session records + new ones.
	sys2, err := NewWithOptions(cfg, Options{
		DiskPath:       diskPath,
		DiskMaxBytes:   512,
		FlightCapacity: 8,
		ErrorCapacity:  4,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sys2.Close()

	sys2.Logger.Warn("session2-after-restart")

	snap := sys2.Flight.Snapshot(Filter{})
	var sawOld, sawNew bool
	for _, e := range snap {
		if strings.HasPrefix(e.Message, "session1-msg-") {
			sawOld = true
		}
		if e.Message == "session2-after-restart" {
			sawNew = true
		}
	}
	if !sawOld || !sawNew {
		t.Fatalf("expected both prior-session and current-session entries, got %d entries: %#v", len(snap), snap)
	}
}

func TestFlightRecorderConcurrentWriteAndSnapshotRace(t *testing.T) {
	t.Parallel()
	diskPath := filepath.Join(t.TempDir(), "diagnostics.jsonl")
	cfg := config.Default().Logging
	cfg.Level = "info"
	cfg.Console = false

	sys, err := NewWithOptions(cfg, Options{
		DiskPath:       diskPath,
		DiskMaxBytes:   1024,
		FlightCapacity: 16,
		ErrorCapacity:  8,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()

	var wg sync.WaitGroup
	start := make(chan struct{})
	for g := range 4 {
		wg.Go(func() {
			<-start
			for i := range 25 {
				sys.Logger.Debug("concurrent debug", "g", g, "i", i)
				if i%7 == 0 {
					sys.Logger.Error("concurrent err", "g", g, "i", i)
				}
			}
		})
	}
	wg.Go(func() {
		<-start
		for range 10 {
			_ = sys.Flight.Snapshot(Filter{})
		}
	})
	close(start)
	wg.Wait()
}

func TestRedactStringAndAnonymizePath(t *testing.T) {
	t.Parallel()
	jwt := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature123456"
	raw := "proxy socks5://alice:s3cr3t@10.0.0.1:1080 Authorization: Bearer super_secret_token_99 " +
		"Media-User-Token=mut_abc123 " + jwt + " account alice.smith@example.com " +
		"path /home/alice/Music/AMDL/song.m4a win C:\\Users\\Bob\\AppData\\AMDL\\amdl.db"

	redacted := RedactString(raw)
	for _, leaked := range []string{"s3cr3t", "super_secret_token_99", "mut_abc123", jwt, "alice.smith@example.com"} {
		if strings.Contains(redacted, leaked) {
			t.Fatalf("secret %q leaked in RedactString output: %s", leaked, redacted)
		}
	}
	if !strings.Contains(redacted, "socks5://[REDACTED]@10.0.0.1:1080") {
		t.Fatalf("expected URL userinfo redacted: %s", redacted)
	}
	if !strings.Contains(redacted, "a***@example.com") {
		t.Fatalf("expected masked email: %s", redacted)
	}

	anon := SanitizeExportText(raw, "/home/alice")
	if strings.Contains(anon, "/home/alice") || strings.Contains(anon, `C:\Users\Bob`) {
		t.Fatalf("home directory not anonymized: %s", anon)
	}
	if !strings.Contains(anon, "~/Music/AMDL/song.m4a") {
		t.Fatalf("expected ~/ subpath preserved: %s", anon)
	}

	// Verify wrapped error values logged via slog are also redacted on live & flight paths.
	cfg := config.Default().Logging
	cfg.Console = false
	sys, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()
	sys.Logger.Error("upstream failed", "error", errors.New("connect https://user:pass99@wrapper.example.com failed for bob@icloud.com"))
	snap := sys.Flight.Snapshot(Filter{})
	if len(snap) != 1 {
		t.Fatalf("want 1 entry, got %d", len(snap))
	}
	errAttr, _ := snap[0].Attributes["error"].(string)
	if strings.Contains(errAttr, "pass99") || strings.Contains(errAttr, "bob@icloud.com") {
		t.Fatalf("error attr leaked secrets: %q", errAttr)
	}
}

func TestDiagnosticLogPath(t *testing.T) {
	t.Parallel()
	if got := DiagnosticLogPath(filepath.Join("/data", "db", "amdl.db")); got != filepath.Join("/data", "logs", "diagnostics.jsonl") {
		t.Fatalf("db subdir path = %q", got)
	}
	if got := DiagnosticLogPath(filepath.Join("/flat", "amdl.db")); got != filepath.Join("/flat", "logs", "diagnostics.jsonl") {
		t.Fatalf("flat path = %q", got)
	}
	if got := DiagnosticLogPath(":memory:"); got != "" {
		t.Fatalf("memory path = %q, want empty", got)
	}
}
