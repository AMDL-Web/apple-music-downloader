package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestConfigExportToStdoutAndFile(t *testing.T) {
	const sample = "{\n  \"schema\": 1,\n  \"config\": {\n    \"download\": {\n      \"lossless_format\": \"flac\"\n    }\n  }\n}\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/config/export" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="amdl-config.json"`)
		_, _ = w.Write([]byte(sample))
	}))
	defer srv.Close()

	// Default stdout export.
	res := run(t, srv, "", "config", "export")
	if res.code != 0 {
		t.Fatalf("stdout export exit=%d stderr=%s", res.code, res.stderr)
	}
	if res.stdout != sample {
		t.Fatalf("stdout = %q, want %q", res.stdout, sample)
	}

	// File export via --out.
	dest := filepath.Join(t.TempDir(), "sub", "portable.json")
	res = run(t, srv, "", "config", "export", "--out", dest)
	if res.code != 0 {
		t.Fatalf("file export exit=%d stderr=%s", res.code, res.stderr)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read exported file: %v", err)
	}
	if string(raw) != sample {
		t.Fatalf("exported file = %q, want %q", string(raw), sample)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &out); err != nil {
		t.Fatalf("stdout json: %v (%s)", err, res.stdout)
	}
	if out["path"] != dest {
		t.Fatalf("reported path = %v, want %s", out["path"], dest)
	}
}

func TestConfigImportFromFileAndStdin(t *testing.T) {
	const sample = `{"schema":1,"config":{"download":{"lossless_format":"flac"}}}`
	var gotBodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/config/import" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		gotBodies = append(gotBodies, string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"config":{},"persisted":true,"pending_restart":["catalog.language"],"applied_keys":["download.lossless_format"],"skipped_locked_keys":["catalog.language"]}`))
	}))
	defer srv.Close()

	// Import from file.
	src := filepath.Join(t.TempDir(), "amdl-config.json")
	if err := os.WriteFile(src, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}
	res := run(t, srv, "", "config", "import", src)
	if res.code != 0 {
		t.Fatalf("file import exit=%d stderr=%s stdout=%s", res.code, res.stderr, res.stdout)
	}
	var summary struct {
		AppliedKeys       []string `json:"applied_keys"`
		SkippedLockedKeys []string `json:"skipped_locked_keys"`
		PendingRestart    []string `json:"pending_restart"`
		Persisted         bool     `json:"persisted"`
	}
	if err := json.Unmarshal([]byte(res.stdout), &summary); err != nil {
		t.Fatalf("decode stdout: %v (%s)", err, res.stdout)
	}
	if !summary.Persisted || len(summary.AppliedKeys) != 1 || summary.AppliedKeys[0] != "download.lossless_format" ||
		len(summary.SkippedLockedKeys) != 1 || summary.SkippedLockedKeys[0] != "catalog.language" {
		t.Fatalf("unexpected summary: %+v", summary)
	}

	// Import from stdin ("-").
	res = run(t, srv, sample, "config", "import", "-")
	if res.code != 0 {
		t.Fatalf("stdin import exit=%d stderr=%s", res.code, res.stderr)
	}
	if len(gotBodies) != 2 || gotBodies[0] != sample || gotBodies[1] != sample {
		t.Fatalf("received bodies = %q", gotBodies)
	}
}
