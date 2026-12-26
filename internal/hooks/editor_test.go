package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

type memHookStore struct {
	mu         sync.Mutex
	enabled    bool
	enabledSet bool
	rows       []StoredWebhook
	nextPos    int
}

func newMemHookStore(enabled bool, entries []Entry) *memHookStore {
	s := &memHookStore{enabled: enabled, enabledSet: true}
	for _, e := range entries {
		if e.Type != typeWebhook {
			continue
		}
		raw, _ := EncodeEntry(e)
		s.nextPos++
		s.rows = append(s.rows, StoredWebhook{Name: e.Name, Position: s.nextPos, EntryJSON: raw})
	}
	return s
}

func (s *memHookStore) LoadHooksState(_ context.Context) (bool, bool, []StoredWebhook, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]StoredWebhook, len(s.rows))
	for i, r := range s.rows {
		cp[i] = StoredWebhook{Name: r.Name, Position: r.Position, EntryJSON: append(json.RawMessage(nil), r.EntryJSON...)}
	}
	return s.enabled, s.enabledSet, cp, nil
}

func (s *memHookStore) SetHooksEnabled(_ context.Context, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = enabled
	s.enabledSet = true
	return nil
}

func (s *memHookStore) UpsertWebhookHook(_ context.Context, name string, entryJSON []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.rows {
		if s.rows[i].Name == name {
			s.rows[i].EntryJSON = append(json.RawMessage(nil), entryJSON...)
			return nil
		}
	}
	s.nextPos++
	s.rows = append(s.rows, StoredWebhook{Name: name, Position: s.nextPos, EntryJSON: append(json.RawMessage(nil), entryJSON...)})
	return nil
}

func (s *memHookStore) DeleteWebhookHook(_ context.Context, name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := slices.IndexFunc(s.rows, func(r StoredWebhook) bool { return r.Name == name })
	if idx < 0 {
		return false, nil
	}
	s.rows = slices.Delete(s.rows, idx, idx+1)
	return true, nil
}

func newTestEditor(t *testing.T, enabled bool, execEntries, webhooks []Entry) (*Editor, *Dispatcher, *memHookStore) {
	t.Helper()
	st := newMemHookStore(enabled, webhooks)
	cfg, _ := MergeConfig(enabled, execEntries, webhooks)
	d := NewDispatcher(cfg, nil, discardLogger())
	return NewEditor(st, execEntries, d), d, st
}

func TestEditorWritesWebhooksAndLeavesCommandsAlone(t *testing.T) {
	t.Parallel()
	execEntry := Entry{
		Name: "tag", Type: typeExec, Events: []string{"job_finished"},
		Command: "/opt/tag.sh --all", Workdir: "/opt",
	}
	plexEntry := Entry{
		Name: "plex", Type: typeWebhook, Events: []string{"job_finished"},
		URL: "http://plex.local:32400/library/sections/all/refresh", Method: "GET",
		Headers: map[string]string{"X-Plex-Token": "secret"},
	}
	ed, d, st := newTestEditor(t, true, []Entry{execEntry}, []Entry{plexEntry})

	url := "https://ntfy.sh/amdl-topic"
	events := []string{"job_finished", "job_failed"}
	if _, err := ed.PutWebhook("notify", WebhookPatch{URL: &url, Events: &events}); err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := ed.PutWebhook("plex", WebhookPatch{Enabled: &off}); err != nil {
		t.Fatal(err)
	}

	_, _, rows, err := st.LoadHooksState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("stored webhook count = %d, want 2 (exec must never enter store)", len(rows))
	}
	plexAfter, err := DecodeEntry(rows[0].EntryJSON)
	if err != nil {
		t.Fatal(err)
	}
	if plexAfter.IsEnabled() || plexAfter.URL != plexEntry.URL || plexAfter.Headers["X-Plex-Token"] != "secret" || plexAfter.Method != "GET" {
		t.Errorf("plex after patch: %+v", plexAfter)
	}
	notifyAfter, err := DecodeEntry(rows[1].EntryJSON)
	if err != nil {
		t.Fatal(err)
	}
	if notifyAfter.Name != "notify" || notifyAfter.URL != url {
		t.Errorf("notify after put: %+v", notifyAfter)
	}

	// Dispatcher holds exec first, then persisted webhooks.
	got := d.List()
	if len(got.Entries) != 3 || got.Entries[0].Name != "tag" || got.Entries[0].Type != typeExec || got.Entries[1].Enabled {
		t.Errorf("dispatcher listing after writes: %+v", got)
	}

	if err := ed.Delete("notify"); err != nil {
		t.Fatal(err)
	}
	if got := d.List(); len(got.Entries) != 2 {
		t.Errorf("dispatcher listing after delete: %+v", got)
	}
}

