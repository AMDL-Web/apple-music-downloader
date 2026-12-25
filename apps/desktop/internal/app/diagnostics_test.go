package app

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amdl/internal/client"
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

func TestBuildDiagnosticBundleMergesBackendAndClientLogs(t *testing.T) {
	t.Parallel()
	var backendBuf bytes.Buffer
	zw := zip.NewWriter(&backendBuf)
	fw, err := zw.Create("summary.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("server summary"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/logs/export" || r.URL.Query().Get("format") != "zip" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(backendBuf.Bytes())
	}))
	defer srv.Close()

	sys := newClientLogging("")
	defer sys.Close()
	a := &App{clientLogs: sys, log: sys.Logger}
	a.log.Info("browser boot complete")

	cli, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := a.buildDiagnosticBundle(cli, "", "", false, time.Now().UTC())
	if err != nil {
		t.Fatalf("buildDiagnosticBundle: %v", err)
	}
	files := readZipEntries(t, raw)
	if files["summary.txt"] != "server summary" {
		t.Fatalf("summary.txt = %q, want server summary", files["summary.txt"])
	}
	if !strings.Contains(files["desktop.log"], "browser boot complete") {
		t.Fatalf("desktop.log missing client log: %q", files["desktop.log"])
	}
	for _, want := range []string{"# AMDL Client Diagnostics", "# Version:", "# Runtime:", "Mode:", "Output:"} {
		if !strings.Contains(files["desktop.log"], want) {
			t.Fatalf("desktop.log missing client header field %q:\n%s", want, files["desktop.log"])
		}
	}
}

func TestBuildDiagnosticBundleFallsBackOnBackendError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	sys := newClientLogging("")
	defer sys.Close()
	a := &App{clientLogs: sys, log: sys.Logger}

	cli, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := a.buildDiagnosticBundle(cli, "", "", false, time.Now().UTC())
	if err != nil {
		t.Fatalf("buildDiagnosticBundle fallback: %v", err)
	}
	files := readZipEntries(t, raw)
	if !strings.Contains(files["summary.txt"], "Local Fallback") {
		t.Fatalf("summary.txt missing Local Fallback header: %q", files["summary.txt"])
	}
	if !strings.Contains(files["desktop.log"], "backend diagnostic export failed") {
		t.Fatalf("desktop.log should record backend export error: %q", files["desktop.log"])
	}
}

func makeRawZip(t *testing.T, writeFn func(zw *zip.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeFn(zw)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMergeDesktopLogIntoZipRejectsUnsafeEntriesAndBombs(t *testing.T) {
	t.Parallel()

	t.Run("rejects traversal absolute backslash and symlink entries even when desktopLog empty", func(t *testing.T) {
		t.Parallel()
		badNames := []string{
			"../../evil.txt",
			"/etc/passwd",
			`logs\evil.txt`,
			"C:evil.txt",
			"sub/../escape.txt",
		}
		for _, name := range badNames {
			raw := makeRawZip(t, func(zw *zip.Writer) {
				fw, err := zw.Create(name)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = fw.Write([]byte("pwn"))
			})
			for _, desktopLog := range []string{"desktop line\n", ""} {
				if _, err := mergeDesktopLogIntoZip(raw, desktopLog, time.Now()); err == nil {
					t.Errorf("mergeDesktopLogIntoZip(name=%q, desktopLog=%q) succeeded, want error", name, desktopLog)
				}
			}
		}

		symlinkZip := makeRawZip(t, func(zw *zip.Writer) {
			hdr := &zip.FileHeader{Name: "link.log", Method: zip.Store}
			hdr.SetMode(os.ModeSymlink | 0o777)
			fw, err := zw.CreateHeader(hdr)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = fw.Write([]byte("/etc/passwd"))
		})
		if _, err := mergeDesktopLogIntoZip(symlinkZip, "desktop line\n", time.Now()); err == nil {
			t.Fatal("mergeDesktopLogIntoZip accepted symlink entry, want error")
		}
	})

	t.Run("rejects excessive entry count", func(t *testing.T) {
		t.Parallel()
		manyZip := makeRawZip(t, func(zw *zip.Writer) {
			for i := range 200 {
				fw, err := zw.Create("entry-" + string(rune('a'+(i%26))) + "-" + time.Duration(i).String() + ".txt")
				if err != nil {
					t.Fatal(err)
				}
				_, _ = fw.Write([]byte("x"))
			}
		})
		if _, err := mergeDesktopLogIntoZip(manyZip, "desktop line\n", time.Now()); err == nil {
			t.Fatal("mergeDesktopLogIntoZip accepted 200 entries, want entry count limit error")
		}
	})

	t.Run("rejects zip bomb exceeding uncompressed cap", func(t *testing.T) {
		t.Parallel()
		// 70 MiB of zeros compresses to ~70 KiB with deflate.
		chunk := bytes.Repeat([]byte{0}, 1<<20)
		bombZip := makeRawZip(t, func(zw *zip.Writer) {
			fw, err := zw.CreateHeader(&zip.FileHeader{Name: "bomb.log", Method: zip.Deflate})
			if err != nil {
				t.Fatal(err)
			}
			for range 70 {
				if _, err := fw.Write(chunk); err != nil {
					t.Fatal(err)
				}
			}
		})
		if _, err := mergeDesktopLogIntoZip(bombZip, "desktop line\n", time.Now()); err == nil {
			t.Fatal("mergeDesktopLogIntoZip accepted 70 MiB zip bomb, want size limit error")
		}
	})
}

func TestBuildDiagnosticBundleDoesNotReturnUnsafeBackendZip(t *testing.T) {
	t.Parallel()
	evilZip := makeRawZip(t, func(zw *zip.Writer) {
		fw, err := zw.Create("../../evil.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write([]byte("pwn"))
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(evilZip)
	}))
	defer srv.Close()

	sys := newClientLogging("")
	defer sys.Close()
	a := &App{clientLogs: sys, log: sys.Logger}
	a.log.Info("client ready")

	cli, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := a.buildDiagnosticBundle(cli, "", "", false, time.Now().UTC())
	if err != nil {
		t.Fatalf("buildDiagnosticBundle: %v", err)
	}
	files := readZipEntries(t, raw)
	if _, leaked := files["../../evil.txt"]; leaked {
		t.Fatalf("buildDiagnosticBundle returned unsafe raw backendZip with Zip Slip entry: %v", files)
	}
	if !strings.Contains(files["summary.txt"], "Local Fallback") {
		t.Fatalf("expected safe local fallback summary.txt, got: %q", files["summary.txt"])
	}
	if !strings.Contains(files["desktop.log"], "client ready") {
		t.Fatalf("expected desktop.log preserved in fallback bundle, got: %q", files["desktop.log"])
	}
}
