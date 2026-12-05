package media

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"amdl/internal/domain"
)

// A failed attempt inside a codec is an operation_* event whose phase is the
// codec; there are no codec_retry/codec_exhausted/codec_recovered types.
func TestRetryEventsAreOperationTypesWithCodecPhase(t *testing.T) {
	t.Parallel()
	d := newTestDownloader(&Downloader{})
	reporter := &recordingReporter{}
	item := &domain.JobItem{ID: "item-1", JobID: "job-1"}
	ctx := context.Background()
	d.emitRetryEvent(ctx, reporter, "job-1", item, "download", "alac", retryFailure{Attempt: 1, MaxAttempts: 3, Delay: time.Second, WillRetry: true, Err: errors.New("reset")})
	d.emitRetryEvent(ctx, reporter, "job-1", item, "decrypt", "alac", retryFailure{Attempt: 3, MaxAttempts: 3, Err: errors.New("timeout")})
	d.emitRecoveredEvent(ctx, reporter, "job-1", item, "download", "alac", 2)
	d.emitRetryEvent(ctx, reporter, "job-1", nil, "resolve_tracks", "", retryFailure{Attempt: 1, MaxAttempts: 2, WillRetry: true, Err: errors.New("503")})

	want := []struct {
		eventType domain.EventType
		phase     string
	}{
		{"operation_retry", "alac"},
		{"operation_exhausted", "alac"},
		{"operation_recovered", "alac"},
		{"operation_retry", "resolve_tracks"},
	}
	if len(reporter.events) != len(want) {
		t.Fatalf("events = %+v, want %d", reporter.events, len(want))
	}
	for i, w := range want {
		ev := reporter.events[i]
		if ev.Type != w.eventType || ev.Phase != w.phase {
			t.Errorf("event %d = %s/%s, want %s/%s", i, ev.Type, ev.Phase, w.eventType, w.phase)
		}
		var payload map[string]any
		if err := json.Unmarshal(ev.Payload, &payload); err != nil {
			t.Errorf("event %d payload %s is not a JSON object: %v", i, ev.Payload, err)
		}
	}
}
