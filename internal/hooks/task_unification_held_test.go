package hooks

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Held ATDD tests: Editor round-trip and ReloadExecFile smooth compatibility
// for legacy song/artist hooks.
func TestLegacyHookEditorAndExecReloadSmoothCompat(t *testing.T) {
	t.Parallel()

	initial := Entry{
		Name:     "legacy-wh",
		Type:     typeWebhook,
		URL:      "https://example.com/hook",
		Events:   []string{"job_finished"},
		JobTypes: []string{"song"},
	}
	st := newMemHookStore(true, []Entry{initial})
	d := NewDispatcher(Config{Enabled: true, Entries: []Entry{initial}}, nil, discardLogger())
	ed := NewEditor(st, nil, d)

	// 1. Patch omitting JobTypes preserves legacy ["song"].
	events := []string{"job_finished", "job_failed"}
	listed, err := ed.PutWebhook("legacy-wh", WebhookPatch{Events: &events})
	if err != nil {
		t.Fatalf("patch omitting job_types: %v", err)
	}
	if !slices.Equal(listed.JobTypes, []string{"song"}) {
		t.Fatalf("after omitting job_types, got %+v, want [song]", listed.JobTypes)
	}

	// 2. Patch with explicit empty slice clears to [] (all types).
	empty := []string{}
	listed, err = ed.PutWebhook("legacy-wh", WebhookPatch{JobTypes: &empty})
	if err != nil {
		t.Fatalf("patch clearing job_types: %v", err)
	}
	if len(listed.JobTypes) != 0 {
		t.Fatalf("after explicit [], got %v, want empty", listed.JobTypes)
	}

	// 3. ReloadExecFile loads legacy song & artist exec hooks cleanly.
	yamlPath := filepath.Join(t.TempDir(), "hooks.yaml")
	content := `enabled: true
entries:
  - name: legacy-exec
    type: exec
    events: [job_finished]
    job_types: [song, artist]
    command: "true"
`
	if err := os.WriteFile(yamlPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	execs, err := ReloadExecFile(yamlPath)
	if err != nil {
		t.Fatalf("ReloadExecFile rejected legacy job_types: %v", err)
	}
	if len(execs) != 1 || !slices.Equal(execs[0].JobTypes, []string{"song", "artist"}) {
		t.Fatalf("reloaded exec job_types = %+v, want [song artist]", execs)
	}
}
