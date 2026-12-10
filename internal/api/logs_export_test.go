package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/logging"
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
