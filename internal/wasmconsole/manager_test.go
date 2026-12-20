package wasmconsole

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amdl/internal/testwait"
)

func writeFakeBundle(t *testing.T, dir, version string, rawWASM []byte) Manifest {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	if _, err := zw.Write(rawWASM); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(rawWASM)
	sumHex := hex.EncodeToString(sum[:])
	short := sumHex[:12]

	m := Manifest{
		SchemaVersion: SchemaVersion,
		Version:       version,
		WASMFile:      "amdl-desktop." + short + ".wasm",
		WASMGzipFile:  "amdl-desktop." + short + ".wasm.gz",
		WASMSha256:    sumHex,
		WASMRawBytes:  int64(len(rawWASM)),
		WASMGzipBytes: int64(gzBuf.Len()),
		LoaderFile:    "wasm_exec.111111111111.js",
		BootJSFile:    "boot.222222222222.js",
		BootCSSFile:   "boot.333333333333.css",
		IconFile:      "icon.444444444444.png",
	}
	files := map[string][]byte{
		"index.html":   []byte("<!doctype html><title>AMDL</title>"),
		m.WASMGzipFile: gzBuf.Bytes(),
		m.LoaderFile:   []byte("// wasm_exec"),
		m.BootJSFile:   []byte("// boot"),
		m.BootCSSFile:  []byte("body{margin:0}"),
		m.IconFile:     []byte{0x89, 'P', 'N', 'G'},
		ManifestName:   mustMarshalJSON(t, m),
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func packTarGz(t *testing.T, srcDir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		body, err := os.ReadFile(filepath.Join(srcDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{
			Name: e.Name(),
			Mode: 0o644,
			Size: int64(len(body)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestHandlerServesGzipAndFallbackAndCSP(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rawWASM := append([]byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00}, bytes.Repeat([]byte("hello-wasm-"), 128)...)
	m := writeFakeBundle(t, dir, "v2.6.0", rawWASM)

	mgr := NewManager(Options{Version: "v2.6.0", CustomDir: dir})
	defer mgr.Close()
	if !mgr.Ready() {
		t.Fatal("expected manager Ready() for valid custom dir")
	}

	h := http.StripPrefix("/wasm", mgr.Handler())

	// 1. index.html carries CSP and no-cache.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /wasm/ = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "'wasm-unsafe-eval'") || strings.Contains(got, "'unsafe-eval'") || !strings.Contains(got, "media-src 'self' https: blob:") {
		t.Fatalf("unexpected CSP: %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("index Cache-Control = %q, want no-cache", got)
	}

	// 2. .wasm with Accept-Encoding: gzip serves pre-compressed gzip stream directly.
	req := httptest.NewRequest(http.MethodGet, "/wasm/"+m.WASMFile, nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET wasm (gzip) = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/wasm" {
		t.Fatalf("Content-Type = %q, want application/wasm", got)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Fatalf("wasm Cache-Control = %q, want immutable", got)
	}
	zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gunzip response: %v", err)
	}
	gotRaw, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || !bytes.Equal(gotRaw, rawWASM) {
		t.Fatalf("decompressed wasm mismatch (err=%v, len=%d)", err, len(gotRaw))
	}

	// 3. .wasm without Accept-Encoding decompresses on the fly.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/"+m.WASMFile, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET wasm (plain) = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("plain Content-Encoding = %q, want empty", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), rawWASM) {
		t.Fatalf("plain wasm body mismatch")
	}

	// 4. manifest.json is not exposed publicly.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/"+ManifestName, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET manifest.json = %d, want 404", rec.Code)
	}
}

func TestCustomDirHotReloadsManifestOnRebuild(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// 1. Start against an initially empty --wasm-dir, then populate later.
	mgr := NewManager(Options{Version: "dev", CustomDir: dir})
	defer mgr.Close()
	h := http.StripPrefix("/wasm", mgr.Handler())
	if mgr.Ready() {
		t.Fatal("expected Ready() = false for empty custom dir")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("empty custom dir GET /wasm/ = %d, want 302", rec.Code)
	}

	rawV1 := append([]byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00}, bytes.Repeat([]byte("version-one!"), 64)...)
	m1 := writeFakeBundle(t, dir, "dev", rawV1)
	if !mgr.Ready() {
		t.Fatal("expected Ready() = true once bundle is written")
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/"+m1.WASMFile, nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), rawV1) {
		t.Fatalf("GET v1 wasm = %d len=%d, want 200 len=%d", rec.Code, rec.Body.Len(), len(rawV1))
	}

	// Capture manifest mtime so we also exercise the same-mtime/same-size fallback path.
	manifestPath := filepath.Join(dir, ManifestName)
	v1Info, err := os.Stat(manifestPath)
	if err != nil {
		t.Fatalf("stat v1 manifest: %v", err)
	}

	// 2. Rebuild in-place with new content hash and remove the old .wasm.gz.
	if err := os.Remove(filepath.Join(dir, m1.WASMGzipFile)); err != nil {
		t.Fatalf("remove v1 wasm.gz: %v", err)
	}
	rawV2 := append([]byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00}, bytes.Repeat([]byte("version-two!"), 64)...)
	m2 := writeFakeBundle(t, dir, "dev", rawV2)
	if m2.WASMFile == m1.WASMFile {
		t.Fatal("expected different hashed wasm filename for v2")
	}
	if err := os.Chtimes(manifestPath, v1Info.ModTime(), v1Info.ModTime()); err != nil {
		t.Fatalf("reset v2 manifest mtime: %v", err)
	}

	// New hashed .wasm must serve 200 without restarting Manager; old hash returns 404.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/"+m2.WASMFile, nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), rawV2) {
		t.Fatalf("GET v2 wasm after in-place rebuild = %d len=%d, want 200 len=%d", rec.Code, rec.Body.Len(), len(rawV2))
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/"+m1.WASMFile, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET stale v1 wasm = %d, want 404", rec.Code)
	}
}

