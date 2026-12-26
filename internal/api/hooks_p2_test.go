package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/hooks"
	"amdl/internal/logging"
)

func TestJobHookPayloadAndWebhookReplayRoutes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	deps := fillDeps(t, Deps{})

	var received hooks.Payload
	var hitCount int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitCount++
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	execEntries := []hooks.Entry{testExecHook}
	cfg, _ := hooks.MergeConfig(true, execEntries, nil)
	d := hooks.NewDispatcher(cfg, nil, quietLogger)
	ed := hooks.NewEditor(testDBHooksStore{s: deps.Store}, execEntries, d)
	deps.Hooks = ed
	deps.Manager.SetHooks(d)
	h := newServer(t, deps).Routes()

	// Seed a completed album job and an active queued job.
	now := time.Now().UTC().Truncate(time.Second)
	finishedJob := domain.Job{
		ID:             "job_done_1",
		Input:          "https://music.apple.com/us/album/100",
		Type:           "album",
		Storefront:     "us",
		Title:          "Test Album",
		ArtistName:     "Test Artist",
		Status:         domain.JobCompleted,
		TotalItems:     1,
		CompletedItems: 1,
		CreatedAt:      now,
		UpdatedAt:      now,
		FinishedAt:     &now,
	}
	if err := deps.Store.CreateJob(ctx, finishedJob); err != nil {
		t.Fatalf("CreateJob finished: %v", err)
	}
	albumDir := filepath.Join(t.TempDir(), "music", "Test Artist", "Test Album")
	trackPath := filepath.Join(albumDir, "01 Track One.m4a")
	if err := deps.Store.CreateItems(ctx, []domain.JobItem{{
		ID:         "item_1",
		JobID:      finishedJob.ID,
		Index:      1,
		AdamID:     "9001",
		Title:      "Track One",
		Artist:     "Test Artist",
		Album:      "Test Album",
		Status:     domain.ItemCompleted,
		Codec:      "alac",
		OutputPath: trackPath,
	}}); err != nil {
		t.Fatalf("CreateItems: %v", err)
	}

	queuedJob := domain.Job{
		ID:        "job_queued_1",
		Input:     "https://music.apple.com/us/album/101",
		Type:      "album",
		Status:    domain.JobQueued,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := deps.Store.CreateJob(ctx, queuedJob); err != nil {
		t.Fatalf("CreateJob queued: %v", err)
	}

	// Register a webhook hook pointing at the test receiver.
	putResp := requestJSON(t, h, http.MethodPut, "/api/v1/hooks/notify", `{"events":["job_finished"],"url":"`+target.URL+`"}`)
	if putResp.Code != http.StatusOK {
		t.Fatalf("PUT hook status = %d, body = %s", putResp.Code, putResp.Body.String())
	}

	// 1. GET /downloads/{id}/hook-payload on completed job -> 200 with full reconstructed payload.
	rec := requestJSON(t, h, http.MethodGet, "/api/v1/downloads/job_done_1/hook-payload", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET hook-payload status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload hooks.Payload
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Event != "job_finished" || payload.Job.ID != "job_done_1" || len(payload.OutputDirs) != 1 || payload.OutputDirs[0] != albumDir || len(payload.Items) != 1 || payload.Items[0].OutputPath != trackPath {
		t.Fatalf("unexpected payload: %+v", payload)
	}

	// 2. GET /downloads/{id}/hook-payload on queued job -> 409 job_active.
	assertErrorCode(t, requestJSON(t, h, http.MethodGet, "/api/v1/downloads/job_queued_1/hook-payload", ""), http.StatusConflict, CodeJobActive)

	// 3. GET /downloads/{id}/hook-payload on missing job -> 404 job_not_found.
	assertErrorCode(t, requestJSON(t, h, http.MethodGet, "/api/v1/downloads/job_missing/hook-payload", ""), http.StatusNotFound, CodeJobNotFound)

	// 4. POST /hooks/{name}/replay on webhook -> 200 succeeded:true and receiver gets payload.
	rep := requestJSON(t, h, http.MethodPost, "/api/v1/hooks/notify/replay", `{"job_id":"job_done_1"}`)
	if rep.Code != http.StatusOK {
		t.Fatalf("replay status = %d, body = %s", rep.Code, rep.Body.String())
	}
	var res struct {
		Succeeded bool   `json:"succeeded"`
		Error     string `json:"error"`
	}
	if err := json.Unmarshal(rep.Body.Bytes(), &res); err != nil || !res.Succeeded || hitCount != 1 || received.Job.ID != "job_done_1" {
		t.Fatalf("replay result = %+v, hits = %d, received = %+v", res, hitCount, received)
	}

	// 5. POST /hooks/{name}/replay on exec hook -> 409 hook_read_only.
	assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/hooks/cleanup/replay", `{"job_id":"job_done_1"}`), http.StatusConflict, CodeHookReadOnly)

	// 6. POST /hooks/{name}/replay on queued job -> 409 job_active.
	assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/hooks/notify/replay", `{"job_id":"job_queued_1"}`), http.StatusConflict, CodeJobActive)

	// 7. POST /hooks/{name}/replay with missing job_id -> 400 invalid_request.
	assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/hooks/notify/replay", `{}`), http.StatusBadRequest, CodeInvalidRequest)
}

func TestReloadHooksRouteAtomicity(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	hooksFile := filepath.Join(dir, "hooks.yaml")
	if err := os.WriteFile(hooksFile, []byte("entries:\n  - name: cmd-one\n    type: exec\n    events: [job_finished]\n    command: echo one\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	deps := fillDeps(t, Deps{})
	initialExec, err := hooks.ReloadExecFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := hooks.MergeConfig(true, initialExec, nil)
	d := hooks.NewDispatcher(cfg, nil, quietLogger)
	ed := hooks.NewEditor(testDBHooksStore{s: deps.Store}, initialExec, d)
	ed.SetHooksPath(hooksFile)
	deps.Hooks = ed
	deps.Manager.SetHooks(d)
	h := newServer(t, deps).Routes()

	// Update hooks.yaml and reload -> 200 with new exec entry.
	if err := os.WriteFile(hooksFile, []byte("entries:\n  - name: cmd-two\n    type: exec\n    events: [job_finished]\n    command: echo two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := requestJSON(t, h, http.MethodPost, "/api/v1/hooks/reload", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("reload status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var listing hooks.Listing
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 1 || listing.Entries[0].Name != "cmd-two" {
		t.Fatalf("reloaded entries = %+v, want [cmd-two]", listing.Entries)
	}

	// Corrupt hooks.yaml and reload -> 422 invalid_hooks_file, and GET /hooks still shows cmd-two.
	if err := os.WriteFile(hooksFile, []byte("entries: [invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/hooks/reload", ""), http.StatusUnprocessableEntity, CodeInvalidHooksFile)

	getRec := requestJSON(t, h, http.MethodGet, "/api/v1/hooks", "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET hooks after failed reload status = %d", getRec.Code)
	}
	var after hooks.Listing
	if err := json.Unmarshal(getRec.Body.Bytes(), &after); err != nil {
		t.Fatal(err)
	}
	if len(after.Entries) != 1 || after.Entries[0].Name != "cmd-two" {
		t.Fatalf("entries after failed reload = %+v, want preserved [cmd-two]", after.Entries)
	}
}

type apiCaptureHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *apiCaptureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *apiCaptureHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}
func (h *apiCaptureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *apiCaptureHandler) WithGroup(string) slog.Handler      { return h }

func TestReloadHooksLogsErrorAndReturnsActionableDiagnostics(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	hooksFile := filepath.Join(dir, "hooks.yaml")
	if err := os.WriteFile(hooksFile, []byte("entries:\n  - name: cmd-ok\n    type: exec\n    events: [job_finished]\n    command: echo ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cap := &apiCaptureHandler{}
	deps := fillDeps(t, Deps{Logger: slog.New(cap)})
	initialExec, err := hooks.ReloadExecFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := hooks.MergeConfig(true, initialExec, nil)
	d := hooks.NewDispatcher(cfg, nil, quietLogger)
	ed := hooks.NewEditor(testDBHooksStore{s: deps.Store}, initialExec, d)
	ed.SetHooksPath(hooksFile)
	deps.Hooks = ed
	deps.Manager.SetHooks(d)
	h := newServer(t, deps).Routes()

	// Write an unknown field + secret YAML scalar in timeout_seconds and trigger reload.
	if err := os.WriteFile(hooksFile, []byte("entries:\n  - name: cmd-bad\n    type: exec\n    events: [job_finished]\n    command: echo ok\n    bogus_option: true\n    timeout_seconds: \"SECRET_YAML_SCALAR_XYZ\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := requestJSON(t, h, http.MethodPost, "/api/v1/hooks/reload", "")
	assertErrorCode(t, rec, http.StatusUnprocessableEntity, CodeInvalidHooksFile)
	if !strings.Contains(rec.Body.String(), "bogus_option") {
		t.Fatalf("reload response lost unknown field name: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "SECRET_YAML_SCALAR_XYZ") {
		t.Fatalf("reload response leaked raw YAML scalar: %s", rec.Body.String())
	}

	cap.mu.Lock()
	loggedErr := false
	for _, r := range cap.records {
		if r.Level == slog.LevelError && strings.Contains(r.Message, "hooks.yaml reload failed") {
			loggedErr = true
		}
		r.Attrs(func(a slog.Attr) bool {
			if strings.Contains(a.Value.String(), "SECRET_YAML_SCALAR_XYZ") {
				t.Errorf("server log leaked raw YAML scalar in attr %s=%s", a.Key, a.Value.String())
			}
			return true
		})
	}
	cap.mu.Unlock()
	if !loggedErr {
		t.Fatal("failed POST /api/v1/hooks/reload wrote no ERROR log entry to server logger")
	}

	// Item 8 (R6 residual): Valid hooks.yaml referencing a missing exec binary
	// reloads with HTTP 200 and returns non-blocking structured warnings (passing
	// openapitest) without leaking command arguments or paths.
	if err := os.WriteFile(hooksFile, []byte("entries:\n  - name: safe-umask\n    type: exec\n    events: [job_finished]\n    command: \"umask 077; echo ok\"\n  - name: missing-bin\n    type: exec\n    events: [job_finished]\n    command: \"amdl-nonexistent-binary-99999 --token SUPER_SECRET_ARG\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	warnRec := requestJSON(t, h, http.MethodPost, "/api/v1/hooks/reload", "")
	if warnRec.Code != http.StatusOK {
		t.Fatalf("reload with missing binary = %d %s, want 200", warnRec.Code, warnRec.Body.String())
	}
	if strings.Contains(warnRec.Body.String(), "SUPER_SECRET_ARG") || strings.Contains(warnRec.Body.String(), "amdl-nonexistent-binary-99999") {
		t.Fatalf("reload warnings leaked command or arguments: %s", warnRec.Body.String())
	}
	var reloaded hooks.Listing
	if err := json.Unmarshal(warnRec.Body.Bytes(), &reloaded); err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Entries) != 2 {
		t.Fatalf("reloaded entries = %+v, want 2", reloaded.Entries)
	}
	if len(reloaded.Warnings) != 1 || reloaded.Warnings[0].Hook != "missing-bin" || reloaded.Warnings[0].Code != "executable_not_found" {
		t.Fatalf("reloaded warnings = %+v, want [{Hook:missing-bin Code:executable_not_found}]", reloaded.Warnings)
	}

	// R6 R3 counterexample: A valid exec hook whose name contains a filesystem
	// path must have its warnings[].hook redacted without leaking the path.
	if err := os.WriteFile(hooksFile, []byte("entries:\n  - name: /srv/private/hooks/PRIVATE-HOOK\n    type: exec\n    events: [job_finished]\n    command: \"amdl-nonexistent-binary-99999\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pathWarnRec := requestJSON(t, h, http.MethodPost, "/api/v1/hooks/reload", "")
	if pathWarnRec.Code != http.StatusOK {
		t.Fatalf("reload with path-named hook = %d %s, want 200", pathWarnRec.Code, pathWarnRec.Body.String())
	}
	var pathReloaded hooks.Listing
	if err := json.Unmarshal(pathWarnRec.Body.Bytes(), &pathReloaded); err != nil {
		t.Fatal(err)
	}
	if len(pathReloaded.Warnings) != 1 || pathReloaded.Warnings[0].Code != "executable_not_found" {
		t.Fatalf("pathReloaded warnings = %+v, want 1 executable_not_found", pathReloaded.Warnings)
	}
	if got := pathReloaded.Warnings[0].Hook; got == "" || strings.Contains(got, "/srv/private") || strings.Contains(got, "PRIVATE-HOOK") || strings.ContainsAny(got, `/\`) {
		t.Fatalf("HTTP reload warnings[].hook leaked raw path: %q", got)
	}
}

// B5 R4 counterexample: When an exec hook in hooks.yaml collides with an
// existing SQLite webhook whose name embeds a private path and secret flags,
// POST /api/v1/hooks/reload (422) must never leak the raw name in the HTTP
// response, logs.jsonl, or diagnostic ZIP summary.txt.
func TestReloadHooksCollisionRedactsHookNameInLogsAndDiagnostics(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	hooksFile := filepath.Join(dir, "hooks.yaml")
	if err := os.WriteFile(hooksFile, []byte("entries:\n  - name: cmd-ok\n    type: exec\n    events: [job_finished]\n    command: echo ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Logging.Level = "info"
	cfg.Logging.Console = false
	cfg.Logging.AccessLog = false
	logSys, err := logging.NewWithOptions(cfg.Logging, logging.Options{
		FlightCapacity: 64,
		ErrorCapacity:  16,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logSys.Close() })

	const rawName = "/srv/private/hooks/notify --api-key FAKE_PHASE_KEY"
	deps := fillDeps(t, Deps{Config: config.NewStore(cfg), Logger: logSys.Logger, Logging: logSys})
	initialExec, err := hooks.ReloadExecFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	hcfg, _ := hooks.MergeConfig(true, initialExec, nil)
	d := hooks.NewDispatcher(hcfg, nil, logSys.Logger)
	ed := hooks.NewEditor(testDBHooksStore{s: deps.Store}, initialExec, d)
	ed.SetHooksPath(hooksFile)

	// Persist a webhook with the sensitive colliding name.
	url := "https://hooks.example.com/notify"
	events := []string{"job_finished"}
	if _, err := ed.PutWebhook(rawName, hooks.WebhookPatch{Events: &events, URL: &url}); err != nil {
		t.Fatalf("PutWebhook: %v", err)
	}

	deps.Hooks = ed
	deps.Manager.SetHooks(d)
	h := newServer(t, deps).Routes()

	// Write an exec entry with the exact same name and trigger reload -> 422.
	if err := os.WriteFile(hooksFile, []byte("entries:\n  - name: "+`"`+rawName+`"`+"\n    type: exec\n    events: [job_finished]\n    command: echo ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := requestJSON(t, h, http.MethodPost, "/api/v1/hooks/reload", "")
	assertErrorCode(t, rec, http.StatusUnprocessableEntity, CodeInvalidHook)
	for _, leaked := range []string{"/srv/private", "--api-key", "FAKE_PHASE_KEY"} {
		if strings.Contains(rec.Body.String(), leaked) {
			t.Fatalf("reload 422 response leaked %q: %s", leaked, rec.Body.String())
		}
	}
	wantLabel := hooks.SanitizeHookName(rawName)
	if !strings.Contains(rec.Body.String(), wantLabel) {
		t.Fatalf("reload 422 response missing sanitized label %q: %s", wantLabel, rec.Body.String())
	}

	// Export diagnostic ZIP and verify ZERO member (including summary.txt and logs.jsonl) leaks the raw name.
	zipRec := httptest.NewRecorder()
	zipReq := httptest.NewRequest(http.MethodGet, "/api/v1/logs/export?format=zip", nil)
	h.ServeHTTP(zipRec, zipReq)
	if zipRec.Code != http.StatusOK {
		t.Fatalf("GET /logs/export?format=zip = %d %s", zipRec.Code, zipRec.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(zipRec.Body.Bytes()), int64(zipRec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = string(b)
	}
	for name, content := range files {
		for _, leaked := range []string{"/srv/private", "--api-key", "FAKE_PHASE_KEY"} {
			if strings.Contains(content, leaked) {
				t.Fatalf("%s leaked colliding hook token %q:\n%s", name, leaked, content)
			}
		}
	}
	for _, member := range []string{"summary.txt", "logs.jsonl"} {
		if !strings.Contains(files[member], wantLabel) {
			t.Fatalf("%s missing sanitized colliding hook label %q:\n%s", member, wantLabel, files[member])
		}
	}
}
