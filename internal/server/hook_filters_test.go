package server

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"amdl/internal/hooks"
)

// Exercise both storage paths. Import moves webhooks to SQLite and leaves
// commands in YAML. Editing an unrelated field must preserve both filters
// after restart, even if the editor no longer offers them for new hooks.
func TestLegacyHookFiltersSurviveBootstrapEditAndRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	opts := Options{DatabasePath: filepath.Join(dir, "amdl.db"), HooksPath: filepath.Join(dir, "hooks.yaml")}
	const config = `enabled: true
entries:
  - name: tag
    type: exec
    command: "true"
    events: [job_finished]
    job_types: [artist]
  - name: notify
    type: webhook
    url: "https://example.com/notify"
    events: [job_finished]
    job_types: [album, song, artist]
`
	if err := os.WriteFile(opts.HooksPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	boot, err := bootstrapState(t.Context(), opts, discardBootLogger())
	if err != nil {
		t.Fatal(err)
	}
	d := hooks.NewDispatcher(boot.hooksCfg, nil, discardBootLogger())
	ed := hooks.NewEditor(dbHooksStore{s: boot.store}, boot.execHooks, d)
	events := []string{"job_failed"}
	_, editErr := ed.PutWebhook("notify", hooks.WebhookPatch{Events: &events})
	if err := boot.store.Close(); err != nil {
		t.Fatal(err)
	}
	if editErr != nil {
		t.Fatal(editErr)
	}
	again, err := bootstrapState(t.Context(), opts, discardBootLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer again.store.Close()
	entries := again.hooksCfg.Entries
	if len(entries) != 2 || entries[0].Name != "tag" || !slices.Equal(entries[0].JobTypes, []string{"artist"}) ||
		entries[1].Name != "notify" || !slices.Equal(entries[1].Events, events) || !slices.Equal(entries[1].JobTypes, []string{"album", "song", "artist"}) {
		t.Fatalf("lost filters after restart: %+v", entries)
	}
}