func TestOnDemandInstallAndVersionMismatch(t *testing.T) {
	t.Parallel()
	const ver = "v2.6.0"
	bundleSrc := t.TempDir()
	rawWASM := []byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00, 0x09, 0x08}
	writeFakeBundle(t, bundleSrc, ver, rawWASM)
	archiveBytes := packTarGz(t, bundleSrc)
	sum := sha256.Sum256(archiveBytes)
	archiveName := ArchiveName(ver)
	sumsBody := hex.EncodeToString(sum[:]) + "  " + archiveName + "\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + ver + "/SHA256SUMS":
			_, _ = w.Write([]byte(sumsBody))
		case "/" + ver + "/" + archiveName:
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	managed := filepath.Join(t.TempDir(), "wasm")
	mgr := NewManager(Options{
		Version:    ver,
		ManagedDir: managed,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	defer mgr.Close()

	// Before install: not_installed, and GET /wasm/ redirects to ../console/.
	st := mgr.Status()
	if st.State != StateNotInstalled || !st.CanInstall {
		t.Fatalf("initial status = %+v, want not_installed + can_install", st)
	}
	rec := httptest.NewRecorder()
	http.StripPrefix("/wasm", mgr.Handler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "../console/" {
		t.Fatalf("uninstalled GET /wasm/ = %d loc=%q, want 302 ../console/", rec.Code, rec.Header().Get("Location"))
	}

	// Start on-demand install and wait until ready.
	if _, err := mgr.StartInstall(context.Background()); err != nil {
		t.Fatalf("StartInstall: %v", err)
	}
	st = testwait.Until(t, 5*time.Second, "Wasm bundle installation", mgr.Status, func(s Status) bool {
		return s.State != StateDownloading
	})
	if st.State != StateReady || st.InstalledVersion != ver {
		t.Fatalf("final status = %+v, want ready (%s)", st, ver)
	}

	// Simulate backend upgrade to v2.7.0: old v2.6.0 bundle reports update_available.
	mgrUpgraded := NewManager(Options{
		Version:    "v2.7.0",
		ManagedDir: managed,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	defer mgrUpgraded.Close()
	if st2 := mgrUpgraded.Status(); st2.State != StateUpdateAvailable || st2.InstalledVersion != ver {
		t.Fatalf("upgraded status = %+v, want update_available with installed=%s", st2, ver)
	}
}

func TestIsReleaseVersion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		v    string
		want bool
	}{
		{"v2.6.0", true},
		{"v2.6.0-rc.1", true},
		{"dev", false},
		{"v2.5.4-12-gabcdef0", false},
		{"v2.6.0-dirty", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isReleaseVersion(tc.v); got != tc.want {
			t.Errorf("isReleaseVersion(%q) = %v, want %v", tc.v, got, tc.want)
		}
	}
}

func TestInstallPreservesUnrecognizedCurrentDir(t *testing.T) {
	t.Parallel()
	managed := t.TempDir()
	curDir := filepath.Join(managed, "current")
	if err := os.MkdirAll(curDir, 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(curDir, "important.txt")
	if err := os.WriteFile(foreign, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(Options{
		Version:    "v2.6.0",
		ManagedDir: managed,
		BaseURL:    "http://127.0.0.1:1",
	})
	defer mgr.Close()

	if err := mgr.install(context.Background()); err == nil || !strings.Contains(err.Error(), "unrecognized") {
		t.Fatalf("install over unrecognized dir error = %v, want unrecognized error", err)
	}
	got, err := os.ReadFile(foreign)
	if err != nil || string(got) != "keep me" {
		t.Fatalf("foreign file damaged: data=%q err=%v", got, err)
	}
}

func TestValidateBaseURLRejectsNonLoopbackHTTP(t *testing.T) {
	t.Parallel()
	for _, okURL := range []string{
		DefaultBaseURL,
		"https://mirror.example.com/releases",
		"http://127.0.0.1:8080",
		"http://localhost:8080/dl",
		"http://[::1]:8080",
	} {
		if err := validateBaseURL(okURL); err != nil {
			t.Errorf("validateBaseURL(%q) unexpected error: %v", okURL, err)
		}
	}
	for _, badURL := range []string{
		"http://mirror.example.com/releases",
		"http://192.168.1.10:8080",
		"ftp://mirror.example.com/releases",
	} {
		if err := validateBaseURL(badURL); err == nil {
			t.Errorf("validateBaseURL(%q) = nil, want error", badURL)
		}
	}
}

func TestExtractTarGzRejectsZipSlip(t *testing.T) {
	t.Parallel()
	for _, badEntry := range []string{"../evil.js", "/etc/passwd", `sub\evil.js`, "a/b/c.js"} {
		archivePath := filepath.Join(t.TempDir(), "bad.tar.gz")
		f, err := os.Create(archivePath)
		if err != nil {
			t.Fatal(err)
		}
		zw := gzip.NewWriter(f)
		tw := tar.NewWriter(zw)
		if err := tw.WriteHeader(&tar.Header{Name: badEntry, Mode: 0o644, Size: 4}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte("evil")); err != nil {
			t.Fatal(err)
		}
		_ = tw.Close()
		_ = zw.Close()
		_ = f.Close()

		if err := extractTarGz(archivePath, t.TempDir()); err == nil {
			t.Errorf("extractTarGz(%q) = nil, want error", badEntry)
		}
	}
}

func TestStatusReportsBundleBytesWhenReady(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m := writeFakeBundle(t, dir, "v2.6.0", []byte("\x00asm\x01\x00\x00\x00hello-wasm-payload"))

	mgr := NewManager(Options{Version: "v2.6.0", CustomDir: dir})
	defer mgr.Close()
	st := mgr.Status()
	if st.State != StateReady || st.BundleBytes != m.WASMGzipBytes || st.BundleBytes <= 0 {
		t.Fatalf("Status() = %+v, want State=ready BundleBytes=%d", st, m.WASMGzipBytes)
	}

	// Fallback to os.Stat when manifest omits wasm_gzip_bytes.
	m.WASMGzipBytes = 0
	if err := os.WriteFile(filepath.Join(dir, ManifestName), mustMarshalJSON(t, m), 0o644); err != nil {
		t.Fatal(err)
	}
	st2 := mgr.Status()
	info, err := os.Stat(filepath.Join(dir, m.WASMGzipFile))
	if err != nil {
		t.Fatal(err)
	}
	if st2.BundleBytes != info.Size() {
		t.Fatalf("fallback BundleBytes = %d, want %d", st2.BundleBytes, info.Size())
	}

	// Not installed must report 0 (never fabricate a size).
	uninstalled := NewManager(Options{Version: "v2.6.0", ManagedDir: t.TempDir()})
	defer uninstalled.Close()
	if got := uninstalled.Status().BundleBytes; got != 0 {
		t.Fatalf("not_installed BundleBytes = %d, want 0", got)
	}
}

// A worker loaded from a blob URL is blocked by the console's script
// policy. Only the worker referenced by this bundle should be served.
func TestArtworkWorkerFollowsInstalledBundle(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m := writeFakeBundle(t, dir, "v2.6.0", []byte("wasm"))
	const filename = "artwork.aaaabbbbcccc.js"
	m.ArtworkWorkerFile = filename
	if err := os.WriteFile(filepath.Join(dir, ManifestName), mustMarshalJSON(t, m), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifest(dir); err == nil {
		t.Error("accepted bundle without its worker")
	}
	if err := os.WriteFile(filepath.Join(dir, filename), []byte("self.onmessage = () => {}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyOwnedCurrentDir(dir); err != nil {
		t.Error(err)
	}
	mgr := NewManager(Options{Version: m.Version, CustomDir: dir})
	defer mgr.Close()
	for _, name := range []string{filename, "artwork.000000000000.js"} {
		rec := httptest.NewRecorder()
		mgr.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/"+name, nil))
		if name == filename {
			if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
				t.Errorf("worker: %d %s", rec.Code, rec.Header().Get("Content-Type"))
			}
		} else if rec.Code != http.StatusNotFound {
			t.Errorf("unknown worker returned %d", rec.Code)
		}
	}
}