func TestEditorRefusesCommandHooks(t *testing.T) {
	t.Parallel()
	execEntry := Entry{Name: "tag", Type: typeExec, Events: []string{"job_finished"}, Command: "/opt/tag.sh"}
	ed, d, st := newTestEditor(t, true, []Entry{execEntry}, nil)

	url := "https://example.com/x"
	if _, err := ed.PutWebhook("tag", WebhookPatch{URL: &url}); !errors.Is(err, ErrReadOnly) {
		t.Errorf("put on command hook: %v, want ErrReadOnly", err)
	}
	if err := ed.Delete("tag"); !errors.Is(err, ErrReadOnly) {
		t.Errorf("delete of command hook: %v, want ErrReadOnly", err)
	}
	if err := ed.Test(context.Background(), "tag"); !errors.Is(err, ErrReadOnly) {
		t.Errorf("test of command hook: %v, want ErrReadOnly", err)
	}
	if err := ed.Delete("nobody"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete of missing hook: %v, want ErrNotFound", err)
	}
	if _, _, rows, _ := st.LoadHooksState(context.Background()); len(rows) != 0 || len(d.List().Entries) != 1 {
		t.Errorf("refused writes mutated store or dispatcher")
	}
}

func TestEditorRejectsInvalidWritesWithoutMutation(t *testing.T) {
	t.Parallel()
	plexEntry := Entry{
		Name: "plex", Type: typeWebhook, Events: []string{"job_finished"},
		URL: "http://plex.local:32400/refresh", Method: "GET",
	}
	ed, d, st := newTestEditor(t, true, nil, []Entry{plexEntry})

	bad := "ftp://example.com"
	events := []string{"job_finished"}
	_, err := ed.PutWebhook("bad", WebhookPatch{URL: &bad, Events: &events})
	var invalid *InvalidError
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "http or https") {
		t.Errorf("bad url: %v, want InvalidError naming scheme", err)
	}
	get, body := "GET", "{}"
	if _, err := ed.PutWebhook("plex", WebhookPatch{Method: &get, Body: &body}); !errors.As(err, &invalid) {
		t.Errorf("GET with body: %v, want InvalidError", err)
	}
	if _, _, rows, _ := st.LoadHooksState(context.Background()); len(rows) != 1 || len(d.List().Entries) != 1 {
		t.Errorf("refused write changed store or dispatcher")
	}
}

func TestEditorWorksWithEmptyStoreNoHooksFile(t *testing.T) {
	t.Parallel()
	ed, d, st := newTestEditor(t, false, nil, nil)
	if _, err := ed.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	url := "http://jellyfin.local:8096/Library/Refresh"
	events := []string{"job_finished"}
	if _, err := ed.PutWebhook("jellyfin", WebhookPatch{URL: &url, Events: &events}); err != nil {
		t.Fatal(err)
	}
	got := d.List()
	if !got.Enabled || len(got.Entries) != 1 || got.Entries[0].Origin != "http://jellyfin.local:8096" {
		t.Errorf("listing after writes: %+v", got)
	}
	enabled, _, rows, err := st.LoadHooksState(context.Background())
	if err != nil || !enabled || len(rows) != 1 {
		t.Errorf("store after writes: enabled=%v rows=%d err=%v", enabled, len(rows), err)
	}
}

func TestMergeConfigExecWinsOnNameCollision(t *testing.T) {
	t.Parallel()
	execEntries := []Entry{{Name: "dup", Type: typeExec, Events: []string{"job_finished"}, Command: "/bin/true"}}
	webhooks := []Entry{
		{Name: "dup", Type: typeWebhook, Events: []string{"job_finished"}, URL: "https://example.com"},
		{Name: "ok", Type: typeWebhook, Events: []string{"job_finished"}, URL: "https://example.com/ok"},
	}
	merged, collisions := MergeConfig(true, execEntries, webhooks)
	if !reflect.DeepEqual(collisions, []string{"dup"}) {
		t.Fatalf("collisions = %v, want [dup]", collisions)
	}
	if len(merged.Entries) != 2 || merged.Entries[0].Type != typeExec || merged.Entries[1].Name != "ok" {
		t.Fatalf("merged entries = %+v", merged.Entries)
	}
}

