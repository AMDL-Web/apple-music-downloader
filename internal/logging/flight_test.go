package logging

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

func TestRedactStringRedactsAMDLDeepLinkSecrets(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		input  string
		secret string
	}{
		{
			name:   "amdl connect token query",
			input:  `parse "amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev&token=tok_SECRET123&name=bad\nname": net/url: invalid control character in URL`,
			secret: "tok_SECRET123",
		},
		{
			name:   "amdl connect ticket query",
			input:  "invalid deep link amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev&ticket=ctk_SECRET456",
			secret: "ctk_SECRET456",
		},
		{
			name:   "amdl connect userinfo and query",
			input:  "amdl://alice:pw_SECRET789@wrapper/connect?ticket=ctk_SECRET999",
			secret: "pw_SECRET789",
		},
		{
			name:   "token after raw newline in malformed query",
			input:  "amdl://wrapper/connect?name=bad\nname&token=tok_AFTER_NL",
			secret: "tok_AFTER_NL",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := RedactString(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("RedactString leaked secret %q in %q", tc.secret, got)
			}
		})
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

type testDiskFile struct {
	*os.File
	onWrite func(p []byte) error
	writes  *atomic.Int64
	syncs   *atomic.Int64
}

func (f *testDiskFile) Write(p []byte) (int, error) {
	if f.writes != nil {
		f.writes.Add(1)
	}
	if f.onWrite != nil {
		if err := f.onWrite(p); err != nil {
			return 0, err
		}
	}
	return f.File.Write(p)
}

func (f *testDiskFile) Sync() error {
	if f.syncs != nil {
		f.syncs.Add(1)
	}
	return f.File.Sync()
}

func wrapTestDiskOpen(writes, syncs *atomic.Int64, onWrite func(p []byte) error) diskOpenFunc {
	return func(path string) (diskFile, int64, error) {
		raw, size, err := defaultOpenDisk(path)
		if err != nil {
			return nil, 0, err
		}
		return &testDiskFile{
			File:    raw.(*os.File),
			onWrite: onWrite,
			writes:  writes,
			syncs:   syncs,
		}, size, nil
	}
}

func TestFlightRecorderAppendDoesNotBlockOnSlowDiskAndCloseDrains(t *testing.T) {
	t.Parallel()

	diskPath := filepath.Join(t.TempDir(), "diagnostics.jsonl")
	gate := make(chan struct{})
	writeStarted := make(chan struct{})
	var startOnce sync.Once
	var writes, syncs atomic.Int64

	fr := newFlightRecorder(FlightOptions{
		DiskPath:       diskPath,
		DiskMaxBytes:   4096, // small enough to trigger 1 rotation across 41 entries while retaining all in .1 + active
		FlightCapacity: 64,
		ErrorCapacity:  16,
	}, flightInternals{
		openDisk: wrapTestDiskOpen(&writes, &syncs, func(_ []byte) error {
			startOnce.Do(func() { close(writeStarted) })
			<-gate
			return nil
		}),
		bufferBytes:   64,
		flushInterval: 50 * time.Millisecond,
	})
	if err := fr.DiskError(); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	// Trigger an immediate flush so the background writer enters the blocked Write syscall.
	fr.Append(Entry{Time: now, Level: "warn", Message: "trigger-slow-write"})
	select {
	case <-writeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background writer to start Write")
	}

	// Start a concurrent Snapshot while the writer is stalled on disk I/O.
	snapDone := make(chan []Entry, 1)
	go func() {
		snapDone <- fr.Snapshot(Filter{})
	}()

	// Append 40 more entries while disk Write is completely blocked; callers must not stall.
	appendStart := time.Now()
	const extra = 40
	for i := range extra {
		fr.Append(Entry{
			Time:       now.Add(time.Duration(i+1) * time.Millisecond),
			Level:      "debug",
			Message:    fmt.Sprintf("async-msg-%02d", i),
			Attributes: map[string]any{"padding": strings.Repeat("p", 40)},
		})
	}
	if elapsed := time.Since(appendStart); elapsed > 200*time.Millisecond {
		t.Fatalf("Append blocked while disk writer was stalled: elapsed=%v", elapsed)
	}
	if got := syncs.Load(); got != 0 {
		t.Fatalf("expected 0 fsync calls during Append/Snapshot, got %d", got)
	}

	// Unblock disk writes and confirm Snapshot finishes without calling fsync.
	close(gate)
	select {
	case <-snapDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Snapshot after unblocking disk")
	}
	if got := syncs.Load(); got != 0 {
		t.Fatalf("Snapshot must flush bufio.Writer without fsync; got %d Sync calls", got)
	}

	// Close must drain all queued entries, flush, sync, and close cleanly.
	if err := fr.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if got := syncs.Load(); got == 0 {
		t.Fatal("expected Close() to call diskFile.Sync()")
	}
	if _, err := os.Stat(diskPath + ".1"); err != nil {
		t.Fatalf("expected rotated backup file %s.1: %v", diskPath, err)
	}

	diskEntries := append(readJSONLFile(diskPath+".1"), readJSONLFile(diskPath)...)
	if len(diskEntries) != extra+1 {
		t.Fatalf("expected all %d enqueued entries drained to disk, got %d", extra+1, len(diskEntries))
	}
}

