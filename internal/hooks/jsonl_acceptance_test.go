package hooks

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"

	"amdl/internal/domain"
)

// TestExecProtocolYAMLValidation_Acceptance verifies the opt-in exec protocol
// field contract in hooks.yaml and its sanitized listing output.
func TestExecProtocolYAMLValidation_Acceptance(t *testing.T) {
	t.Parallel()

	t.Run("exec jsonl_v1 loads and appears in listing", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`
enabled: true
entries:
  - name: "repair-alac"
    type: "exec"
    protocol: "jsonl_v1"
    events: ["job_finished"]
    timeout_seconds: 600
    command: "true"
`)
		cfg, err := ParseConfig(raw)
		if err != nil {
			t.Fatalf("LoadBytes(exec jsonl_v1) error = %v, want nil", err)
		}
		d := NewDispatcher(cfg, nil, discardLogger())
		b, err := json.Marshal(d.List())
		if err != nil {
			t.Fatalf("marshal Listing: %v", err)
		}
		var got struct {
			Entries []map[string]any `json:"entries"`
		}
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("unmarshal Listing: %v", err)
		}
		if len(got.Entries) != 1 {
			t.Fatalf("entries = %d, want 1", len(got.Entries))
		}
		if got.Entries[0]["protocol"] != "jsonl_v1" {
			t.Fatalf("listing entry protocol = %v, want %q (full entry: %s)", got.Entries[0]["protocol"], "jsonl_v1", string(b))
		}
	})

	t.Run("legacy exec without protocol omits protocol in listing", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`
enabled: true
entries:
  - name: "legacy-cmd"
    type: "exec"
    events: ["job_finished"]
    command: "true"
`)
		cfg, err := ParseConfig(raw)
		if err != nil {
			t.Fatalf("LoadBytes(legacy exec) error = %v", err)
		}
		d := NewDispatcher(cfg, nil, discardLogger())
		b, _ := json.Marshal(d.List())
		var got struct {
			Entries []map[string]any `json:"entries"`
		}
		_ = json.Unmarshal(b, &got)
		if _, has := got.Entries[0]["protocol"]; has {
			t.Fatalf("legacy entry unexpectedly exposed protocol: %s", string(b))
		}
	})

	t.Run("invalid exec protocol rejected", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`
enabled: true
entries:
  - name: "bad-proto"
    type: "exec"
    protocol: "unsupported_v99"
    events: ["job_finished"]
    command: "true"
`)
		if _, err := ParseConfig(raw); err == nil {
			t.Fatal("LoadBytes accepted unsupported exec protocol; want validation error")
		}
	})

	t.Run("protocol on webhook rejected", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`
enabled: true
entries:
  - name: "bad-webhook"
    type: "webhook"
    protocol: "jsonl_v1"
    events: ["job_finished"]
    url: "https://example.com/hook"
`)
		if _, err := ParseConfig(raw); err == nil {
			t.Fatal("LoadBytes accepted protocol on webhook entry; want validation error")
		}
	})
}

// TestExecLegacyStdoutUnchanged_Acceptance proves that legacy exec hooks
// (protocol omitted) continue to ignore arbitrary non-JSON stdout and succeed.
func TestExecLegacyStdoutUnchanged_Acceptance(t *testing.T) {
	t.Parallel()

	cmd := "printf 'plain debug output not json\\n'"
	if runtime.GOOS == "windows" {
		cmd = "echo plain debug output not json"
	}
	collector := newEventCollector(2)
	d := NewDispatcher(Config{
		Enabled: true,
		Entries: []Entry{{
			Name:    "legacy-noisy",
			Type:    "exec",
			Events:  []string{"job_finished"},
			Command: cmd,
		}},
	}, collector.record, discardLogger())

	d.Dispatch("job_finished", domain.Job{ID: "job-legacy-1", Type: "album", Status: domain.JobCompleted, CompletedItems: 1}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	collector.mu.Lock()
	evs := append([]domain.Event(nil), collector.evs...)
	collector.mu.Unlock()
	var succeeded *domain.Event
	for i := range evs {
		if evs[i].Type == domain.EventHookSucceeded {
			succeeded = &evs[i]
		}
	}
	if succeeded == nil {
		t.Fatalf("expected hook_succeeded for legacy noisy stdout, got events: %+v", evs)
	}
	if strings.TrimSpace(succeeded.Message) != "" {
		t.Fatalf("legacy hook_succeeded Message = %q, want empty", succeeded.Message)
	}
}
