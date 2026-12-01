package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func buildZip(t *testing.T, entries map[string]struct {
	body string
	mode os.FileMode
}) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, spec := range entries {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		mode := spec.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(spec.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func newTestFetcher(srv *httptest.Server) *fetcher {
	u, _ := url.Parse(srv.URL)
	f := &fetcher{
		allowHost:    func(host string) bool { return host == u.Hostname() },
		retryBackoff: time.Millisecond,
	}
	c := *srv.Client()
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return f.validateURL(req.URL)
	}
	f.client = &c
	return f
}

func writePin(t *testing.T, dir string, p pinFile) string {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ffmpeg-pin.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFetchCacheVerifyStageAndClean(t *testing.T) {
	zipBytes, zipHash := buildZip(t, map[string]struct {
		body string
		mode os.FileMode
	}{
		"ffmpeg":           {body: "#!/bin/sh\necho ffmpeg 8.1.4\n", mode: 0o755},
		"COPYING.LGPLv2.1": {body: "LGPL 2.1 text\n"},
		"LICENSE.zlib":     {body: "zlib license text\n"},
		"BUILD_INFO.txt":   {body: "ffmpeg_version=8.1.4\n"},
	})

	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download":
			// Follow a same-host redirect to mimic GitHub release assets.
			http.Redirect(w, r, "/assets/ffmpeg.zip", http.StatusFound)
		case "/assets/ffmpeg.zip":
			hits.Add(1)
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	pinPath := writePin(t, root, pinFile{
		Version:   "8.1.4",
		Release:   "ffmpeg-8.1.4-amdl.1",
		License:   "LGPL-2.1-or-later",
		SourceURL: "https://github.com/AMDL-Web/ffmpeg-builds/releases/tag/ffmpeg-8.1.4-amdl.1",
		Platforms: map[string]platformPin{
			"linux-amd64": {
				Asset:        "ffmpeg-8.1.4-linux-amd64.zip",
				URL:          srv.URL + "/download",
				SHA256:       zipHash,
				Size:         int64(len(zipBytes)),
				Binary:       "ffmpeg",
				LicenseFiles: []string{"COPYING.LGPLv2.1", "LICENSE.zlib", "BUILD_INFO.txt"},
			},
		},
	})
	outDir := filepath.Join(root, "resources")
	cacheDir := filepath.Join(root, "cache")
	f := newTestFetcher(srv)

	if err := run(context.Background(), f, pinPath, "linux/amd64,web,js/wasm", outDir, cacheDir, false, true); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("download hits = %d, want 1", got)
	}

	binPath := filepath.Join(outDir, "linux-amd64", "bin", "ffmpeg")
	fi, err := os.Stat(binPath)
	if err != nil {
		t.Fatalf("staged binary missing: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("staged binary not executable: mode %v", fi.Mode())
	}
	for _, lf := range []string{"COPYING.LGPLv2.1", "LICENSE.zlib", "BUILD_INFO.txt", "SOURCE.txt"} {
		if _, err := os.Stat(filepath.Join(outDir, "linux-amd64", "licenses", "ffmpeg", lf)); err != nil {
			t.Fatalf("missing staged license file %s: %v", lf, err)
		}
	}
	srcTxt, err := os.ReadFile(filepath.Join(outDir, "linux-amd64", "licenses", "ffmpeg", "SOURCE.txt"))
	if err != nil || !strings.Contains(string(srcTxt), "ffmpeg-8.1.4-amdl.1") || !strings.Contains(string(srcTxt), "LGPL-2.1-or-later") {
		t.Fatalf("unexpected SOURCE.txt: %q, err=%v", string(srcTxt), err)
	}

	// Second run reuses the verified cached ZIP without hitting HTTP.
	if err := run(context.Background(), f, pinPath, "linux/amd64", outDir, cacheDir, false, true); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("download hits after cache hit = %d, want 1", got)
	}

	// Corrupting the cache forces a re-download and re-verification.
	cachedZip := filepath.Join(cacheDir, "ffmpeg-8.1.4-linux-amd64.zip")
	if err := os.WriteFile(cachedZip, []byte("corrupted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), f, pinPath, "linux/amd64", outDir, cacheDir, false, true); err != nil {
		t.Fatalf("third run after cache corruption: %v", err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("download hits after corrupt cache = %d, want 2", got)
	}

	// -clean removes staged resources for the target platform.
	if err := run(context.Background(), f, pinPath, "linux/amd64", outDir, cacheDir, true, false); err != nil {
		t.Fatalf("clean run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "linux-amd64")); !os.IsNotExist(err) {
		t.Fatalf("linux-amd64 still present after clean: err=%v", err)
	}
}

func TestFetchRejectsBadChecksumAndDisallowedRedirect(t *testing.T) {
	zipBytes, _ := buildZip(t, map[string]struct {
		body string
		mode os.FileMode
	}{
		"ffmpeg":           {body: "bin"},
		"COPYING.LGPLv2.1": {body: "lgpl"},
		"BUILD_INFO.txt":   {body: "info"},
	})

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad-hash":
			_, _ = w.Write(zipBytes)
		case "/bad-redirect":
			http.Redirect(w, r, "https://evil.example.com/ffmpeg.zip", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	f := newTestFetcher(srv)

	badHashPin := writePin(t, root, pinFile{
		Version:   "8.1.4",
		Release:   "ffmpeg-8.1.4-amdl.1",
		License:   "LGPL-2.1-or-later",
		SourceURL: "https://github.com/AMDL-Web/ffmpeg-builds/releases/tag/ffmpeg-8.1.4-amdl.1",
		Platforms: map[string]platformPin{
			"darwin-arm64": {
				Asset:        "ffmpeg.zip",
				URL:          srv.URL + "/bad-hash",
				SHA256:       strings.Repeat("0", 64),
				Size:         int64(len(zipBytes)),
				Binary:       "ffmpeg",
				LicenseFiles: []string{"COPYING.LGPLv2.1", "BUILD_INFO.txt"},
			},
		},
	})
	if err := run(context.Background(), f, badHashPin, "darwin/arm64", filepath.Join(root, "out1"), filepath.Join(root, "cache1"), false, true); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("bad checksum err = %v, want sha256 mismatch", err)
	}

	badRedirPin := writePin(t, root, pinFile{
		Version:   "8.1.4",
		Release:   "ffmpeg-8.1.4-amdl.1",
		License:   "LGPL-2.1-or-later",
		SourceURL: "https://github.com/AMDL-Web/ffmpeg-builds/releases/tag/ffmpeg-8.1.4-amdl.1",
		Platforms: map[string]platformPin{
			"darwin-arm64": {
				Asset:        "ffmpeg.zip",
				URL:          srv.URL + "/bad-redirect",
				SHA256:       strings.Repeat("a", 64),
				Size:         int64(len(zipBytes)),
				Binary:       "ffmpeg",
				LicenseFiles: []string{"COPYING.LGPLv2.1", "BUILD_INFO.txt"},
			},
		},
	})
	if err := run(context.Background(), f, badRedirPin, "darwin/arm64", filepath.Join(root, "out2"), filepath.Join(root, "cache2"), false, true); err == nil || !strings.Contains(err.Error(), "disallowed host") {
		t.Fatalf("bad redirect err = %v, want disallowed host", err)
	}
}

func TestExtractZipRejectsTraversalSymlinkExtraAndMissing(t *testing.T) {
	pin := pinFile{
		Version:   "8.1.4",
		Release:   "ffmpeg-8.1.4-amdl.1",
		License:   "LGPL-2.1-or-later",
		SourceURL: "https://github.com/AMDL-Web/ffmpeg-builds/releases/tag/ffmpeg-8.1.4-amdl.1",
	}
	plat := platformPin{
		Binary:       "ffmpeg",
		LicenseFiles: []string{"COPYING.LGPLv2.1", "BUILD_INFO.txt"},
	}

	cases := []struct {
		name    string
		entries map[string]struct {
			body string
			mode os.FileMode
		}
		wantErr string
	}{
		{
			name: "traversal",
			entries: map[string]struct {
				body string
				mode os.FileMode
			}{
				"../escape":        {body: "bad"},
				"ffmpeg":           {body: "bin"},
				"COPYING.LGPLv2.1": {body: "lgpl"},
				"BUILD_INFO.txt":   {body: "info"},
			},
			wantErr: "unexpected zip entry path",
		},
		{
			name: "symlink",
			entries: map[string]struct {
				body string
				mode os.FileMode
			}{
				"ffmpeg":           {body: "/bin/sh", mode: os.ModeSymlink | 0o777},
				"COPYING.LGPLv2.1": {body: "lgpl"},
				"BUILD_INFO.txt":   {body: "info"},
			},
			wantErr: "non-regular zip entry",
		},
		{
			name: "extra file",
			entries: map[string]struct {
				body string
				mode os.FileMode
			}{
				"ffmpeg":           {body: "bin"},
				"COPYING.LGPLv2.1": {body: "lgpl"},
				"BUILD_INFO.txt":   {body: "info"},
				"surprise.txt":     {body: "nope"},
			},
			wantErr: "unexpected zip entry",
		},
		{
			name: "missing license",
			entries: map[string]struct {
				body string
				mode os.FileMode
			}{
				"ffmpeg":         {body: "bin"},
				"BUILD_INFO.txt": {body: "info"},
			},
			wantErr: "missing expected zip entry",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := buildZip(t, tc.entries)
			zipPath := filepath.Join(t.TempDir(), "test.zip")
			if err := os.WriteFile(zipPath, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			err := extractZip(zipPath, t.TempDir(), pin, plat)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("extractZip err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestRepoPinFileIsValid(t *testing.T) {
	pinPath := filepath.Join("..", "..", "apps", "desktop", "ffmpeg-pin.json")
	pin, err := loadPin(pinPath)
	if err != nil {
		t.Fatalf("loadPin(%s): %v", pinPath, err)
	}
	f := defaultFetcher()
	for _, target := range []string{"darwin-arm64", "darwin-amd64", "linux-amd64", "windows-amd64"} {
		plat, ok := pin.Platforms[target]
		if !ok {
			t.Fatalf("missing required platform %q in %s", target, pinPath)
		}
		u, err := url.Parse(plat.URL)
		if err != nil {
			t.Fatalf("%s: parse url: %v", target, err)
		}
		if err := f.validateURL(u); err != nil {
			t.Fatalf("%s: url %q rejected: %v", target, plat.URL, err)
		}
	}
}

func TestUnpinnedTargetsFallbackAndUniversalClean(t *testing.T) {
	root := t.TempDir()
	pinPath := filepath.Join("..", "..", "apps", "desktop", "ffmpeg-pin.json")
	outDir := filepath.Join(root, "resources")
	cacheDir := filepath.Join(root, "cache")

	// Seed prior split macOS resource directories as a split build would leave.
	for _, dir := range []string{"darwin-arm64", "darwin-amd64", "linux-arm64"} {
		if err := os.MkdirAll(filepath.Join(outDir, dir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var stderr bytes.Buffer
	f := &fetcher{stderr: &stderr}

	// Non-strict local build skips unpinned linux/arm64 and cleans stale resources.
	if err := run(context.Background(), f, pinPath, "linux/arm64", outDir, cacheDir, false, false); err != nil {
		t.Fatalf("non-strict linux/arm64: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "linux-arm64")); !os.IsNotExist(err) {
		t.Fatalf("stale linux-arm64 dir remained: %v", err)
	}
	if !strings.Contains(stderr.String(), "system FFmpeg fallback") {
		t.Fatalf("stderr = %q, want fallback notice", stderr.String())
	}

	// Strict CI mode rejects unpinned linux/arm64.
	if err := run(context.Background(), f, pinPath, "linux/arm64", outDir, cacheDir, false, true); err == nil || !strings.Contains(err.Error(), "not pinned") {
		t.Fatalf("strict linux/arm64 err = %v, want not pinned", err)
	}

	// Cleaning darwin/universal removes both split macOS directories so MyGo does
	// not try to merge differing BUILD_INFO.txt files.
	if err := run(context.Background(), f, pinPath, "darwin/universal", outDir, cacheDir, true, false); err != nil {
		t.Fatalf("clean darwin/universal: %v", err)
	}
	for _, dir := range []string{"darwin-arm64", "darwin-amd64"} {
		if _, err := os.Stat(filepath.Join(outDir, dir)); !os.IsNotExist(err) {
			t.Fatalf("%s remained after darwin/universal clean: %v", dir, err)
		}
	}
}
