package hooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type memHooksStore struct {
	enabled  bool
	webhooks []StoredWebhook
}

func (m *memHooksStore) LoadHooksState(context.Context) (bool, bool, []StoredWebhook, error) {
	out := make([]StoredWebhook, len(m.webhooks))
	copy(out, m.webhooks)
	return m.enabled, true, out, nil
}

func (m *memHooksStore) SetHooksEnabled(_ context.Context, on bool) error {
	m.enabled = on
	return nil
}

func (m *memHooksStore) UpsertWebhookHook(_ context.Context, name string, entryJSON []byte) error {
	cp := append([]byte(nil), entryJSON...)
	for i := range m.webhooks {
		if m.webhooks[i].Name == name {
			m.webhooks[i].EntryJSON = cp
			return nil
		}
	}
	m.webhooks = append(m.webhooks, StoredWebhook{Name: name, Position: len(m.webhooks), EntryJSON: cp})
	return nil
}

func (m *memHooksStore) DeleteWebhookHook(_ context.Context, name string) (bool, error) {
	for i := range m.webhooks {
		if m.webhooks[i].Name == name {
			m.webhooks = append(m.webhooks[:i], m.webhooks[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func TestEditorReplaySendsPayloadOnceAndRefusesExec(t *testing.T) {
	t.Parallel()

	var gotBody []byte
	var gotEventHeader, gotSig string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotEventHeader = r.Header.Get("X-AMDL-Event")
		gotSig = r.Header.Get(SignatureHeader)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store := &memHooksStore{enabled: false}
	execEntries := []Entry{{Name: "local-tag", Type: "exec", Events: []string{"job_finished"}, Command: "echo hi"}}
	cfg, _ := MergeConfig(false, execEntries, nil)
	d := NewDispatcher(cfg, nil, nil)
	ed := NewEditor(store, execEntries, d)

	disabled := false
	url := srv.URL
	secret := "whsec_replay_test"
	events := []string{"job_finished"}
	headers := map[string]string{"X-AMDL-Event": "{{.event}}"}
	if _, err := ed.PutWebhook("signed", WebhookPatch{
		Enabled: &disabled,
		Events:  &events,
		URL:     &url,
		Headers: &headers,
		Secret:  &secret,
	}); err != nil {
		t.Fatalf("PutWebhook: %v", err)
	}

	payload := Payload{
		Event:      "job_finished",
		Timestamp:  "2026-12-18T12:00:00Z",
		Job:        JobPayload{ID: "job_42", Input: "https://music.apple.com/us/album/1", Type: "album", Status: "completed", Title: "Replayed Album", CompletedItems: 1, TotalItems: 1},
		OutputDirs: []string{"/music/Artist/Replayed Album"},
		Items:      []ItemPayload{{ID: "i1", AdamID: "1001", ISRC: "USRC17607839", DiscNumber: 1, TrackNumber: 2, Status: "completed"}},
	}

	// Replay succeeds even when both the hook and global master switch are disabled.
	if err := ed.Replay(context.Background(), "signed", payload); err != nil {
		t.Fatalf("Replay webhook: %v", err)
	}
	if gotEventHeader != "job_finished" {
		t.Fatalf("X-AMDL-Event = %q, want job_finished", gotEventHeader)
	}
	var decoded Payload
	if err := json.Unmarshal(gotBody, &decoded); err != nil {
		t.Fatalf("decode sent payload: %v", err)
	}
	if decoded.Job.ID != "job_42" || len(decoded.Items) != 1 || decoded.Items[0].ISRC != "USRC17607839" {
		t.Fatalf("replayed payload mismatch: %+v", decoded)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(gotBody)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig != wantSig {
		t.Fatalf("signature = %q, want %q", gotSig, wantSig)
	}

	// Replay MUST refuse exec hooks with ErrReadOnly.
	if err := ed.Replay(context.Background(), "local-tag", payload); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Replay exec err = %v, want ErrReadOnly", err)
	}
	// Missing hook returns ErrNotFound.
	if err := ed.Replay(context.Background(), "missing", payload); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Replay missing err = %v, want ErrNotFound", err)
	}
}

func TestEditorReloadExecAtomicAndPreservesPreviousOnError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hooksFile := filepath.Join(dir, "hooks.yaml")
	initialYAML := `
enabled: true
entries:
  - name: tag-v1
    type: exec
    events: [job_finished]
    command: "echo v1"
`
	if err := os.WriteFile(hooksFile, []byte(initialYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	initialExec, err := ReloadExecFile(hooksFile)
	if err != nil {
		t.Fatalf("initial ReloadExecFile: %v", err)
	}
	store := &memHooksStore{enabled: true}
	cfg, _ := MergeConfig(true, initialExec, nil)
	d := NewDispatcher(cfg, nil, nil)
	ed := NewEditor(store, initialExec, d)
	ed.SetHooksPath(hooksFile)

	// Add a SQLite webhook to verify webhooks survive reload and collision checks work.
	url := "https://example.com/hook"
	events := []string{"job_finished"}
	if _, err := ed.PutWebhook("notify", WebhookPatch{Events: &events, URL: &url}); err != nil {
		t.Fatalf("PutWebhook: %v", err)
	}

	// 1. Valid reload replaces exec entries atomically and ignores file webhooks.
	updatedYAML := `
entries:
  - name: tag-v2
    type: exec
    events: [job_finished]
    command: "echo v2"
  - name: ignored-file-webhook
    type: webhook
    events: [job_finished]
    url: "https://ignored.example/hook"
`
	if err := os.WriteFile(hooksFile, []byte(updatedYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	listing, err := ed.ReloadExec(context.Background())
	if err != nil {
		t.Fatalf("valid ReloadExec: %v", err)
	}
	if len(listing.Entries) != 2 || listing.Entries[0].Name != "tag-v2" || listing.Entries[1].Name != "notify" {
		t.Fatalf("listing after valid reload = %+v, want [tag-v2, notify]", listing.Entries)
	}

	// 2. Name collision with existing SQLite webhook fails with InvalidError and keeps tag-v2 active.
	collisionYAML := `
entries:
  - name: notify
    type: exec
    events: [job_finished]
    command: "echo collide"
`
	if err := os.WriteFile(hooksFile, []byte(collisionYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	var invalidErr *InvalidError
	if _, err := ed.ReloadExec(context.Background()); !errors.As(err, &invalidErr) {
		t.Fatalf("collision ReloadExec err = %v, want *InvalidError", err)
	}
	afterCollision := d.List()
	if len(afterCollision.Entries) != 2 || afterCollision.Entries[0].Name != "tag-v2" {
		t.Fatalf("dispatcher mutated on collision: %+v", afterCollision.Entries)
	}

	// 3. Malformed YAML fails with FileError and preserves tag-v2.
	if err := os.WriteFile(hooksFile, []byte("entries: [broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	var fileErr *FileError
	if _, err := ed.ReloadExec(context.Background()); !errors.As(err, &fileErr) {
		t.Fatalf("syntax ReloadExec err = %v, want *FileError", err)
	}
	if d.List().Entries[0].Name != "tag-v2" {
		t.Fatalf("dispatcher mutated on syntax error: %+v", d.List().Entries)
	}

	// 4. Missing file fails with FileError and preserves tag-v2.
	if err := os.Remove(hooksFile); err != nil {
		t.Fatal(err)
	}
	if _, err := ed.ReloadExec(context.Background()); !errors.As(err, &fileErr) {
		t.Fatalf("missing file ReloadExec err = %v, want *FileError", err)
	}
	if d.List().Entries[0].Name != "tag-v2" {
		t.Fatalf("dispatcher mutated on missing file: %+v", d.List().Entries)
	}
}

func TestReloadExecFilePreservesDiagnosticsAndChecksExecutable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// 1. Unknown YAML field preserves line number and unknown field name without leaking values.
	unknownPath := filepath.Join(dir, "unknown.yaml")
	if err := os.WriteFile(unknownPath, []byte("entries:\n  - name: tagger\n    type: exec\n    events: [job_finished]\n    command: \"echo ok\"\n    bogus_key: \"super-secret-value\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ReloadExecFile(unknownPath)
	var fileErr *FileError
	if !errors.As(err, &fileErr) {
		t.Fatalf("unknown field err = %v, want *FileError", err)
	}
	if !strings.Contains(fileErr.Error(), "bogus_key") || !strings.Contains(fileErr.Error(), "line 6") {
		t.Fatalf("unknown field error lost location/field name: %q", fileErr.Error())
	}
	if strings.Contains(fileErr.Error(), "super-secret-value") {
		t.Fatalf("unknown field error leaked secret value: %q", fileErr.Error())
	}
	if fileErr.Raw == nil {
		t.Fatal("FileError.Raw is nil, want underlying parse error for server logging")
	}

	// 2. YAML syntax error preserves line info.
	syntaxPath := filepath.Join(dir, "syntax.yaml")
	if err := os.WriteFile(syntaxPath, []byte("entries:\n  - name: [broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = ReloadExecFile(syntaxPath)
	if !errors.As(err, &fileErr) || !strings.Contains(fileErr.Error(), "line ") {
		t.Fatalf("syntax error = %v, want *FileError preserving line number", err)
	}

	// 3. Enabled exec hook referencing nonexistent binary is rejected with a clear message.
	missingBinPath := filepath.Join(dir, "missing-bin.yaml")
	if err := os.WriteFile(missingBinPath, []byte("entries:\n  - name: broken-exec\n    type: exec\n    events: [job_finished]\n    command: \"amdl-nonexistent-binary-99999 --token secret123\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = ReloadExecFile(missingBinPath)
	if !errors.As(err, &fileErr) || !strings.Contains(fileErr.Error(), "not found") || !strings.Contains(fileErr.Error(), "broken-exec") {
		t.Fatalf("missing binary err = %v, want *FileError mentioning not found and hook name", err)
	}
	if strings.Contains(fileErr.Error(), "secret123") {
		t.Fatalf("missing binary error leaked command args: %q", fileErr.Error())
	}

	// 4. Disabled exec hook referencing nonexistent binary is still allowed.
	disabledBinPath := filepath.Join(dir, "disabled-bin.yaml")
	if err := os.WriteFile(disabledBinPath, []byte("entries:\n  - name: disabled-exec\n    enabled: false\n    type: exec\n    events: [job_finished]\n    command: \"amdl-nonexistent-binary-99999\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := ReloadExecFile(disabledBinPath)
	if err != nil || len(entries) != 1 {
		t.Fatalf("disabled exec with missing binary = (%+v, %v), want allowed", entries, err)
	}
}
