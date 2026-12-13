package logging

import (
	"bytes"
	"context"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/config"
)

func TestPerfSpanDisabledAtInfoLevel(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	sys, err := NewTo(config.LoggingConfig{Level: "info", Console: true, BufferSize: 32}, &buf)
	if err != nil {
		t.Fatalf("NewTo: %v", err)
	}
	ctx := WithPerfMeta(t.Context(), PerfMeta{JobID: "job_1", ItemID: "item_1", AdamID: "123"})
	span := BeginPerfSpan(ctx, sys.Logger, "cdn_download", "codec", "alac")
	if span.log != nil {
		t.Fatalf("expected no-op span when debug logging is disabled")
	}
	span.End("bytes", int64(1024))
	RecordPerfSpan(ctx, sys.Logger, "job_queue_wait", time.Now().Add(-time.Second), time.Now())

	if buf.Len() != 0 {
		t.Fatalf("expected empty console output at info level, got %q", buf.String())
	}
	if page := sys.Store.List(Filter{Limit: 10}); len(page.Entries) != 0 {
		t.Fatalf("expected no captured entries at info level, got %d", len(page.Entries))
	}
}

func TestPerfSpanEmitsDebugTelemetryWithInheritedMeta(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testPerfSpanEmitsDebugTelemetryWithInheritedMeta)
}

func testPerfSpanEmitsDebugTelemetryWithInheritedMeta(t *testing.T) {
	var buf bytes.Buffer
	sys, err := NewTo(config.LoggingConfig{Level: "debug", Console: true, BufferSize: 32}, &buf)
	if err != nil {
		t.Fatalf("NewTo: %v", err)
	}

	ctx := NewContext(t.Context(), sys.Logger)
	ctx = WithPerfMeta(ctx, PerfMeta{JobID: "job_42"})
	ctx = WithPerfMeta(ctx, PerfMeta{ItemID: "item_7", AdamID: "999"})

	span := BeginPerfSpan(ctx, nil, "cdn_download", "codec", "alac")
	time.Sleep(2 * time.Millisecond)
	span.End("bytes", int64(4096), "job_id", "job_override")

	start := time.Unix(1700000000, 0)
	RecordPerfSpan(ctx, nil, "job_queue_wait", start, start.Add(15*time.Millisecond), "detail", "record")

	page := sys.Store.List(Filter{Limit: 10})
	if len(page.Entries) != 2 {
		t.Fatalf("expected 2 captured span entries, got %d", len(page.Entries))
	}

	first := page.Entries[0]
	if first.Message != "perf span" || first.Level != "debug" {
		t.Fatalf("unexpected entry header: %+v", first)
	}
	if first.Attributes["stage"] != "cdn_download" {
		t.Fatalf("stage = %v, want cdn_download", first.Attributes["stage"])
	}
	if first.Attributes["job_id"] != "job_override" {
		t.Fatalf("job_id override = %v, want job_override", first.Attributes["job_id"])
	}
	if first.Attributes["item_id"] != "item_7" || first.Attributes["adam_id"] != "999" {
		t.Fatalf("missing inherited item/adam meta: %+v", first.Attributes)
	}
	startNS, ok1 := first.Attributes["start_ns"].(int64)
	endNS, ok2 := first.Attributes["end_ns"].(int64)
	if !ok1 || !ok2 || endNS-startNS != int64(2*time.Millisecond) || first.Attributes["dur_ms"] != 2.0 {
		t.Fatalf("invalid start_ns/end_ns: %+v", first.Attributes)
	}

	second := page.Entries[1]
	if second.Attributes["stage"] != "job_queue_wait" || second.Attributes["dur_ms"] != 15.0 {
		t.Fatalf("unexpected recorded span: %+v", second.Attributes)
	}
	if second.Attributes["job_id"] != "job_42" {
		t.Fatalf("expected inherited job_id=job_42, got %v", second.Attributes["job_id"])
	}
}

func TestPerfMetaFromNilContext(t *testing.T) {
	t.Parallel()
	var nilCtx context.Context
	if got := PerfMetaFromContext(nilCtx); got != (PerfMeta{}) {
		t.Fatalf("expected zero PerfMeta for nil context, got %+v", got)
	}
}