func TestFlightRecorderQueueSaturationProtectsWarnAndError(t *testing.T) {
	t.Parallel()

	diskPath := filepath.Join(t.TempDir(), "diagnostics.jsonl")
	gate := make(chan struct{})
	writeStarted := make(chan struct{})
	var startOnce sync.Once

	fr := newFlightRecorder(FlightOptions{
		DiskPath:       diskPath,
		DiskMaxBytes:   1 << 20,
		FlightCapacity: 128,
		ErrorCapacity:  16,
	}, flightInternals{
		openDisk: wrapTestDiskOpen(nil, nil, func(_ []byte) error {
			startOnce.Do(func() { close(writeStarted) })
			<-gate
			return nil
		}),
		queueCapacity: 16,
		bufferBytes:   64,
		flushInterval: 50 * time.Millisecond,
	})
	if err := fr.DiskError(); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	fr.Append(Entry{Time: now, Level: "warn", Message: "stall-writer"})
	select {
	case <-writeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for writer to stall")
	}

	// Flood debug entries past queue capacity; Append must not block and excess must drop.
	for i := range 40 {
		fr.Append(Entry{
			Time:    now.Add(time.Duration(i+1) * time.Millisecond),
			Level:   "debug",
			Message: fmt.Sprintf("flood-debug-%02d", i),
		})
	}
	if fr.DroppedDiskEntries() == 0 {
		t.Fatal("expected excess debug entries to be dropped under queue saturation")
	}

	// Warn and error entries must fit into the reserved headroom and persist to disk.
	fr.Append(Entry{Time: now.Add(time.Second), Level: "warn", Message: "protected-warn"})
	fr.Append(Entry{Time: now.Add(2 * time.Second), Level: "error", Message: "protected-error"})

	close(gate)
	if err := fr.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	diskEntries := readJSONLFile(diskPath)
	var sawWarn, sawErr bool
	for _, e := range diskEntries {
		if e.Message == "protected-warn" {
			sawWarn = true
		}
		if e.Message == "protected-error" {
			sawErr = true
		}
	}
	if !sawWarn || !sawErr {
		t.Fatalf("expected reserved headroom to persist warn/error entries (sawWarn=%v, sawErr=%v)", sawWarn, sawErr)
	}
}