func TestWebhookSendsItsMethodAndBody(t *testing.T) {
	t.Parallel()
	type seen struct{ method, contentType, body, token string }
	got := make(chan seen, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got <- seen{r.Method, r.Header.Get("Content-Type"), string(raw), r.Header.Get("X-Plex-Token")}
	}))
	defer server.Close()

	cases := []struct {
		name  string
		entry Entry
		want  seen
	}{
		{"a GET carries no body", Entry{Method: "GET", Headers: map[string]string{"X-Plex-Token": "t"}},
			seen{method: "GET", token: "t"}},
		{"a template writes a JSON body", Entry{Body: `{"chat_id": {{json "42"}}, "text": {{json (printf "%s: %v saved" (or .job.title .job.input) .job.completed_items)}}}`},
			seen{method: "POST", contentType: "application/json", body: `{"chat_id": "42", "text": "Test from amdl: 1 saved"}`}},
		{"a header names another type", Entry{Method: "PUT", Body: "{{.job.title}} done", Headers: map[string]string{"Content-Type": "text/plain"}},
			seen{method: "PUT", contentType: "text/plain", body: "Test from amdl done"}},
	}
	for _, c := range cases {
		c.entry.URL, c.entry.Type, c.entry.Events = server.URL, typeWebhook, []string{"job_finished"}
		if err := (&webhookRunner{client: server.Client()}).Run(context.Background(), c.entry, samplePayload(c.entry)); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if s := <-got; s != c.want {
			t.Errorf("%s: sent %+v, want %+v", c.name, s, c.want)
		}
	}

	queued := Entry{Events: []string{"job_queued"}}
	body, err := renderBody(`{{or .job.title .job.input}}`, samplePayload(queued))
	if err != nil || string(body) != "https://music.apple.com/" {
		t.Errorf("queued body = %q, %v", body, err)
	}
}

func TestEditorTestSendsTheWebhookOnce(t *testing.T) {
	t.Parallel()
	calls := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- r.Method
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	ed, _, _ := newTestEditor(t, false, nil, []Entry{{
		Name: "n", Type: typeWebhook, Events: []string{"job_failed"},
		URL: server.URL, MaxAttempts: 3,
	}})
	err := ed.Test(context.Background(), "n")
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("test against a 401: %v", err)
	}
	if len(calls) != 1 {
		t.Errorf("the test sent %d requests, want 1 whatever max_attempts says", len(calls))
	}
}

func TestNavidromeWebhookChecksSubsonicEnvelope(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		body    string
		wantErr string
	}{
		{"ok scan", `{"subsonic-response":{"status":"ok","version":"1.16.1","scanStatus":{"scanning":true,"count":42}}}`, ""},
		{"wrong password on HTTP 200", `{"subsonic-response":{"status":"failed","version":"1.16.1","error":{"code":40,"message":"Wrong username or password"}}}`, "subsonic error 40: Wrong username or password"},
		{"non-admin user on HTTP 200", `{"subsonic-response":{"status":"failed","version":"1.16.1","error":{"code":50,"message":"User is not authorized for the given operation"}}}`, "subsonic error 50: User is not authorized"},
		{"failed without error object", `{"subsonic-response":{"status":"failed"}}`, `subsonic status "failed"`},
		{"non-subsonic HTML 200", `<html><body>Login</body></html>`, "not a Subsonic JSON reply"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, c.body)
			}))
			defer server.Close()
			entry := Entry{Name: "navidrome", Type: typeWebhook, Preset: "navidrome", Method: "GET", URL: server.URL, Events: []string{"job_finished"}}
			err := (&webhookRunner{client: server.Client()}).Run(context.Background(), entry, samplePayload(entry))
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("Run() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("Run() error = %v, want substring %q", err, c.wantErr)
			}
		})
	}
}

func TestWebhookTransportErrorsRedactURLCredentials(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := server.URL
	server.Close()

	entry := Entry{
		Name:   "navidrome",
		Type:   typeWebhook,
		Preset: "navidrome",
		Method: "GET",
		URL:    closedURL + "/rest/startScan?u=admin&t=deadbeef&s=saltsalt&v=1.16.1&c=amdl&f=json",
		Events: []string{"job_finished"},
	}
	err := (&webhookRunner{client: server.Client()}).Run(context.Background(), entry, samplePayload(entry))
	if err == nil {
		t.Fatal("Run() error = nil against closed server, want transport error")
	}
	msg := err.Error()
	for _, secret := range []string{"deadbeef", "saltsalt", "admin", "/rest/startScan"} {
		if strings.Contains(msg, secret) {
			t.Errorf("transport error leaked %q: %s", secret, msg)
		}
	}
	if !strings.Contains(msg, closedURL) {
		t.Errorf("transport error dropped origin %q: %s", closedURL, msg)
	}
}

