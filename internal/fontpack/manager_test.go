package fontpack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testAssets() ([]Asset, map[string][]byte) {
	files := map[string][]byte{
		"IBMPlexSansSC-Regular.woff2": []byte("fake-sc-regular-woff2-bytes"),
		"IBMPlexSansJP-Regular.woff2": []byte("fake-jp-regular-woff2-bytes"),
		LicenseFileName:               []byte("Copyright IBM Corp. SIL OFL 1.1\n"),
	}
	makeAsset := func(name, family, weight string) Asset {
		b := files[name]
		sum := sha256.Sum256(b)
		return Asset{
			Name:        name,
			Family:      family,
			WeightRange: weight,
			Size:        int64(len(b)),
			SHA256:      hex.EncodeToString(sum[:]),
		}
	}
	return []Asset{
		makeAsset("IBMPlexSansSC-Regular.woff2", FamilySC, "100 450"),
		makeAsset("IBMPlexSansJP-Regular.woff2", FamilyJP, "100 450"),
		makeAsset(LicenseFileName, "", ""),
	}, files
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

func TestInstallServeAndUninstall(t *testing.T) {
	t.Parallel()
	assets, files := testAssets()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		body, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	var mu sync.Mutex
	var states []State
	mgr := NewManager(Options{
		Format:     FormatWOFF2,
		ManagedDir: t.TempDir(),
		Assets:     assets,
		BaseURLs:   []string{srv.URL},
		HTTPClient: srv.Client(),
		OnChange: func(st Status) {
			mu.Lock()
			states = append(states, st.State)
			mu.Unlock()
		},
	})
	defer mgr.Close()

	if st := mgr.Status(); st.State != StateNotInstalled || !st.CanInstall {
		t.Fatalf("initial status = %+v, want not_installed", st)
	}

	h := http.StripPrefix("/wasm/fonts", mgr.Handler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/fonts/"+StylesheetName, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET stylesheet before install = %d, want 404", rec.Code)
	}

	// Concurrent StartInstall calls are idempotent.
	if _, err := mgr.StartInstall(context.Background()); err != nil {
		t.Fatalf("StartInstall 1: %v", err)
	}
	if _, err := mgr.StartInstall(context.Background()); err != nil {
		t.Fatalf("StartInstall 2: %v", err)
	}
	waitUntil(t, func() bool { return mgr.Status().State == StateReady })

	st := mgr.Status()
	if !mgr.Ready() || st.InstalledBytes != st.TotalBytes || st.FilesReady != len(assets) {
		t.Fatalf("ready status = %+v", st)
	}

	// LoadFaces returns only font files (excludes LICENSE.txt).
	faces, err := mgr.LoadFaces()
	if err != nil {
		t.Fatalf("LoadFaces: %v", err)
	}
	if len(faces) != 2 || faces[0].Family != FamilySC || faces[1].Family != FamilyJP {
		t.Fatalf("LoadFaces = %+v", faces)
	}

	// Stylesheet and WOFF2 asset serving + immutable headers + CJK metric overrides.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/fonts/"+StylesheetName, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), FamilySC) || !strings.Contains(rec.Body.String(), "line-gap-override: 0%") {
		t.Fatalf("GET stylesheet = %d body=%q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Fatalf("stylesheet Content-Type = %q", ct)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/fonts/IBMPlexSansSC-Regular.woff2", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != string(files["IBMPlexSansSC-Regular.woff2"]) {
		t.Fatalf("GET woff2 = %d body=%q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "font/woff2" {
		t.Fatalf("woff2 Content-Type = %q, want font/woff2", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("woff2 Cache-Control = %q", cc)
	}

	// Path traversal and unknown files return 404.
	for _, bad := range []string{"/wasm/fonts/../manifest.json", "/wasm/fonts/manifest.json", "/wasm/fonts/other.woff2"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, bad, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", bad, rec.Code)
		}
	}

	// Re-opening a fresh Manager on the same directory finds the verified pack.
	mgr2 := NewManager(Options{
		Format:     FormatWOFF2,
		ManagedDir: mgr.managedDir,
		Assets:     assets,
	})
	defer mgr2.Close()
	if !mgr2.Ready() {
		t.Fatalf("reopened manager not ready: %+v", mgr2.Status())
	}

	// Uninstall removes the pack cleanly.
	afterDel, err := mgr.Uninstall()
	if err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if afterDel.State != StateNotInstalled || mgr.Ready() {
		t.Fatalf("after Uninstall: %+v", afterDel)
	}

	mu.Lock()
	gotStates := append([]State(nil), states...)
	mu.Unlock()
	if len(gotStates) == 0 {
		t.Fatal("expected OnChange callbacks")
	}
}

func TestInstallFallsBackToSecondMirrorAndRejectsCorruptSHA(t *testing.T) {
	t.Parallel()
	assets, files := testAssets()

	badMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "mirror down", http.StatusBadGateway)
	}))
	defer badMirror.Close()

	goodMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		_, _ = w.Write(files[name])
	}))
	defer goodMirror.Close()

	mgr := NewManager(Options{
		Format:     FormatWOFF2,
		ManagedDir: t.TempDir(),
		Assets:     assets,
		BaseURLs:   []string{badMirror.URL, goodMirror.URL},
		HTTPClient: goodMirror.Client(),
	})
	defer mgr.Close()

	if _, err := mgr.StartInstall(context.Background()); err != nil {
		t.Fatalf("StartInstall: %v", err)
	}
	waitUntil(t, func() bool { return mgr.Status().State == StateReady })

	// Now verify a tampered payload (same size, wrong bytes) is rejected.
	corruptMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		b := append([]byte(nil), files[name]...)
		if len(b) > 0 {
			b[0] ^= 0xff
		}
		_, _ = w.Write(b)
	}))
	defer corruptMirror.Close()

	badMgr := NewManager(Options{
		Format:     FormatWOFF2,
		ManagedDir: t.TempDir(),
		Assets:     assets,
		BaseURLs:   []string{corruptMirror.URL},
		HTTPClient: corruptMirror.Client(),
	})
	defer badMgr.Close()

	if _, err := badMgr.StartInstall(context.Background()); err != nil {
		t.Fatalf("StartInstall corrupt: %v", err)
	}
	waitUntil(t, func() bool { return badMgr.Status().State == StateError })
	if !strings.Contains(badMgr.Status().Error, "sha256 mismatch") {
		t.Fatalf("unexpected error = %q", badMgr.Status().Error)
	}
	if badMgr.Ready() {
		t.Fatal("corrupt manager must not become ready")
	}
}

func TestRefusesUnmanagedDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cur := filepath.Join(dir, "current")
	if err := os.MkdirAll(cur, 0o755); err != nil {
		t.Fatal(err)
	}
	assets, _ := testAssets()
	mgr := NewManager(Options{
		Format:     FormatOTF,
		ManagedDir: dir,
		Assets:     assets,
	})
	defer mgr.Close()

	if _, err := mgr.Uninstall(); err == nil || !strings.Contains(err.Error(), "unmanaged") {
		t.Fatalf("Uninstall unmanaged = %v, want unmanaged error", err)
	}
}
