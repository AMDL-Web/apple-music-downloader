// Package wasmconsole manages and serves the optional Beta WebAssembly
// console (the MyGo desktop UI compiled for js/wasm) under /wasm/.
//
// The bundle lives outside the amdl binary: either in an explicit directory
// (--wasm-dir / AMDL_WASM_DIR) or downloaded on demand into the backend's data
// directory the first time a user enables it from the classic web console.
package wasmconsole

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// SchemaVersion is the bundle manifest format version supported by this build.
const SchemaVersion = 1

// ManifestName is the metadata filename written at the root of a WASM bundle.
const ManifestName = "manifest.json"

// Manifest describes a built WASM console bundle on disk.
type Manifest struct {
	SchemaVersion        int    `json:"schema_version"`
	Version              string `json:"version"`
	Commit               string `json:"commit,omitempty"`
	BuildDate            string `json:"build_date,omitempty"`
	WASMFile             string `json:"wasm_file"`
	WASMGzipFile         string `json:"wasm_gzip_file"`
	WASMBrotli           string `json:"wasm_brotli_file,omitempty"`
	WASMSha256           string `json:"wasm_sha256,omitempty"`
	WASMRawBytes         int64  `json:"wasm_raw_bytes,omitempty"`
	WASMGzipBytes        int64  `json:"wasm_gzip_bytes,omitempty"`
	LoaderFile           string `json:"loader_file"`
	BootJSFile           string `json:"boot_js_file"`
	BootCSSFile          string `json:"boot_css_file"`
	BrowserFSFile        string `json:"browser_fs_file,omitempty"`
	BackendWorkerFile    string `json:"backend_worker_file,omitempty"`
	BackendWASMFile      string `json:"backend_wasm_file,omitempty"`
	BackendWASMGzipFile  string `json:"backend_wasm_gzip_file,omitempty"`
	BackendWASMBrotli    string `json:"backend_wasm_brotli_file,omitempty"`
	BackendWASMSha256    string `json:"backend_wasm_sha256,omitempty"`
	BackendWASMRawBytes  int64  `json:"backend_wasm_raw_bytes,omitempty"`
	BackendWASMGzipBytes int64  `json:"backend_wasm_gzip_bytes,omitempty"`
	ArtworkWorkerFile    string `json:"artwork_worker_file,omitempty"`
	WorkletJSFile        string `json:"worklet_js_file,omitempty"`
	IconFile             string `json:"icon_file,omitempty"`
}

// LoadManifest reads and validates manifest.json from dir, confirming that
// every referenced asset exists as a regular file inside dir.
func LoadManifest(dir string) (Manifest, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse %s: %w", ManifestName, err)
	}
	if err := m.Validate(dir); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Validate checks manifest fields and confirms referenced files exist in dir.
func (m Manifest) Validate(dir string) error {
	if m.SchemaVersion != SchemaVersion {
		return fmt.Errorf("unsupported wasm bundle schema_version %d (want %d)", m.SchemaVersion, SchemaVersion)
	}
	required := []struct {
		field string
		name  string
	}{
		{"wasm_file", m.WASMFile},
		{"wasm_gzip_file", m.WASMGzipFile},
		{"loader_file", m.LoaderFile},
		{"boot_js_file", m.BootJSFile},
		{"boot_css_file", m.BootCSSFile},
	}
	for _, r := range required {
		if !isSafeAssetName(r.name) {
			return fmt.Errorf("invalid %s %q", r.field, r.name)
		}
	}
	if m.WASMBrotli != "" && !isSafeAssetName(m.WASMBrotli) {
		return fmt.Errorf("invalid wasm_brotli_file %q", m.WASMBrotli)
	}
	if m.BrowserFSFile != "" && !isSafeAssetName(m.BrowserFSFile) {
		return fmt.Errorf("invalid browser_fs_file %q", m.BrowserFSFile)
	}
	if m.BackendWorkerFile != "" && !isSafeAssetName(m.BackendWorkerFile) {
		return fmt.Errorf("invalid backend_worker_file %q", m.BackendWorkerFile)
	}
	if m.BackendWASMFile != "" && !isSafeAssetName(m.BackendWASMFile) {
		return fmt.Errorf("invalid backend_wasm_file %q", m.BackendWASMFile)
	}
	if m.BackendWASMGzipFile != "" && !isSafeAssetName(m.BackendWASMGzipFile) {
		return fmt.Errorf("invalid backend_wasm_gzip_file %q", m.BackendWASMGzipFile)
	}
	if m.BackendWASMBrotli != "" && !isSafeAssetName(m.BackendWASMBrotli) {
		return fmt.Errorf("invalid backend_wasm_brotli_file %q", m.BackendWASMBrotli)
	}
	if m.ArtworkWorkerFile != "" && !isSafeAssetName(m.ArtworkWorkerFile) {
		return fmt.Errorf("invalid artwork_worker_file %q", m.ArtworkWorkerFile)
	}
	if m.WorkletJSFile != "" && !isSafeAssetName(m.WorkletJSFile) {
		return fmt.Errorf("invalid worklet_js_file %q", m.WorkletJSFile)
	}
	if m.IconFile != "" && !isSafeAssetName(m.IconFile) {
		return fmt.Errorf("invalid icon_file %q", m.IconFile)
	}
	if dir == "" {
		return nil
	}
	files := []string{"index.html", m.WASMGzipFile, m.LoaderFile, m.BootJSFile, m.BootCSSFile}
	if m.BrowserFSFile != "" {
		files = append(files, m.BrowserFSFile)
	}
	if m.BackendWorkerFile != "" {
		files = append(files, m.BackendWorkerFile)
	}
	if m.BackendWASMGzipFile != "" {
		files = append(files, m.BackendWASMGzipFile)
	}
	if m.BackendWASMBrotli != "" {
		files = append(files, m.BackendWASMBrotli)
	}
	if m.ArtworkWorkerFile != "" {
		files = append(files, m.ArtworkWorkerFile)
	}
	if m.WorkletJSFile != "" {
		files = append(files, m.WorkletJSFile)
	}
	if m.WASMBrotli != "" {
		files = append(files, m.WASMBrotli)
	}
	if m.IconFile != "" {
		files = append(files, m.IconFile)
	}
	for _, f := range files {
		info, err := os.Stat(filepath.Join(dir, f))
		if err != nil {
			return fmt.Errorf("missing bundle file %s: %w", f, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("bundle entry %s is not a regular file", f)
		}
	}
	return nil
}

// isSafeAssetName ensures a manifest filename is a flat, clean relative file
// name inside the bundle directory with no path separators or traversal.
func isSafeAssetName(name string) bool {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return false
	}
	return fs.ValidPath(name)
}

// ArchiveName returns the release archive filename for version.
func ArchiveName(version string) string {
	return "amdl-wasm_" + version + ".tar.gz"
}