func TestFlightRecorderConcurrentAppendAndIdempotentClose(t *testing.T) {
	t.Parallel()

	diskPath := filepath.Join(t.TempDir(), "diagnostics.jsonl")
	fr := NewFlightRecorder(FlightOptions{
		DiskPath:       diskPath,
		DiskMaxBytes:   1024,
		FlightCapacity: 64,
		ErrorCapacity:  16,
	})
	if err := fr.DiskError(); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	firstAppends := make(chan struct{})
	var firstOnce sync.Once
	now := time.Now().UTC()

	for g := range 4 {
		wg.Go(func() {
			<-start
			for i := range 100 {
				fr.Append(Entry{
					Time:    now.Add(time.Duration(i) * time.Millisecond),
					Level:   "debug",
					Message: fmt.Sprintf("race-g%d-i%d", g, i),
				})
				if i%10 == 0 {
					fr.Append(Entry{
						Time:    now.Add(time.Duration(i) * time.Millisecond),
						Level:   "error",
						Message: fmt.Sprintf("race-err-g%d-i%d", g, i),
					})
				}
				if i == 10 {
					firstOnce.Do(func() { close(firstAppends) })
				}
			}
		})
	}
	for range 2 {
		wg.Go(func() {
			<-start
			for range 20 {
				_ = fr.Snapshot(Filter{})
			}
		})
	}
	for range 2 {
		wg.Go(func() {
			<-firstAppends
			if err := fr.Close(); err != nil {
				t.Errorf("concurrent Close() error = %v", err)
			}
		})
	}

	close(start)
	wg.Wait()

	// Subsequent idempotent Close and post-close Append/Snapshot must never panic or hang.
	if err := fr.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
	select {
	case <-fr.doneCh:
	default:
		t.Fatal("background writer goroutine did not exit after Close()")
	}

	fr.Append(Entry{Time: now, Level: "info", Message: "after-close"})
	snap := fr.Snapshot(Filter{})
	var sawAfterClose bool
	for _, e := range snap {
		if e.Message == "after-close" {
			sawAfterClose = true
			break
		}
	}
	if !sawAfterClose {
		t.Fatal("expected post-close Append to remain visible in in-memory flight ring")
	}
}

func TestFlightRecorderBackgroundWriteErrorReported(t *testing.T) {
	t.Parallel()

	diskPath := filepath.Join(t.TempDir(), "diagnostics.jsonl")
	wantErr := errors.New("simulated disk full")
	fr := newFlightRecorder(FlightOptions{
		DiskPath:       diskPath,
		DiskMaxBytes:   1 << 20,
		FlightCapacity: 16,
		ErrorCapacity:  8,
	}, flightInternals{
		openDisk: wrapTestDiskOpen(nil, nil, func(_ []byte) error {
			return wantErr
		}),
		bufferBytes:   64,
		flushInterval: 50 * time.Millisecond,
	})

	fr.Append(Entry{Time: time.Now().UTC(), Level: "error", Message: "trigger-write-err"})
	_ = fr.Close()

	if got := fr.DiskError(); !errors.Is(got, wantErr) {
		t.Fatalf("DiskError() = %v, want %v", got, wantErr)
	}
	if got := fr.DroppedDiskEntries(); got != 1 {
		t.Fatalf("DroppedDiskEntries() = %d, want 1", got)
	}
}

