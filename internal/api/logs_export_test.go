package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/hooks"
	"amdl/internal/logging"
	"amdl/internal/media"
)

func TestExportLogsZipContainsSanitizedFlightDebugAndFailures(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Logging.Level = "info"
	cfg.Logging.Console = false
	cfg.Logging.AccessLog = false
	cfg.Wrapper.Address = "https://topsecretkey@wrapper.example.com"
	cfg.Wrapper.Token = "secret-wrapper-token"
	cfg.Catalog.Proxy = "socks5://alice:proxypass@10.0.0.1:1080"

	system, err := logging.NewWithOptions(cfg.Logging, logging.Options{
		FlightCapacity: 64,
		ErrorCapacity:  16,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer system.Close()

	srv := newServer(t, Deps{Config: config.NewStore(cfg), Logger: system.Logger, Logging: system})

	// Seed debug breadcrumb (captured by flight recorder even though level=info)
	// and an error containing credentials and an email.
	system.Logger.Debug("codec decision", "component", "media", "codec", "alac")
	system.Logger.Error("proxy dial failed", "component", "media", "error", errors.New("dial socks5://alice:proxypass@10.0.0.1:1080 for alice@icloud.com failed"))

	// Trigger a 404 with access_log=false to confirm HTTP diagnostic breadcrumb lands in flight recorder.
	miss := serve(t, srv.Routes(), httptest.NewRequest(http.MethodGet, "/api/v1/downloads/does-not-exist", nil))
	if miss.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", miss.Code)
	}

	// Persist a failed job + failed item in SQLite so recent_failures.json picks it up.
	now := time.Now().UTC()
	job := domain.Job{
		ID:        "job_fail_1",
		Input:     "https://music.apple.com/us/album/test/123",
		Title:     "Broken Album",
		Status:    domain.JobFailed,
		Error:     "dial socks5://bob:pw@proxy.local:1080 failed",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := srv.store.CreateJob(t.Context(), job); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/logs/export", nil)
	rec := serve(t, srv.Routes(), req)
	if rec.Code != http.StatusOK {
		t.Fatalf("export status = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type = %q, want application/zip", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "amdl-diagnostics-") || !strings.HasSuffix(cd, `.zip"`) {
		t.Fatalf("Content-Disposition = %q", cd)
	}

	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("invalid zip: %v", err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = string(raw)
	}
	for _, name := range []string{"summary.txt", "logs.jsonl", "system.json", "config.json", "recent_failures.json"} {
		if _, ok := files[name]; !ok {
			t.Fatalf("missing %s in zip (got %v)", name, files)
		}
	}

	// Verify no secrets leaked anywhere across all bundle files.
	for name, content := range files {
		for _, secret := range []string{"topsecretkey", "secret-wrapper-token", "proxypass", "alice@icloud.com", "bob:pw"} {
			if strings.Contains(content, secret) {
				t.Fatalf("secret %q leaked in %s:\n%s", secret, name, content)
			}
		}
	}

	// Verify debug breadcrumb AND 404 HTTP diagnostic breadcrumb were exported at level=info.
	logsBody := files["logs.jsonl"]
	if !strings.Contains(logsBody, `"message":"codec decision"`) {
		t.Fatalf("debug breadcrumb missing from exported logs.jsonl:\n%s", logsBody)
	}
	if !strings.Contains(logsBody, `"message":"http request diagnostic"`) {
		t.Fatalf("404 HTTP diagnostic breadcrumb missing from exported logs.jsonl:\n%s", logsBody)
	}

	// Verify recent_failures.json contains the failed job with redacted error.
	var failures []exportedFailureJob
	if err := json.Unmarshal([]byte(files["recent_failures.json"]), &failures); err != nil {
		t.Fatalf("parse recent_failures.json: %v", err)
	}
	if len(failures) != 1 || failures[0].ID != "job_fail_1" {
		t.Fatalf("recent_failures = %+v, want [job_fail_1]", failures)
	}
}

func TestExportLogsFormatsAndValidation(t *testing.T) {
	t.Parallel()
	server, system := newObservedServer(t)
	system.Logger.Debug("dbg-line", "component", "media")
	system.Logger.Info("info-line", "component", "api")

	// jsonl filtered by component
	rec := serve(t, server.Routes(), httptest.NewRequest(http.MethodGet, "/api/v1/logs/export?format=jsonl&component=media", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("jsonl status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"message":"dbg-line"`) || strings.Contains(rec.Body.String(), `"message":"info-line"`) {
		t.Fatalf("unexpected jsonl body: %s", rec.Body.String())
	}

	// text format
	recText := serve(t, server.Routes(), httptest.NewRequest(http.MethodGet, "/api/v1/logs/export?format=text&level=info", nil))
	if recText.Code != http.StatusOK {
		t.Fatalf("text status = %d: %s", recText.Code, recText.Body.String())
	}
	if !strings.Contains(recText.Body.String(), " INFO info-line") || strings.Contains(recText.Body.String(), "dbg-line") {
		t.Fatalf("unexpected text body: %s", recText.Body.String())
	}

	// invalid format rejected
	bad := serve(t, server.Routes(), httptest.NewRequest(http.MethodGet, "/api/v1/logs/export?format=xml", nil))
	assertErrorCode(t, bad, http.StatusBadRequest, CodeInvalidRequest)
}

func TestExportLogsRuntimePressureAndCompletedRoutes(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.MaxParallelDownloads = 4
	store := config.NewStore(cfg)
	catalog := applemusic.NewCatalogClient(cfg.Catalog, quietLogger)
	d := media.NewDownloaderFrom(store, nil, catalog, nil, quietLogger)
	calls := 0
	srv := newServer(t, Deps{
		Config: store,
		RuntimePressure: func() RuntimePressure {
			calls++
			return RuntimePressure{Pressure: d.PressureSnapshot(), Catalog: catalog.PressureSnapshot()}
		},
	})
	now := time.Now().UTC()
	job := domain.Job{ID: "completed-album", Status: domain.JobCompleted, CreatedAt: now, UpdatedAt: now}
	if err := srv.store.CreateJob(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	add := func(typ domain.EventType, phase, payload string) {
		t.Helper()
		if _, err := srv.store.AddEvent(t.Context(), domain.Event{
			JobID: job.ID, Type: typ, Phase: phase, Payload: json.RawMessage(payload), Message: "private-message",
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(domain.EventLoadBalanced, "cross_region", `{"target_region":"JP","peer_region":"US"}`)
	for range exportRoutePageSize + 1 {
		add(domain.EventItemProgress, "downloading", `{"url":"private-url"}`)
	}
	add(domain.EventLoadBalanced, "private-phase", `{}`)
	add(domain.EventLoadBalanced, "summary", `{
		"target_region":"JP","primary_requests":8,"cross_region_requests":3,"cross_region_refusals":1,
		"peer_region":"private-peer","peer_counts":{"US":3,"private-label":99},
		"account_id":"private-account","cache_hits":{"key":{"memory":7,"disk":2,"path":"private-path"},
		"m3u8":{"disk":1},"private-op":{"memory":8}}}`)
	catalog.RequestGate().Penalize(10 * time.Second)
	raw, err := srv.buildDiagnosticZip(t.Context(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string, dst any) {
		t.Helper()
		f, err := zr.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		b, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("private-")) {
			t.Fatalf("%s leaked untrusted fields: %s", name, b)
		}
		if err := json.Unmarshal(b, dst); err != nil {
			t.Fatal(err)
		}
	}
	var pressure RuntimePressure
	read("runtime_pressure.json", &pressure)
	if calls != 1 || pressure.Disk.Downloads != 4 || pressure.Bandwidth.Extra == 0 ||
		pressure.Catalog.EffectiveRPS >= config.CatalogRequestsPerSecond || pressure.Catalog.CooldownMS <= 0 {
		t.Fatalf("pressure not sampled at export: %+v (calls=%d)", pressure, calls)
	}
	var routes []exportedRouteEvent
	read("recent_routes.json", &routes)
	if len(routes) != 2 || routes[0].Phase != "cross_region" || routes[0].Payload.PeerRegion != "US" ||
		routes[1].Phase != "summary" || routes[1].JobID != job.ID || routes[1].ID <= routes[0].ID {
		t.Fatalf("missing completed-job events: %+v", routes)
	}
	p := routes[1].Payload
	if p.CacheHits == nil || p.CacheHits.Key.Disk != 2 || p.CacheHits.Key.Memory != 7 || p.CacheHits.M3U8.Disk != 1 ||
		p.TargetRegion != "JP" || p.PeerCounts["US"] != 3 || p.CrossRegionRefusals == nil || *p.CrossRegionRefusals != 1 {
		t.Fatalf("missing route and key cache summary: %+v", p)
	}
}

func TestDiagnosticSummaryDereferencesStorageBytes(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	srv := newServer(t, Deps{Config: config.NewStore(cfg)})

	freeBytes := uint64(205944946688)
	totalBytes := uint64(998501646336)
	srv.inspectDir = func(name, path string) directoryInspection {
		if name == "downloads_dir" {
			f, tot := freeBytes, totalBytes
			return directoryInspection{info: storageInfo{Name: name, Path: path, FreeBytes: &f, TotalBytes: &tot}}
		}
		// Nil pointers must render cleanly without crashing or leaking addresses.
		return directoryInspection{info: storageInfo{Name: name, Path: path}}
	}

	raw, err := srv.buildDiagnosticZip(t.Context(), nil, "")
	if err != nil {
		t.Fatalf("buildDiagnosticZip: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	readText := func(name string) string {
		t.Helper()
		f, err := zr.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		b, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	summary := readText("summary.txt")
	wantPair := "free=" + strconv.FormatUint(freeBytes, 10) + " total=" + strconv.FormatUint(totalBytes, 10)
	if !strings.Contains(summary, wantPair) {
		t.Fatalf("summary.txt missing dereferenced byte counts %q:\n%s", wantPair, summary)
	}
	if !strings.Contains(summary, "free=unknown total=unknown") {
		t.Fatalf("summary.txt missing unknown fallback for nil byte pointers:\n%s", summary)
	}

	var sysDoc struct {
		Storage []struct {
			Name       string  `json:"name"`
			FreeBytes  *uint64 `json:"free_bytes"`
			TotalBytes *uint64 `json:"total_bytes"`
		} `json:"storage"`
	}
	if err := json.Unmarshal([]byte(readText("system.json")), &sysDoc); err != nil {
		t.Fatal(err)
	}
	if len(sysDoc.Storage) == 0 || sysDoc.Storage[0].FreeBytes == nil || *sysDoc.Storage[0].FreeBytes != freeBytes || *sysDoc.Storage[0].TotalBytes != totalBytes {
		t.Fatalf("system.json storage mismatch: %+v", sysDoc.Storage)
	}
}

func TestDiagnosticSummaryRedactsHookNamesAndExecStderr(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := newServer(t, Deps{})
	now := time.Now().UTC()
	// Use JobFailed so recent_failures.json also exports the job and its EventHookFailed rows.
	if err := srv.store.CreateJob(ctx, domain.Job{
		ID: "job_hk_diag", Input: "album|us|1", Type: "album", Status: domain.JobFailed,
		Error: "track failed", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []domain.Event{
		{
			JobID: "job_hk_diag", Type: domain.EventHookFailed, Phase: "broken-webhook",
			Message: "unexpected status 500", CreatedAt: now,
		},
		{
			JobID: "job_hk_diag", Type: domain.EventHookFailed, Phase: "/home/alice/secret-hook",
			Message: "exit status 13: curl --api-key FAKE_TEST_KEY https://internal.local/secret", CreatedAt: now,
		},
	} {
		if _, err := srv.store.AddEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := srv.buildDiagnosticZip(ctx, nil, "/home/alice")
	if err != nil {
		t.Fatalf("buildDiagnosticZip: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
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

	// B5 regression: EVERY member file in the diagnostic ZIP (including
	// summary.txt AND recent_failures.json) must redact hook paths and strip
	// raw exec stderr credentials.
	for name, content := range files {
		for _, leaked := range []string{"/home/alice", "FAKE_TEST_KEY", "internal.local/secret", "--api-key"} {
			if strings.Contains(content, leaked) {
				t.Fatalf("%s leaked sensitive token %q:\n%s", name, leaked, content)
			}
		}
	}

	wantRedacted := hooks.SanitizeHookName("/home/alice/secret-hook")
	summary := files["summary.txt"]
	if !strings.Contains(summary, "broken-webhook") || !strings.Contains(summary, "category=http_status status_code=500") {
		t.Fatalf("summary.txt missing structured webhook failure:\n%s", summary)
	}
	if !strings.Contains(summary, wantRedacted) || !strings.Contains(summary, "category=exit_error exit_code=13") {
		t.Fatalf("summary.txt missing sanitized exec hook label %q or structured exit_code:\n%s", wantRedacted, summary)
	}

	recent := files["recent_failures.json"]
	if !strings.Contains(recent, wantRedacted) || !strings.Contains(recent, "category=exit_error exit_code=13") {
		t.Fatalf("recent_failures.json missing sanitized EventHookFailed phase %q or classification:\n%s", wantRedacted, recent)
	}
}

func TestDiagnosticZipRedactsHookNameWithPathAndSecretArgs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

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

	srv := newServer(t, Deps{Config: config.NewStore(cfg), Logger: logSys.Logger, Logging: logSys})
	now := time.Now().UTC()

	const rawHookName = "/srv/private/hooks/secret-hook --api-key FAKE_PHASE_KEY"
	failedJob := domain.Job{
		ID: "job_hk_path_secret", Input: "album|us|2", Type: "album", Status: domain.JobFailed,
		Error: "track failed", CreatedAt: now, UpdatedAt: now,
	}
	if err := srv.store.CreateJob(ctx, failedJob); err != nil {
		t.Fatal(err)
	}

	// Execute a real exec hook via Dispatcher wired to both logSys and store so
	// logs.jsonl, summary.txt, AND recent_failures.json are all exercised end-to-end.
	failCmd := `echo "curl --api-key FAKE_STDERR_KEY https://internal.local/secret" >&2; exit 13`
	if runtime.GOOS == "windows" {
		failCmd = `echo curl --api-key FAKE_STDERR_KEY https://internal.local/secret 1>&2 && exit /b 13`
	}
	disp := hooks.NewDispatcher(hooks.Config{
		Enabled: true,
		Entries: []hooks.Entry{{
			Name:        rawHookName,
			Type:        "exec",
			Events:      []string{"job_failed"},
			Command:     failCmd,
			MaxAttempts: 1,
		}},
	}, func(evCtx context.Context, ev domain.Event) error {
		_, err := srv.store.AddEvent(evCtx, ev)
		return err
	}, logSys.Logger)
	disp.Dispatch(string(domain.EventJobFailed), failedJob, nil)
	disp.Shutdown(ctx)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/logs/export?format=zip", nil)
	srv.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /logs/export?format=zip = %d %s", rec.Code, rec.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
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
		for _, leaked := range []string{"/srv/private", "secret-hook", "--api-key", "FAKE_PHASE_KEY", "FAKE_STDERR_KEY", "internal.local/secret"} {
			if strings.Contains(content, leaked) {
				t.Fatalf("%s leaked sensitive hook token %q:\n%s", name, leaked, content)
			}
		}
	}
	wantLabel := hooks.SanitizeHookName(rawHookName)
	for _, member := range []string{"summary.txt", "recent_failures.json", "logs.jsonl"} {
		if !strings.Contains(files[member], wantLabel) || !strings.Contains(files[member], "category=exit_error exit_code=13") {
			t.Fatalf("%s missing sanitized label %q or classified exit error:\n%s", member, wantLabel, files[member])
		}
	}
}
