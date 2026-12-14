package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"amdl/internal/wasmconsole"
)

func sampleBundleFiles(t *testing.T, ver, hash string) map[string][]byte {
	t.Helper()
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00})
	_ = zw.Close()

	m := wasmconsole.Manifest{
		SchemaVersion: 1,
		Version:       ver,
		WASMFile:      "amdl-desktop." + hash + ".wasm",
		WASMGzipFile:  "amdl-desktop." + hash + ".wasm.gz",
		LoaderFile:    "wasm_exec." + hash + ".js",
		BootJSFile:    "boot." + hash + ".js",
		BootCSSFile:   "boot." + hash + ".css",
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{
		"index.html":             []byte("<!doctype html>"),
		wasmconsole.ManifestName: raw,
		m.WASMGzipFile:           gz.Bytes(),
		m.LoaderFile:             []byte("// loader"),
		m.BootJSFile:             []byte("// boot"),
		m.BootCSSFile:            []byte("body{}"),
	}
}

func TestPublishBundleDirPreservesUnrelatedFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishBundleDir(dir, sampleBundleFiles(t, "v2.6.0", "111111111111")); err == nil {
		t.Fatalf("publishBundleDir over non-bundle dir = nil, want error")
	}
	got, err := os.ReadFile(keep)
	if err != nil || string(got) != "precious" {
		t.Fatalf("unrelated file altered: got=%q err=%v", got, err)
	}
}

func TestPublishBundleDirRejectsWorkingDir(t *testing.T) {
	t.Parallel()
	if err := verifyOwnedOutputDir("."); err == nil {
		t.Fatalf("verifyOwnedOutputDir(\".\") = nil, want error")
	}
}

func TestPublishBundleDirReplacesOwnedBundle(t *testing.T) {
	t.Parallel()
	outDir := filepath.Join(t.TempDir(), "wasm")
	v1 := sampleBundleFiles(t, "v2.6.0", "111111111111")
	if err := publishBundleDir(outDir, v1); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	v2 := sampleBundleFiles(t, "v2.7.0", "222222222222")
	if err := publishBundleDir(outDir, v2); err != nil {
		t.Fatalf("second publish over owned dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "boot.111111111111.js")); !os.IsNotExist(err) {
		t.Fatalf("stale v1 file still present: err=%v", err)
	}
	if m, err := wasmconsole.LoadManifest(outDir); err != nil || m.Version != "v2.7.0" {
		t.Fatalf("loaded manifest = %+v, err=%v", m, err)
	}
}
