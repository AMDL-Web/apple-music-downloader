// Package localffmpeg manages the on-disk layout and resolution of AMDL's
// app-managed FFmpeg binary under the shared user data directory. It uses only
// the Go standard library so both the CLI/server and the desktop app's browser
// (WASM) build can import it.
package localffmpeg

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	// DirName is the subdirectory under the user data directory that holds
	// app-managed FFmpeg installations.
	DirName = "ffmpeg"
	// InstalledFile records the active managed FFmpeg version and relative path.
	InstalledFile = "installed.json"
	// VersionsDir holds immutable per-release unpacked directories.
	VersionsDir = "versions"
	// DownloadsDir holds resumable partial archive downloads.
	DownloadsDir = "downloads"
	// LockFile serializes writes to DirName across processes.
	LockFile = "install.lock"
)

// Record describes the currently activated app-managed FFmpeg binary.
type Record struct {
	Version     string    `json:"version"`
	Tag         string    `json:"tag"`
	Platform    string    `json:"platform"`
	SHA256      string    `json:"sha256"`
	RelPath     string    `json:"rel_path"`
	InstalledAt time.Time `json:"installed_at"`
}

// Dir returns the managed FFmpeg root under dataDir, or "" when dataDir is empty.
func Dir(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, DirName)
}

// BinaryName returns the platform FFmpeg executable name.
func BinaryName(goos string) string {
	if goos == "windows" {
		return "ffmpeg.exe"
	}
	return "ffmpeg"
}

// SafeJoinUnder joins a slash-separated relative path under base and reports
// whether the cleaned absolute target stays strictly beneath base.
func SafeJoinUnder(base, relSlash string) (string, bool) {
	if base == "" || relSlash == "" {
		return "", false
	}
	norm := strings.ReplaceAll(relSlash, "\\", "/")
	if strings.HasPrefix(norm, "/") || strings.Contains(norm, ":") {
		return "", false
	}
	cleaned := path.Clean(strings.TrimPrefix(norm, "./"))
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	rel := filepath.FromSlash(cleaned)
	if !filepath.IsLocal(rel) {
		return "", false
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return "", false
	}
	absBase = filepath.Clean(absBase)
	target := filepath.Clean(filepath.Join(absBase, rel))
	if !pathHasDirPrefix(target, absBase) {
		return "", false
	}
	return target, true
}

// IsUnderDir reports whether p lies strictly inside dir.
func IsUnderDir(p, dir string) bool {
	if p == "" || dir == "" {
		return false
	}
	absP, err1 := filepath.Abs(p)
	absDir, err2 := filepath.Abs(dir)
	if err1 != nil || err2 != nil {
		return false
	}
	return pathHasDirPrefix(filepath.Clean(absP), filepath.Clean(absDir))
}

func pathHasDirPrefix(target, base string) bool {
	prefix := base + string(os.PathSeparator)
	if runtime.GOOS == "windows" {
		return strings.HasPrefix(strings.ToLower(target), strings.ToLower(prefix))
	}
	return strings.HasPrefix(target, prefix)
}

// Current returns the active managed FFmpeg binary path and metadata under
// dataDir when installed.json is valid and its target file exists.
func Current(dataDir string) (string, Record, bool) {
	dir := Dir(dataDir)
	if dir == "" {
		return "", Record{}, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, InstalledFile))
	if err != nil {
		return "", Record{}, false
	}
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return "", Record{}, false
	}
	if rec.Version == "" || rec.RelPath == "" {
		return "", Record{}, false
	}
	abs, ok := SafeJoinUnder(dir, rec.RelPath)
	if !ok {
		return "", Record{}, false
	}
	fi, err := os.Stat(abs)
	if err != nil || fi.IsDir() {
		return "", Record{}, false
	}
	return abs, rec, true
}

// WriteRecord atomically publishes rec as the active managed FFmpeg record.
func WriteRecord(dataDir string, rec Record) error {
	dir := Dir(dataDir)
	if dir == "" {
		return errors.New("empty data directory")
	}
	if rec.Version == "" {
		return errors.New("managed ffmpeg record missing version")
	}
	if _, ok := SafeJoinUnder(dir, rec.RelPath); !ok {
		return fmt.Errorf("unsafe managed ffmpeg rel_path %q", rec.RelPath)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dst := filepath.Join(dir, InstalledFile)
	tmp, err := os.CreateTemp(dir, ".installed-*.json")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, dst)
}

// Resolve finds the ffmpeg executable for a local backend or CLI command.
//
// Explicit non-default tools.ffmpeg values win over managed FFmpeg so user
// overrides are respected. When configured is empty, "ffmpeg" (the default),
// or a stale path inside dataDir's managed ffmpeg directory whose file is gone,
// Resolve checks the active managed binary first and then falls back to PATH.
func Resolve(dataDir, configured string, lookPath func(string) (string, error)) (path string, managed bool, err error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	managedDir := Dir(dataDir)
	if configured != "" && configured != "ffmpeg" {
		p, lerr := lookPath(configured)
		if lerr == nil {
			return p, IsUnderDir(p, managedDir), nil
		}
		if !IsUnderDir(configured, managedDir) {
			return "", false, lerr
		}
		// A previously written managed path disappeared; fall back cleanly.
	}
	if p, _, ok := Current(dataDir); ok {
		return p, true, nil
	}
	p, lerr := lookPath("ffmpeg")
	if lerr != nil {
		return "", false, lerr
	}
	return p, false, nil
}