func TestFlightRecorderRecoversFromTransientWriteErrorWithBackoff(t *testing.T) {
	t.Parallel()

	diskPath := filepath.Join(t.TempDir(), "diagnostics.jsonl")
	errDiskFull := errors.New("simulated ENOSPC")

	var clockNS atomic.Int64
	baseTime := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	clockNS.Store(baseTime.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, clockNS.Load()).UTC() }
	advance := func(d time.Duration) { clockNS.Add(int64(d)) }

	var failWrites atomic.Bool
	var opens, writes atomic.Int64

	fr := newFlightRecorder(FlightOptions{
		DiskPath:       diskPath,
		DiskMaxBytes:   1 << 20,
		FlightCapacity: 64,
		ErrorCapacity:  16,
	}, flightInternals{
		openDisk: func(path string) (diskFile, int64, error) {
			opens.Add(1)
			raw, size, err := defaultOpenDisk(path)
			if err != nil {
				return nil, 0, err
			}
			return &testDiskFile{
				File:   raw.(*os.File),
				writes: &writes,
				onWrite: func(_ []byte) error {
					if failWrites.Load() {
						return errDiskFull
					}
					return nil
				},
			}, size, nil
		},
		bufferBytes:   4096, // keep entries buffered so Flush() exercises bufio.Writer error latching
		flushInterval: time.Hour,
		retryInitial:  100 * time.Millisecond,
		retryMax:      400 * time.Millisecond,
		now:           nowFn,
	})
	if err := fr.DiskError(); err != nil {
		t.Fatal(err)
	}

	// 1. Baseline healthy write.
	fr.Append(Entry{Time: baseTime, Level: "info", Message: "before-outage"})
	fr.flushDisk()
	if err := fr.DiskError(); err != nil {
		t.Fatalf("unexpected DiskError before outage: %v", err)
	}
	if got := fr.DroppedDiskEntries(); got != 0 {
		t.Fatalf("DroppedDiskEntries() = %d, want 0", got)
	}

	// 2. Transient disk-full failure on Flush(); bufio.Writer must be reset instead of latching forever.
	failWrites.Store(true)
	fr.Append(Entry{Time: baseTime.Add(time.Second), Level: "debug", Message: "lost-1"})
	fr.Append(Entry{Time: baseTime.Add(2 * time.Second), Level: "debug", Message: "lost-2"})
	fr.flushDisk()

	if got := fr.DiskError(); !errors.Is(got, errDiskFull) {
		t.Fatalf("DiskError() = %v, want %v", got, errDiskFull)
	}
	if got := fr.DroppedDiskEntries(); got != 2 {
		t.Fatalf("DroppedDiskEntries() = %d, want 2", got)
	}

	// 3. Within initial 100ms backoff: entries drop without touching disk.
	opensAfterFail := opens.Load()
	writesAfterFail := writes.Load()
	advance(50 * time.Millisecond)
	fr.Append(Entry{Time: baseTime.Add(3 * time.Second), Level: "info", Message: "dropped-in-backoff-1"})
	fr.flushDisk()
	if opens.Load() != opensAfterFail || writes.Load() != writesAfterFail {
		t.Fatalf("expected no disk retry within backoff (opens %d->%d, writes %d->%d)",
			opensAfterFail, opens.Load(), writesAfterFail, writes.Load())
	}
	if got := fr.DroppedDiskEntries(); got != 3 {
		t.Fatalf("DroppedDiskEntries() = %d, want 3", got)
	}

	// 4. Advance past 100ms backoff while still failing: retries once, fails, doubles backoff to 200ms.
	advance(50 * time.Millisecond)
	fr.Append(Entry{Time: baseTime.Add(4 * time.Second), Level: "info", Message: "retry-still-full-1"})
	fr.flushDisk()
	if opens.Load() != opensAfterFail+1 {
		t.Fatalf("opens = %d, want %d after initial backoff", opens.Load(), opensAfterFail+1)
	}
	if got := fr.DroppedDiskEntries(); got != 4 {
		t.Fatalf("DroppedDiskEntries() = %d, want 4", got)
	}

	// 150ms < 200ms doubled backoff: must not retry yet.
	opensBeforeDoubled := opens.Load()
	advance(150 * time.Millisecond)
	fr.Append(Entry{Time: baseTime.Add(5 * time.Second), Level: "info", Message: "dropped-in-doubled-backoff"})
	fr.flushDisk()
	if opens.Load() != opensBeforeDoubled {
		t.Fatalf("retried before doubled backoff elapsed: opens = %d, want %d", opens.Load(), opensBeforeDoubled)
	}
	if got := fr.DroppedDiskEntries(); got != 5 {
		t.Fatalf("DroppedDiskEntries() = %d, want 5", got)
	}

	// Advance past 200ms (fails -> 400ms cap), then past 400ms (fails -> stays capped at 400ms).
	advance(50 * time.Millisecond)
	fr.Append(Entry{Time: baseTime.Add(6 * time.Second), Level: "info", Message: "retry-still-full-2"})
	fr.flushDisk()
	advance(400 * time.Millisecond)
	fr.Append(Entry{Time: baseTime.Add(7 * time.Second), Level: "info", Message: "retry-still-full-3"})
	fr.flushDisk()
	if got := fr.DroppedDiskEntries(); got != 7 {
		t.Fatalf("DroppedDiskEntries() = %d, want 7", got)
	}

	// 5. Space returns! Advance by retryMax (400ms, confirming cap) and verify full recovery.
	failWrites.Store(false)
	advance(400 * time.Millisecond)
	fr.Append(Entry{Time: baseTime.Add(8 * time.Second), Level: "debug", Message: "after-recovery-1"})
	fr.Append(Entry{Time: baseTime.Add(9 * time.Second), Level: "info", Message: "after-recovery-2"})
	fr.flushDisk()

	if err := fr.DiskError(); err != nil {
		t.Fatalf("DiskError() after recovery = %v, want nil", err)
	}
	if got := fr.DroppedDiskEntries(); got != 7 {
		t.Fatalf("DroppedDiskEntries() after recovery = %d, want 7", got)
	}

	if err := fr.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	select {
	case <-fr.doneCh:
	default:
		t.Fatal("writer goroutine did not exit after Close()")
	}

	diskEntries := readJSONLFile(diskPath)
	seen := make(map[string]bool, len(diskEntries))
	for _, e := range diskEntries {
		seen[e.Message] = true
	}
	for _, want := range []string{"before-outage", "after-recovery-1", "after-recovery-2"} {
		if !seen[want] {
			t.Fatalf("expected %q on disk after recovery, got %#v", want, diskEntries)
		}
	}
	if seen["lost-1"] || seen["lost-2"] {
		t.Fatalf("failed outage entries unexpectedly present on disk: %#v", diskEntries)
	}
}