func TestEditorPutWebhookCreateOnlyRejectsExistingAtomically(t *testing.T) {
	t.Parallel()
	ed, _, st := newTestEditor(t, true, nil, nil)

	urlA := "https://a.example/hook"
	urlB := "https://b.example/hook"
	events := []string{"job_finished"}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, target := range []string{urlA, urlB} {
		wg.Add(1)
		go func(idx int, u string) {
			defer wg.Done()
			<-start
			_, errs[idx] = ed.PutWebhook("alerts", WebhookPatch{
				CreateOnly: true,
				Events:     &events,
				URL:        &u,
			})
		}(i, target)
	}
	close(start)
	wg.Wait()

	var okCount, existsCount int
	for _, err := range errs {
		switch {
		case err == nil:
			okCount++
		case errors.Is(err, ErrAlreadyExists):
			existsCount++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if okCount != 1 || existsCount != 1 {
		t.Fatalf("concurrent CreateOnly results = (ok=%d, exists=%d), want (1, 1); errs=%v", okCount, existsCount, errs)
	}

	// Normal upsert (CreateOnly: false) still updates existing webhook.
	urlC := "https://c.example/hook"
	if _, err := ed.PutWebhook("alerts", WebhookPatch{URL: &urlC}); err != nil {
		t.Fatalf("normal overwrite PutWebhook failed: %v", err)
	}
	_, _, rows, err := st.LoadHooksState(context.Background())
	if err != nil || len(rows) != 1 || !strings.Contains(string(rows[0].EntryJSON), urlC) {
		t.Fatalf("stored hook after overwrite = %+v (err=%v), want %q", rows, err, urlC)
	}
}

func TestEditorPutWebhookIfMatchDetectsSecretAndRevisionConflict(t *testing.T) {
	t.Parallel()
	ed, d, st := newTestEditor(t, true, nil, nil)

	events := []string{"job_finished"}
	urlA := "https://ntfy.example/topic-a"
	created, err := ed.PutWebhook("alerts", WebhookPatch{
		CreateOnly: true,
		Events:     &events,
		URL:        &urlA,
	})
	if err != nil {
		t.Fatalf("create webhook: %v", err)
	}
	if created.Revision == "" {
		t.Fatal("created ListedEntry missing Revision")
	}

	// Client B adds a signing secret without changing URL/events.
	secretB := "super-secret-signing-key"
	updated, err := ed.PutWebhook("alerts", WebhookPatch{
		ExpectedRevision: created.Revision,
		Secret:           &secretB,
	})
	if err != nil {
		t.Fatalf("add secret with matching revision: %v", err)
	}
	if updated.Revision == "" || updated.Revision == created.Revision {
		t.Fatalf("adding secret did not advance Revision: before=%q after=%q", created.Revision, updated.Revision)
	}
	if strings.Contains(updated.Revision, secretB) {
		t.Fatalf("Revision leaked plaintext secret: %q", updated.Revision)
	}

	// Client A tries to Replace with stale revision (from before B added secret) -> ErrConflict.
	emptySecret := ""
	urlReplace := "https://ntfy.example/topic-replace"
	if _, err := ed.PutWebhook("alerts", WebhookPatch{
		ExpectedRevision: created.Revision,
		URL:              &urlReplace,
		Secret:           &emptySecret,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale ExpectedRevision error = %v, want ErrConflict", err)
	}

	// Secret must remain intact in persisted state and live dispatcher listing.
	_, _, rows, err := st.LoadHooksState(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatalf("LoadHooksState = %+v (err=%v)", rows, err)
	}
	stored, err := DecodeEntry(rows[0].EntryJSON)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Secret != secretB || stored.URL != urlA {
		t.Fatalf("conflicted PutWebhook corrupted stored hook: url=%q secret=%q", stored.URL, stored.Secret)
	}
	if got := d.List(); len(got.Entries) != 1 || !got.Entries[0].HasSecret || got.Entries[0].Revision != updated.Revision {
		t.Fatalf("dispatcher listing = %+v, want HasSecret=true rev=%q", got.Entries, updated.Revision)
	}

	// After deletion, PutWebhook with ExpectedRevision returns ErrNotFound (never resurrects).
	if err := ed.Delete("alerts"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := ed.PutWebhook("alerts", WebhookPatch{
		ExpectedRevision: updated.Revision,
		URL:              &urlReplace,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ExpectedRevision on deleted hook error = %v, want ErrNotFound", err)
	}
}
