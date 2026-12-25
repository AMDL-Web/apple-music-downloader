package hooks

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalExecEditsAreAtomicAndIsolated(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "hooks.yaml")
	web := Entry{Name: "web", Type: "webhook", Events: []string{"job_finished"}, URL: "https://example.org/"}
	s := newMemHookStore(true, []Entry{web})
	d := NewDispatcher(Config{Enabled: true, Entries: []Entry{web}}, nil, discardLogger())
	ed := NewEditor(s, nil, d)
	ed.SetHooksPath(path)
	e := Entry{Name: "repair", Type: "exec", Events: web.Events, Command: "true", Protocol: ProtocolJSONL, TimeoutSeconds: 3600}
	if err := ed.EditLocalExec(t.Context(), "", &e); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(raw)
	if err != nil || len(cfg.Entries) != 1 || cfg.Entries[0].Command != "true" || len(d.List().Entries) != 2 {
		t.Fatal(err, cfg, d.List())
	}
	for _, bad := range []Entry{web, {Name: "web", Type: "exec", Command: "bad", Events: web.Events}, {Name: "bad", Type: "exec", Command: "", Events: web.Events}} {
		if err := ed.EditLocalExec(t.Context(), "repair", &bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(raw) {
		t.Fatal("failed edit changed file")
	}
	e.Name = "renamed"
	e.Enabled = new(bool)
	if err := ed.EditLocalExec(t.Context(), "repair", &e); err != nil {
		t.Fatal(err)
	}
	if got := d.List().Entries[0]; got.Enabled || got.Name != "renamed" {
		t.Fatal(got)
	}
	if err := ed.EditLocalExec(t.Context(), "renamed", nil); err != nil {
		t.Fatal(err)
	}
	if got := d.List().Entries; len(got) != 1 || got[0].Name != "web" || len(s.rows) != 1 || s.rows[0].Name != "web" {
		t.Fatal(got, s.rows)
	}
}

func TestLocalEditPreservesOtherYAMLAndDetectsExternalChanges(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "hooks.yaml")
	raw := []byte("# managed locally\nentries:\n  - name: transcode\n    type: exec\n    events: [job_finished]\n    command: true # keep this note\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	ed := NewEditor(newMemHookStore(true, nil), cfg.Entries, NewDispatcher(cfg, nil, discardLogger()))
	ed.SetHooksPath(path)
	next := Entry{Name: "index", Type: "exec", Events: []string{"job_finished"}, Command: "index"}
	if err := ed.EditLocalExec(t.Context(), "", &next); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(b, []byte("keep this note")) || !bytes.Contains(b, []byte("managed locally")) {
		t.Fatal(err, string(b))
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := ed.EditLocalExec(t.Context(), "index", nil); err == nil {
		t.Fatal("stale delete accepted")
	}
}