func TestFlightRecorderRecoversFromRotateFlushAndReopenErrors(t *testing.T) {
	t.Parallel()

	diskPath := filepath.Join(t.TempDir(), "diagnostics.jsonl")
	errFlush := errors.New("simulated rotate flush error")
	errOpen := errors.New("simulated rotate reopen error")

	var clockNS atomic.Int64
	baseTime := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	clockNS.Store(baseTime.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, clockNS.Load()).UTC() }
	advance := func(d time.Duration) { clockNS.Add(int64(d)) }

	gate := make(chan struct{})
	firstWriteStarted := make(chan struct{})
	var gateOnce sync.Once
	var failWrites atomic.Bool
	var failOpenCall atomic.Int64 // fail when open count equals this value (>0)
	var openCount atomic.Int64

	fr := newFlightRecorder(FlightOptions{
		DiskPath:       diskPath,
		DiskMaxBytes:   300,
		FlightCapacity: 64,
		ErrorCapacity:  16,
	}, flightInternals{
		openDisk: func(path string) (diskFile, int64, error) {
			n := openCount.Add(1)
			if target := failOpenCall.Load(); target > 0 && n == target {
				return nil, 0, errOpen
			}
			raw, size, err := defaultOpenDisk(path)
			if err != nil {
				return nil, 0, err
			}
			return &testDiskFile{
				File: raw.(*os.File),
				onWrite: func(_ []byte) error {
					var firstWrite bool
					gateOnce.Do(func() {
						firstWrite = true
						close(firstWriteStarted)
						<-gate
					})
					if firstWrite {
						return nil
					}
					if failWrites.Load() {
						return errFlush
					}
					return nil
				},
			}, size, nil
		},
		bufferBytes:   4096,
		flushInterval: time.Hour,
		retryInitial:  50 * time.Millisecond,
		retryMax:      200 * time.Millisecond,
		now:           nowFn,
	})
	if err := fr.DiskError(); err != nil {
		t.Fatal(err)
	}

	// 1. Write initial entry and pause writer on gate so we can batch two entries where the second
	// triggers rotateWriter() while diskBuf.Buffered() > 0.
	fr.Append(Entry{Time: baseTime, Level: "warn", Message: "pre-rotate-persisted"})
	select {
	case <-firstWriteStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial write")
	}

	fr.Append(Entry{
		Time:       baseTime.Add(time.Second),
		Level:      "debug",
		Message:    "buffered-before-rotate",
		Attributes: map[string]any{"pad": strings.Repeat("a", 60)},
	})
	fr.Append(Entry{
		Time:       baseTime.Add(2 * time.Second),
		Level:      "debug",
		Message:    "triggers-rotate-flush-err",
		Attributes: map[string]any{"pad": strings.Repeat("b", 120)},
	})
	failWrites.Store(true)
	close(gate)
	fr.flushDisk()

	if got := fr.DiskError(); !errors.Is(got, errFlush) {
		t.Fatalf("DiskError() after rotate flush error = %v, want %v", got, errFlush)
	}
	if got := fr.DroppedDiskEntries(); got != 2 {
		t.Fatalf("DroppedDiskEntries() after rotate flush error = %d, want 2", got)
	}

	// 2. Allow writes and the first reopen (open #2) to succeed, but fail rotateWriter's reopen (open #3).
	failWrites.Store(false)
	failOpenCall.Store(openCount.Load() + 2)
	advance(50 * time.Millisecond)
	fr.Append(Entry{
		Time:       baseTime.Add(3 * time.Second),
		Level:      "debug",
		Message:    "triggers-rotate-reopen-err",
		Attributes: map[string]any{"pad": strings.Repeat("c", 220)},
	})
	fr.flushDisk()

	if got := fr.DiskError(); !errors.Is(got, errOpen) {
		t.Fatalf("DiskError() after rotate reopen error = %v, want %v", got, errOpen)
	}
	if got := fr.DroppedDiskEntries(); got != 3 {
		t.Fatalf("DroppedDiskEntries() after rotate reopen error = %d, want 3", got)
	}
	if _, err := os.Stat(diskPath + ".1"); err != nil {
		t.Fatalf("expected rotated backup %s.1 after flush recovered: %v", diskPath, err)
	}

	// 3. Entry arriving while diskFile is nil and within backoff is accounted for, not silently dropped.
	fr.Append(Entry{Time: baseTime.Add(4 * time.Second), Level: "info", Message: "dropped-while-nil"})
	fr.flushDisk()
	if got := fr.DroppedDiskEntries(); got != 4 {
		t.Fatalf("DroppedDiskEntries() while diskFile nil = %d, want 4", got)
	}

	// 4. Advance past doubled backoff (100ms) with openDisk healthy again: must reopen and persist.
	failOpenCall.Store(0)
	advance(100 * time.Millisecond)
	fr.Append(Entry{Time: baseTime.Add(5 * time.Second), Level: "info", Message: "recovered-after-rotate"})
	fr.flushDisk()

	if err := fr.DiskError(); err != nil {
		t.Fatalf("DiskError() after rotate recovery = %v, want nil", err)
	}
	if got := fr.DroppedDiskEntries(); got != 4 {
		t.Fatalf("DroppedDiskEntries() after rotate recovery = %d, want 4", got)
	}

	if err := fr.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	backupEntries := readJSONLFile(diskPath + ".1")
	activeEntries := readJSONLFile(diskPath)
	var sawBackup, sawRecovered bool
	for _, e := range backupEntries {
		if e.Message == "pre-rotate-persisted" {
			sawBackup = true
		}
	}
	for _, e := range activeEntries {
		if e.Message == "recovered-after-rotate" {
			sawRecovered = true
		}
	}
	if !sawBackup || !sawRecovered {
		t.Fatalf("expected pre-rotate in .1 (%v) and post-recovery in active (%v); backup=%#v active=%#v",
			sawBackup, sawRecovered, backupEntries, activeEntries)
	}
}

func BenchmarkFlightRecorderAppendParallel(b *testing.B) {
	diskPath := filepath.Join(b.TempDir(), "diagnostics.jsonl")
	fr := NewFlightRecorder(FlightOptions{
		DiskPath:       diskPath,
		DiskMaxBytes:   64 << 10, // 64 KiB to trigger rotation during benchmark
		FlightCapacity: DefaultFlightCapacity,
		ErrorCapacity:  DefaultErrorCapacity,
	})
	b.Cleanup(func() {
		_ = fr.Close()
	})
	if err := fr.DiskError(); err != nil {
		b.Fatal(err)
	}

	now := time.Now().UTC()
	attrs := map[string]any{
		"component": "media",
		"codec":     "alac",
		"track_id":  "1234567890",
	}

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			fr.Append(Entry{
				Time:       now,
				Level:      "debug",
				Message:    "download segment complete",
				Attributes: attrs,
			})
		}
	})
	b.StopTimer()
}
