package app

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readZipEntries(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	out := make(map[string]string, len(zr.File))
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
		out[f.Name] = string(b)
	}
	return out
}

func TestMergeDesktopLogIntoZip(t *testing.T) {
	t.Parallel()
	var base bytes.Buffer
	zw := zip.NewWriter(&base)
	fw, err := zw.Create("summary.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("backend summary"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	merged, err := mergeDesktopLogIntoZip(base.Bytes(), "2026-12-10T12:00:00.000Z INFO desktop boot\n", time.Now())
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	files := readZipEntries(t, merged)
	if files["summary.txt"] != "backend summary" {
		t.Fatalf("summary.txt = %q", files["summary.txt"])
	}
	if !strings.Contains(files["desktop.log"], "desktop boot") {
		t.Fatalf("desktop.log = %q", files["desktop.log"])
	}
}

func TestBuildLocalFallbackZipSanitizesOnDiskServerLogs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "server", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "server.log"), []byte("connect https://user:secret99@wrapper.example.com failed for alice@icloud.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	raw, err := buildLocalFallbackZip("bind failed", "desktop client line\n", dir, "/home/alice", time.Now())
	if err != nil {
		t.Fatalf("fallback zip: %v", err)
	}
	files := readZipEntries(t, raw)
	if !strings.Contains(files["summary.txt"], "bind failed") {
		t.Fatalf("summary.txt = %q", files["summary.txt"])
	}
	if !strings.Contains(files["desktop.log"], "desktop client line") {
		t.Fatalf("desktop.log = %q", files["desktop.log"])
	}
	if strings.Contains(files["server.log"], "secret99") || strings.Contains(files["server.log"], "alice@icloud.com") {
		t.Fatalf("server.log leaked secrets: %q", files["server.log"])
	}
}

func TestFirstExistingDir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	notADir := filepath.Join(root, "file.txt")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantDir := filepath.Join(root, "Downloads")
	if err := os.MkdirAll(wantDir, 0o755); err != nil {
		t.Fatal(err)
	}
	got := firstExistingDir("", filepath.Join(root, "missing"), notADir, wantDir, root)
	if got != wantDir {
		t.Fatalf("firstExistingDir() = %q, want %q", got, wantDir)
	}
	if empty := firstExistingDir("", filepath.Join(root, "missing"), notADir); empty != "" {
		t.Fatalf("firstExistingDir(missing) = %q, want empty", empty)
	}
}
