package logging

import (
	"context"
	"log/slog"
	"math"
	"time"
)

// PerfMeta carries correlation IDs attached to a context so nested debug
// performance spans automatically inherit their job, item and catalog identity
// without threading extra parameters through internal helpers.
type PerfMeta struct {
	JobID  string
	ItemID string
	AdamID string
}

type perfMetaKey struct{}

// WithPerfMeta returns ctx with non-empty fields of meta merged on top of any
// PerfMeta already attached to ctx.
func WithPerfMeta(ctx context.Context, meta PerfMeta) context.Context {
	cur := PerfMetaFromContext(ctx)
	if meta.JobID != "" {
		cur.JobID = meta.JobID
	}
	if meta.ItemID != "" {
		cur.ItemID = meta.ItemID
	}
	if meta.AdamID != "" {
		cur.AdamID = meta.AdamID
	}
	return context.WithValue(ctx, perfMetaKey{}, cur)
}

// PerfMetaFromContext returns the PerfMeta stored on ctx, or the zero value.
func PerfMetaFromContext(ctx context.Context) PerfMeta {
	if ctx == nil {
		return PerfMeta{}
	}
	meta, _ := ctx.Value(perfMetaKey{}).(PerfMeta)
	return meta
}

// PerfSpan tracks a debug-only timed span. When debug logging is disabled,
// BeginPerfSpan returns a zero-value PerfSpan whose End method is a no-op,
// avoiding clock reads and attribute allocations on the default info level.
type PerfSpan struct {
	log   *slog.Logger
	meta  PerfMeta
	stage string
	start time.Time
	base  []any
}

// BeginPerfSpan starts a debug-gated performance span if debug logging is
// active on ctx's logger (or fallback). Call End when the stage finishes.
func BeginPerfSpan(ctx context.Context, fallback *slog.Logger, stage string, attrs ...any) PerfSpan {
	log := FromContext(ctx, fallback)
	if !VerboseEnabled(ctx, log, slog.LevelDebug) {
		return PerfSpan{}
	}
	return PerfSpan{
		log:   log,
		meta:  PerfMetaFromContext(ctx),
		stage: stage,
		start: time.Now(),
		base:  attrs,
	}
}

// End finishes the span and emits a structured "perf span" debug log record.
// Safe to call on a zero-value PerfSpan.
func (s PerfSpan) End(extra ...any) {
	if s.log == nil {
		return
	}
	dur := time.Since(s.start)
	if dur < 0 {
		dur = 0
	}
	startNS := s.start.UnixNano()
	endNS := startNS + dur.Nanoseconds()
	emitPerfSpan(s.log, s.meta, s.stage, startNS, endNS, dur, s.base, extra)
}

// RecordPerfSpan emits a "perf span" debug record for an already-measured
// [start, end] interval when debug logging is active.
func RecordPerfSpan(ctx context.Context, fallback *slog.Logger, stage string, start, end time.Time, attrs ...any) {
	log := FromContext(ctx, fallback)
	if !VerboseEnabled(ctx, log, slog.LevelDebug) || start.IsZero() {
		return
	}
	dur := end.Sub(start)
	if dur < 0 {
		dur = 0
	}
	startNS := start.UnixNano()
	endNS := startNS + dur.Nanoseconds()
	emitPerfSpan(log, PerfMetaFromContext(ctx), stage, startNS, endNS, dur, attrs, nil)
}

// RoundMS formats d as milliseconds rounded to microsecond precision (3 decimals).
func RoundMS(d time.Duration) float64 {
	return math.Round(float64(d.Microseconds())) / 1000.0
}

func emitPerfSpan(log *slog.Logger, meta PerfMeta, stage string, startNS, endNS int64, dur time.Duration, base, extra []any) {
	attrs := make([]any, 0, 14+len(base)+len(extra))
	attrs = append(attrs,
		"stage", stage,
		"start_ns", startNS,
		"end_ns", endNS,
		"dur_ms", RoundMS(dur),
	)
	if meta.JobID != "" && !hasAttrKey("job_id", base, extra) {
		attrs = append(attrs, "job_id", meta.JobID)
	}
	if meta.ItemID != "" && !hasAttrKey("item_id", base, extra) {
		attrs = append(attrs, "item_id", meta.ItemID)
	}
	if meta.AdamID != "" && !hasAttrKey("adam_id", base, extra) {
		attrs = append(attrs, "adam_id", meta.AdamID)
	}
	attrs = append(attrs, base...)
	attrs = append(attrs, extra...)
	log.Debug("perf span", attrs...)
}

func hasAttrKey(key string, slices ...[]any) bool {
	for _, s := range slices {
		for i := 0; i+1 < len(s); i += 2 {
			if k, ok := s[i].(string); ok && k == key {
				return true
			}
		}
	}
	return false
}
