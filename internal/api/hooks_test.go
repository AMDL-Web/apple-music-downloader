package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"amdl/internal/client"
	"amdl/internal/db"
	"amdl/internal/hookpreset"
	"amdl/internal/hooks"
)

type testDBHooksStore struct {
	s *db.Store
}

func (a testDBHooksStore) LoadHooksState(ctx context.Context) (bool, bool, []hooks.StoredWebhook, error) {
	enabled, set, rows, err := a.s.LoadHooksState(ctx)
	if err != nil {
		return false, false, nil, err
	}
	out := make([]hooks.StoredWebhook, len(rows))
	for i, r := range rows {
		out[i] = hooks.StoredWebhook{Name: r.Name, Position: r.Position, EntryJSON: r.EntryJSON}
	}
	return enabled, set, out, nil
}

func (a testDBHooksStore) SetHooksEnabled(ctx context.Context, enabled bool) error {
	return a.s.SetHooksEnabled(ctx, enabled)
}

func (a testDBHooksStore) UpsertWebhookHook(ctx context.Context, name string, entryJSON []byte) error {
	return a.s.UpsertWebhookHook(ctx, name, entryJSON)
}

func (a testDBHooksStore) DeleteWebhookHook(ctx context.Context, name string) (bool, error) {
	return a.s.DeleteWebhookHook(ctx, name)
}

var testExecHook = hooks.Entry{
	Name:    "cleanup",
	Type:    "exec",
	Events:  []string{"job_failed"},
	Command: "secret-command --token abc",
}

// hooksServer is a Server whose hook routes persist webhooks in SQLite
// (amdl.db) while keeping testExecHook read-only.
func hooksServer(t *testing.T) (http.Handler, *db.Store) {
	t.Helper()
	deps := fillDeps(t, Deps{})
	execEntries := []hooks.Entry{testExecHook}
	cfg, _ := hooks.MergeConfig(false, execEntries, nil)
	d := hooks.NewDispatcher(cfg, nil, quietLogger)
	deps.Hooks = hooks.NewEditor(testDBHooksStore{s: deps.Store}, execEntries, d)
	deps.Manager.SetHooks(d)
	return newServer(t, deps).Routes(), deps.Store
}

