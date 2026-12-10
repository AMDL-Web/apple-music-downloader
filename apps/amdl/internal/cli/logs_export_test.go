package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestLogsExportWritesFileAndForwardsFilters(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="amdl-diagnostics-20261210-120000.zip"`)
		_, _ = w.Write([]byte("PK\x03\x04fake-zip"))
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "out", "diag.zip")
	res := run(t, srv, "", "logs", "export", "--format", "zip", "--level", "debug,error", "--component", "media", "-o", dest)
	if res.code != 0 {
		t.Fatalf("exit=%d stderr=%s stdout=%s", res.code, res.stderr, res.stdout)
	}
	if gotPath != "/api/v1/logs/export" {
		t.Fatalf("path = %q, want /api/v1/logs/export", gotPath)
	}
	if gotQuery == "" {
		t.Fatal("expected query params forwarded")
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read exported file: %v", err)
	}
	if string(raw) != "PK\x03\x04fake-zip" {
		t.Fatalf("exported content = %q", string(raw))
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &payload); err != nil {
		t.Fatalf("stdout json: %v (%s)", err, res.stdout)
	}
	if payload["path"] != dest {
		t.Fatalf("reported path = %v, want %s", payload["path"], dest)
	}
}

func TestLogsExportToStdout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("2026-12-10T12:00:00.000Z INFO hello\n"))
	}))
	defer srv.Close()

	res := run(t, srv, "", "logs", "export", "--format", "text", "-o", "-")
	if res.code != 0 {
		t.Fatalf("exit=%d stderr=%s", res.code, res.stderr)
	}
	if res.stdout != "2026-12-10T12:00:00.000Z INFO hello\n" {
		t.Fatalf("stdout = %q", res.stdout)
	}
}
