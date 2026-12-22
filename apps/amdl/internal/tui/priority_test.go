package tui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"charm.land/lipgloss/v2"

	"amdl/internal/client"
	"amdl/internal/config"
)

func TestPriorityCodecsMatchConfig(t *testing.T) {
	t.Parallel()

	for _, id := range config.Codecs {
		label, ok := codecLabels[id]
		if !ok || strings.TrimSpace(label) == "" {
			t.Errorf("config.Codecs entry %q is missing a TUI display label", id)
		}
	}
	for id := range codecLabels {
		if !slices.Contains(config.Codecs, id) {
			t.Errorf("codecLabels contains %q which is not in config.Codecs", id)
		}
	}

	wantLabels := map[string]string{
		"xhe":         "xHE-AAC (USAC)",
		"he-binaural": "HE-AAC binaural",
		"he-downmix":  "HE-AAC Dolby downmix",
	}
	for id, want := range wantLabels {
		if got := codecLabel(id); got != want {
			t.Errorf("codecLabel(%q) = %q, want %q", id, got, want)
		}
	}

	m := sample(t)
	m.update(priorityMsg{gen: m.read("reading"), priority: []string{"alac"}})
	if m.panel != panelPriority || m.priority == nil {
		t.Fatalf("expected priority panel to open, got panel=%v", m.panel)
	}
	rows := m.priority.rows()
	if len(rows) != len(config.Codecs) {
		t.Fatalf("len(rows) = %d, want %d (%v)", len(rows), len(config.Codecs), rows)
	}
	for _, id := range config.Codecs {
		if !slices.Contains(rows, id) {
			t.Errorf("rows %v missing codec %q", rows, id)
		}
	}
}

func TestPriorityPreservesNewAndUnknownCodecsOnSave(t *testing.T) {
	t.Parallel()

	var saved []string
	var putCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/api/v1/config" {
			putCount.Add(1)
			var payload struct {
				Download struct {
					QualityPriority []string `json:"quality_priority"`
				} `json:"download"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			saved = payload.Download.QualityPriority
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m := newModel(ctx, cancel, Options{Client: c, Target: "test", Version: "2.0.0"})

	serverPriority := []string{"xhe", "he-binaural", "he-downmix", "future-codec-v12", "xhe", "", "  "}
	m.update(priorityMsg{gen: m.read("reading"), priority: serverPriority})

	wantOn := []string{"xhe", "he-binaural", "he-downmix", "future-codec-v12"}
	if !slices.Equal(m.priority.on, wantOn) {
		t.Fatalf("p.on = %v, want %v", m.priority.on, wantOn)
	}

	// Rendering across narrow and wide terminals must not panic and must fit width.
	for _, w := range []int{100, 46, 30} {
		out := m.priorityView(w, 20)
		for i, line := range strings.Split(out, "\n") {
			if lw := lipgloss.Width(line); lw > w {
				t.Errorf("width %d line %d is %d columns: %q", w, i, lw, line)
			}
		}
	}
	plain := stripANSI(m.priorityView(100, 20))
	for _, want := range []string{"xHE-AAC (USAC)", "HE-AAC binaural", "HE-AAC Dolby downmix", "future-codec-v12"} {
		if !strings.Contains(plain, want) {
			t.Errorf("priorityView missing %q:\n%s", want, plain)
		}
	}

	// Toggling an unknown codec off and back on keeps it intact and does not panic.
	m.priority.cursor = 3 // future-codec-v12
	m.priorityKey("space")
	if slices.Contains(m.priority.on, "future-codec-v12") {
		t.Fatalf("expected future-codec-v12 to be turned off, p.on = %v", m.priority.on)
	}
	if m.priority.cursor < 0 || m.priority.cursor >= len(m.priority.rows()) {
		t.Fatalf("cursor out of bounds after turning off unknown codec: %d", m.priority.cursor)
	}
	_ = m.priorityView(80, 20)
	m.priorityKey("space")
	if !slices.Equal(m.priority.on, wantOn) {
		t.Fatalf("after toggling unknown codec back on, p.on = %v, want %v", m.priority.on, wantOn)
	}

	// Saving sends the full active list to PUT /api/v1/config.
	cmd, handled := m.priorityKey("enter")
	if !handled || cmd == nil {
		t.Fatalf("enter should trigger save command, handled=%v cmd=%v", handled, cmd)
	}
	if m.panel != panelNone {
		t.Errorf("panel = %v, want panelNone after save", m.panel)
	}
	_ = cmd()
	if putCount.Load() != 1 {
		t.Fatalf("PUT /api/v1/config count = %d, want 1", putCount.Load())
	}
	if !slices.Equal(saved, wantOn) {
		t.Errorf("saved quality_priority = %v, want %v", saved, wantOn)
	}
}

func TestPriorityBlocksEmptySave(t *testing.T) {
	t.Parallel()

	var putCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/api/v1/config" {
			putCount.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m := newModel(ctx, cancel, Options{Client: c, Target: "test", Version: "2.0.0"})

	m.update(priorityMsg{gen: m.read("reading"), priority: []string{"", "  "}})
	if len(m.priority.on) != 0 {
		t.Fatalf("expected empty p.on, got %v", m.priority.on)
	}

	cmd, handled := m.priorityKey("enter")
	if !handled {
		t.Fatal("enter should be handled")
	}
	if cmd != nil {
		t.Fatal("enter with empty active list must not return a save command")
	}
	if m.panel != panelPriority || m.priority == nil {
		t.Fatalf("panel should remain open when save is blocked, panel=%v", m.panel)
	}
	if !m.priority.last {
		t.Error("p.last should be true when empty save is blocked")
	}
	if out := stripANSI(m.priorityView(80, 12)); !strings.Contains(out, "keep one on") {
		t.Errorf("priorityView should show 'keep one on' hint:\n%s", out)
	}
	if putCount.Load() != 0 {
		t.Errorf("PUT /api/v1/config count = %d, want 0", putCount.Load())
	}
}
