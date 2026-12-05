// Package ffmpeg finds an optional ffmpeg binary for the embedded backend
// (used only when download.integrity_mode is set to full or for rare fallback
// containers).
package ffmpeg

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Source says where an optional ffmpeg was found.
type Source int

// Sources, in the order Find tries them.
const (
	// Override is the path the settings name.
	Override Source = iota
	// System is the ffmpeg on PATH or, failing that, in a package
	// manager's directory (packageDirs).
	System
)

func (s Source) String() string {
	return [...]string{"settings", "system"}[s]
}

// ErrNotFound is returned when no optional ffmpeg can be found.
var ErrNotFound = errors.New("ffmpeg not found on PATH")

// packageDirs are where package managers install ffmpeg (Homebrew on Apple
// silicon and on Intel, MacPorts; winget's links), tried after PATH: an app
// opened from Finder gets launchd's PATH, /usr/bin:/bin:/usr/sbin:/sbin,
// which holds none of them, and a running app keeps the PATH it started
// with after winget adds to it.
var packageDirs = map[string][]string{
	"darwin":  {"/opt/homebrew/bin", "/usr/local/bin", "/opt/local/bin"},
	"windows": {filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links")},
}[runtime.GOOS]

// Find returns an optional ffmpeg binary: override when it is set, else the
// one on PATH or in packageDirs. An override that does not exist is an error
// rather than a reason to fall back, so a mistyped path in the settings shows
// instead of quietly running another build.
func Find(override string) (string, Source, error) {
	if override != "" {
		path, err := exec.LookPath(override)
		if err != nil {
			return "", Override, err
		}
		return path, Override, nil
	}
	if path, err := exec.LookPath("ffmpeg"); err == nil {
		return path, System, nil
	}
	for _, dir := range packageDirs {
		if path, err := exec.LookPath(filepath.Join(dir, "ffmpeg")); err == nil {
			return path, System, nil
		}
	}
	return "", System, ErrNotFound
}