// GET /hooks lists the dispatcher's entries without their secrets: no
// address, header values, command or working directory.
func TestHooksListingHidesSecrets(t *testing.T) {
	t.Parallel()
	t.Run("configured entries", func(t *testing.T) {
		disabled := false
		notifyEntry := hooks.Entry{
			Name: "notify", Type: "webhook", Events: []string{"job_finished"},
			URL: "https://secret.example/token", Headers: map[string]string{"Authorization": "Bearer secret"},
		}
		deps := fillDeps(t, Deps{})
		deps.Manager.SetHooks(hooks.NewDispatcher(hooks.Config{Enabled: true, Entries: []hooks.Entry{
			notifyEntry,
			{
				Name: "cleanup", Enabled: &disabled, Type: "exec", Events: []string{"job_failed"}, JobTypes: []string{"album"},
				Command: "secret-command --token abc", Workdir: "/secret/workdir",
			},
		}}, nil, quietLogger))

		recorder := requestJSON(t, newServer(t, deps).Routes(), http.MethodGet, "/api/v1/hooks", "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
		var got hooks.Listing
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		want := hooks.Listing{Enabled: true, Entries: []hooks.ListedEntry{
			{Name: "notify", Enabled: true, Type: "webhook", Events: []string{"job_finished"}, JobTypes: []string{},
				Method: "POST", Origin: "https://secret.example", HeaderNames: []string{"Authorization"}, MaxAttempts: 1, Revision: hooks.EntryRevision(notifyEntry)},
			{Name: "cleanup", Enabled: false, Type: "exec", Events: []string{"job_failed"}, JobTypes: []string{"album"}},
		}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("response = %+v, want %+v", got, want)
		}
		body := recorder.Body.String()
		for _, forbidden := range []string{
			"https://secret.example/token", "Bearer secret", "secret-command --token abc", "/secret/workdir",
		} {
			if strings.Contains(body, forbidden) {
				t.Errorf("response exposes forbidden hook configuration %q: %s", forbidden, body)
			}
		}
	})

	t.Run("missing configuration", func(t *testing.T) {
		recorder := requestJSON(t, newServer(t, Deps{}).Routes(), http.MethodGet, "/api/v1/hooks", "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
		if got := strings.TrimSpace(recorder.Body.String()); got != `{"enabled":false,"entries":[]}` {
			t.Fatalf("body = %s, want disabled hooks with an empty array", got)
		}
	})
}

func TestHookWritesChangeOnlyWebhooks(t *testing.T) {
	t.Parallel()
	routes, store := hooksServer(t)

	recorder := requestJSON(t, routes, http.MethodPut, "/api/v1/hooks/notify",
		`{"events":["job_finished"],"url":"https://ntfy.sh/amdl-topic","headers":{"Title":"AMDL"},"body":"{{.job.title}}"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("create: status %d, body %s", recorder.Code, recorder.Body.String())
	}
	var entry hooks.ListedEntry
	if err := json.Unmarshal(recorder.Body.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	if entry.Origin != "https://ntfy.sh" || entry.Method != "POST" || !entry.Enabled || strings.Contains(recorder.Body.String(), "amdl-topic") {
		t.Errorf("created entry %s", recorder.Body.String())
	}

	// An omitted field keeps its value: switching the hook off keeps the
	// address, its headers and its body.
	if recorder := requestJSON(t, routes, http.MethodPut, "/api/v1/hooks/notify", `{"enabled":false}`); recorder.Code != http.StatusOK {
		t.Fatalf("patch: status %d, body %s", recorder.Code, recorder.Body.String())
	}
	_, _, rows, err := store.LoadHooksState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("stored webhook count = %d, want 1 (exec must not be in SQLite)", len(rows))
	}
	n, err := hooks.DecodeEntry(rows[0].EntryJSON)
	if err != nil {
		t.Fatal(err)
	}
	if n.IsEnabled() || n.URL != "https://ntfy.sh/amdl-topic" || n.Headers["Title"] != "AMDL" || n.Body != "{{.job.title}}" {
		t.Errorf("notify after the patch: %+v", n)
	}

	recorder = requestJSON(t, routes, http.MethodPut, "/api/v1/hooks", `{"enabled":true}`)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"enabled":true`) {
		t.Fatalf("switch: status %d, body %s", recorder.Code, recorder.Body.String())
	}
	listing := requestJSON(t, routes, http.MethodGet, "/api/v1/hooks", "").Body.String()
	if !strings.Contains(listing, `"enabled":true,"entries"`) || !strings.Contains(listing, `"origin":"https://ntfy.sh"`) {
		t.Errorf("GET /hooks after the writes: %s", listing)
	}

	if recorder := requestJSON(t, routes, http.MethodDelete, "/api/v1/hooks/notify", ""); recorder.Code != http.StatusOK {
		t.Fatalf("delete: status %d, body %s", recorder.Code, recorder.Body.String())
	}
	assertErrorCode(t, requestJSON(t, routes, http.MethodDelete, "/api/v1/hooks/notify", ""), http.StatusNotFound, CodeHookNotFound)
}

func TestHookWritesRefuseCommandsAndBadEntries(t *testing.T) {
	t.Parallel()
	routes, store := hooksServer(t)
	for _, c := range []struct {
		method, path, body string
		status             int
		code               ErrorCode
	}{
		{http.MethodPut, "/api/v1/hooks/cleanup", `{"enabled":true}`, http.StatusConflict, CodeHookReadOnly},
		{http.MethodDelete, "/api/v1/hooks/cleanup", "", http.StatusConflict, CodeHookReadOnly},
		{http.MethodPost, "/api/v1/hooks/cleanup/test", "", http.StatusConflict, CodeHookReadOnly},
		{http.MethodPut, "/api/v1/hooks/run", `{"type":"exec","events":["job_finished"]}`, http.StatusBadRequest, CodeInvalidRequest},
		{http.MethodPut, "/api/v1/hooks/run", `{"command":"rm -rf /","events":["job_finished"]}`, http.StatusBadRequest, CodeInvalidRequest},
		{http.MethodPut, "/api/v1/hooks/notify", `{"events":["job_finished"],"url":"file:///etc/passwd"}`, http.StatusUnprocessableEntity, CodeInvalidHook},
		{http.MethodPut, "/api/v1/hooks/notify", `{"url":"https://example.com"}`, http.StatusUnprocessableEntity, CodeInvalidHook},
		{http.MethodPut, "/api/v1/hooks", `{}`, http.StatusBadRequest, CodeInvalidRequest},
		{http.MethodPost, "/api/v1/hooks/nobody/test", "", http.StatusNotFound, CodeHookNotFound},
	} {
		recorder := requestJSON(t, routes, c.method, c.path, c.body)
		t.Run(c.method+" "+c.path+" "+c.body, func(t *testing.T) { assertErrorCode(t, recorder, c.status, c.code) })
	}
	if enabled, _, rows, err := store.LoadHooksState(context.Background()); err != nil || enabled || len(rows) != 0 {
		t.Errorf("refused writes changed SQLite hooks state: enabled=%v rows=%d err=%v", enabled, len(rows), err)
	}

	// A Server constructed without Hooks service answers 503.
	assertErrorCode(t, requestJSON(t, newServer(t, Deps{}).Routes(), http.MethodPut, "/api/v1/hooks", `{"enabled":true}`),
		http.StatusServiceUnavailable, CodeFeatureUnavailable)
}

func TestHookTestReportsTheEndpointsAnswer(t *testing.T) {
	t.Parallel()
	routes, _ := hooksServer(t)
	status := http.StatusNoContent
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
	defer endpoint.Close()
	if recorder := requestJSON(t, routes, http.MethodPut, "/api/v1/hooks/plex",
		`{"events":["job_finished"],"method":"GET","url":"`+endpoint.URL+`/library/sections/all/refresh"}`); recorder.Code != http.StatusOK {
		t.Fatalf("create: status %d, body %s", recorder.Code, recorder.Body.String())
	}
	if got := requestJSON(t, routes, http.MethodPost, "/api/v1/hooks/plex/test", ""); got.Code != http.StatusOK || strings.TrimSpace(got.Body.String()) != `{"succeeded":true}` {
		t.Errorf("test against a 204: %d %s", got.Code, got.Body.String())
	}
	status = http.StatusUnauthorized
	got := requestJSON(t, routes, http.MethodPost, "/api/v1/hooks/plex/test", "")
	var result struct {
		Succeeded bool   `json:"succeeded"`
		Error     string `json:"error"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &result); err != nil || got.Code != http.StatusOK || result.Succeeded || result.Error != "unexpected status 401" {
		t.Errorf("test against a 401: %d %s", got.Code, got.Body.String())
	}
}

func TestAPresetBuildsTheWebhook(t *testing.T) {
	t.Parallel()
	routes, store := hooksServer(t)
	var presets struct {
		Presets []hookpreset.Preset `json:"presets"`
	}
	if err := json.Unmarshal(requestJSON(t, routes, http.MethodGet, "/api/v1/hooks/presets", "").Body.Bytes(), &presets); err != nil || len(presets.Presets) != len(hookpreset.All) || presets.Presets[0].ID != "ntfy" {
		t.Fatalf("GET /hooks/presets: %+v, %v", presets, err)
	}

	got := make(chan map[string]any, 1)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got <- body
	}))
	defer endpoint.Close()
	recorder := requestJSON(t, routes, http.MethodPut, "/api/v1/hooks/phone",
		`{"preset":"bark","values":{"server":"`+endpoint.URL+`","key":"device-1"}}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("create from a preset: %d %s", recorder.Code, recorder.Body.String())
	}
	var entry hooks.ListedEntry
	_ = json.Unmarshal(recorder.Body.Bytes(), &entry)
	if entry.Preset != "bark" || len(entry.Events) != 2 || strings.Contains(recorder.Body.String(), "device-1") {
		t.Errorf("entry from the Bark preset: %s", recorder.Body.String())
	}
	if r := requestJSON(t, routes, http.MethodPost, "/api/v1/hooks/phone/test", ""); !strings.Contains(r.Body.String(), `"succeeded":true`) {
		t.Fatalf("test: %s", r.Body.String())
	}
	if body := <-got; body["device_key"] != "device-1" || body["title"] != "AMDL" || body["body"] != "Downloaded Test from amdl — amdl · 1 tracks" {
		t.Errorf("Bark got %v", body)
	}

	// A request written by hand is no preset's.
	if r := requestJSON(t, routes, http.MethodPut, "/api/v1/hooks/phone", `{"url":"`+endpoint.URL+`/other"}`); r.Code != http.StatusOK || strings.Contains(r.Body.String(), `"preset"`) {
		t.Errorf("a raw write kept the preset: %s", r.Body.String())
	}
	_, _, rows, err := store.LoadHooksState(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatalf("LoadHooksState = %d rows, %v", len(rows), err)
	}
	phone, err := hooks.DecodeEntry(rows[0].EntryJSON)
	if err != nil {
		t.Fatal(err)
	}
	if phone.Preset != "" || phone.Body == "" {
		t.Errorf("phone after the raw write: %+v", phone)
	}

	for _, c := range []struct {
		body   string
		status int
		code   ErrorCode
	}{
		{`{"preset":"ntfy","values":{"topic":"t"},"url":"https://x.example"}`, http.StatusBadRequest, CodeInvalidRequest},
		{`{"preset":"pager"}`, http.StatusBadRequest, CodeInvalidRequest},
		{`{"values":{"topic":"t"}}`, http.StatusBadRequest, CodeInvalidRequest},
		{`{"preset":"ntfy","values":{}}`, http.StatusUnprocessableEntity, CodeInvalidHook},
		{`{"preset":"ntfy","values":{"topic":"t","command":"x"}}`, http.StatusUnprocessableEntity, CodeInvalidHook},
	} {
		assertErrorCode(t, requestJSON(t, routes, http.MethodPut, "/api/v1/hooks/new", c.body), c.status, c.code)
	}
}

func TestExecHookTestReturnsClearSecurityReasonAndNonSecretDiagnostics(t *testing.T) {
	t.Parallel()
	routes, _ := hooksServer(t)

	rec := requestJSON(t, routes, http.MethodPost, "/api/v1/hooks/cleanup/test", "")
	assertErrorCode(t, rec, http.StatusConflict, CodeHookReadOnly)
	body := rec.Body.String()
	// Must explain remote HTTP execution restriction rather than claiming only "edited in hooks.yaml".
	if !strings.Contains(strings.ToLower(body), "remote") && !strings.Contains(strings.ToLower(body), "http api") {
		t.Fatalf("exec test 409 message did not explain remote execution restriction: %s", body)
	}
	// Must NEVER leak the command line or secret args.
	for _, secret := range []string{"secret-command", "--token", "abc"} {
		if strings.Contains(body, secret) {
			t.Fatalf("exec test response leaked secret %q: %s", secret, body)
		}
	}
	var env struct {
		Error struct {
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Error.Details["type"] != "exec" || env.Error.Details["reason"] != "remote_exec_disabled" || env.Error.Details["executable_found"] != false {
		t.Fatalf("unexpected exec test diagnostics details = %+v", env.Error.Details)
	}
}

func TestHookCreateOnlyIfNoneMatchPreventsConcurrentOverwrite(t *testing.T) {
	t.Parallel()
	routes, store := hooksServer(t)

	doPut := func(body string, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/hooks/alerts", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	// Client B creates "alerts" with If-None-Match: * against real SQLite.
	recB := doPut(`{"preset":"ntfy","values":{"server":"https://b.example","topic":"topic-b"},"events":["job_finished"]}`, "*")
	if recB.Code != http.StatusOK {
		t.Fatalf("first create-only PUT status = %d, body = %s", recB.Code, recB.Body.String())
	}

	// Client A races with If-None-Match: * after an earlier empty read: must get 409 hook_exists.
	recA := doPut(`{"preset":"ntfy","values":{"server":"https://a.example","topic":"topic-a"},"events":["job_failed"]}`, "*")
	assertErrorCode(t, recA, http.StatusConflict, CodeHookExists)

	// SQLite row must still hold Client B's target untouched.
	_, _, rows, err := store.LoadHooksState(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatalf("SQLite webhooks = %+v (err=%v), want 1 entry", rows, err)
	}
	if !strings.Contains(string(rows[0].EntryJSON), "https://b.example/topic-b") {
		t.Fatalf("Client A's rejected create-only PUT modified Client B's row: %s", rows[0].EntryJSON)
	}

	// Explicit overwrite without If-None-Match succeeds cleanly.
	recOverwrite := doPut(`{"preset":"ntfy","values":{"server":"https://a.example","topic":"topic-a"},"events":["job_failed"]}`, "")
	if recOverwrite.Code != http.StatusOK {
		t.Fatalf("explicit overwrite PUT status = %d, body = %s", recOverwrite.Code, recOverwrite.Body.String())
	}
	_, _, rows, err = store.LoadHooksState(context.Background())
	if err != nil || len(rows) != 1 || !strings.Contains(string(rows[0].EntryJSON), "https://a.example/topic-a") {
		t.Fatalf("explicit overwrite did not persist Client A's target: %+v (err=%v)", rows, err)
	}

	// End-to-end concurrent client.PutHookCreateOnly over real HTTP + SQLite.
	srv := httptest.NewServer(routes)
	defer srv.Close()
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, topic := range []string{"race-a", "race-b"} {
		wg.Add(1)
		go func(idx int, tp string) {
			defer wg.Done()
			<-start
			_, errs[idx] = c.PutHookCreateOnly(context.Background(), "race-hook", client.HookWrite{
				Preset: "ntfy",
				Values: map[string]string{"server": "https://race.example", "topic": tp},
				Events: []string{"job_finished"},
			})
		}(i, topic)
	}
	close(start)
	wg.Wait()

	var okCount, conflictCount int
	for _, e := range errs {
		var apiErr *client.APIError
		switch {
		case e == nil:
			okCount++
		case errors.As(e, &apiErr) && apiErr.Status == http.StatusConflict && apiErr.Code == string(CodeHookExists):
			conflictCount++
		default:
			t.Fatalf("unexpected concurrent PutHookCreateOnly error: %v", e)
		}
	}
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("concurrent client.PutHookCreateOnly = (ok=%d, 409=%d), want (1, 1); errs=%v", okCount, conflictCount, errs)
	}
}

func TestHookEditIfMatchProtectsConcurrentSecretAddition(t *testing.T) {
	t.Parallel()
	routes, store := hooksServer(t)
	srv := httptest.NewServer(routes)
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	// Create initial ntfy webhook without signing secret.
	created, err := c.PutHookWithOptions(context.Background(), "alerts", client.HookWrite{
		Preset: "ntfy",
		Values: map[string]string{"server": "https://ntfy.example", "topic": "initial"},
		Events: []string{"job_finished"},
	}, client.PutHookOptions{CreateOnly: true})
	if err != nil {
		t.Fatalf("initial create: %v", err)
	}
	if created.Revision == "" {
		t.Fatal("created hook missing Revision")
	}

	// Client A reads hooks before saving, observing revA (no secret).
	listA, err := c.Hooks(context.Background())
	if err != nil {
		t.Fatalf("GET /hooks: %v", err)
	}
	var revA string
	for _, e := range listA.Entries {
		if e.Name == "alerts" {
			revA = e.Revision
			if e.HasSecret {
				t.Fatal("initial hook unexpectedly had secret")
			}
		}
	}
	if revA == "" || revA != created.Revision {
		t.Fatalf("listing revision = %q, want %q", revA, created.Revision)
	}

	// Between Client A's GET and PUT, Client B adds a signing secret via HTTP PUT.
	secRec := requestJSON(t, routes, http.MethodPut, "/api/v1/hooks/alerts", `{"secret":"b-signing-key"}`)
	if secRec.Code != http.StatusOK {
		t.Fatalf("Client B secret update status = %d, body = %s", secRec.Code, secRec.Body.String())
	}

	// Client A submits a preset Replace with If-Match: revA (carrying no secret).
	// Must be atomically rejected with 409 hook_conflict!
	_, err = c.PutHookWithOptions(context.Background(), "alerts", client.HookWrite{
		Preset: "ntfy",
		Values: map[string]string{"server": "https://ntfy.example", "topic": "client-a-replace"},
		Events: []string{"job_finished"},
	}, client.PutHookOptions{IfMatch: revA})
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != string(CodeHookConflict) {
		t.Fatalf("Client A Replace with stale If-Match err = %v, want 409 %q", err, CodeHookConflict)
	}

	// Verify SQLite still holds Client B's signing secret and original target untouched.
	_, _, rows, err := store.LoadHooksState(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatalf("LoadHooksState = %+v (err=%v)", rows, err)
	}
	stored, err := hooks.DecodeEntry(rows[0].EntryJSON)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Secret != "b-signing-key" {
		t.Fatalf("Client B's signing secret was lost: got %q", stored.Secret)
	}
	if !strings.Contains(stored.URL, "/initial") {
		t.Fatalf("Client B's target URL was overwritten: got %q", stored.URL)
	}

	// Explicit Overwrite (empty IfMatch) succeeds.
	if _, err := c.PutHookWithOptions(context.Background(), "alerts", client.HookWrite{
		Preset: "ntfy",
		Values: map[string]string{"server": "https://ntfy.example", "topic": "client-a-overwrite"},
		Events: []string{"job_finished"},
	}, client.PutHookOptions{}); err != nil {
		t.Fatalf("explicit Overwrite without If-Match failed: %v", err)
	}

	// Delete then PUT with stale If-Match returns 404 hook_not_found (never resurrects).
	if err := c.DeleteHook(context.Background(), "alerts"); err != nil {
		t.Fatalf("DeleteHook: %v", err)
	}
	_, err = c.PutHookWithOptions(context.Background(), "alerts", client.HookWrite{
		Preset: "ntfy",
		Values: map[string]string{"server": "https://ntfy.example", "topic": "ghost"},
		Events: []string{"job_finished"},
	}, client.PutHookOptions{IfMatch: revA})
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound || apiErr.Code != string(CodeHookNotFound) {
		t.Fatalf("PUT with If-Match on deleted hook err = %v, want 404 %q", err, CodeHookNotFound)
	}
}
