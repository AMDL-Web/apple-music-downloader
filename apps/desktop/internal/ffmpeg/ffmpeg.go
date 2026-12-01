// Package ffmpeg finds and installs the ffmpeg binary the desktop app runs:
// the embedded backend remuxes and verifies every track with it, and the
// motion-cover player decodes animated covers with it.
package ffmpeg

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	localffmpeg "amdl/internal/local/ffmpeg"
	"amdl/internal/sysproc"
)

// Source says where an ffmpeg was found.
type Source int

// Sources, in the order Find tries them.
const (
	// Override is the path the settings name.
	Override Source = iota
	// Bundled is the build the app ships among its resources, at
	// bin/ffmpeg (bin\ffmpeg.exe on Windows).
	Bundled
	// Managed is the minimal LGPL build downloaded into the user data
	// directory by the app.
	Managed
	// System is the ffmpeg on PATH or, failing that, in a package
	// manager's directory (packageDirs).
	System
)

func (s Source) String() string {
	return [...]string{"settings", "built in", "downloaded", "system"}[s]
}

// ErrNotFound is returned when no ffmpeg can be found.
var ErrNotFound = errors.New("ffmpeg not found: none in the app's resources, managed downloads, or on PATH")

// packageDirs are where package managers install ffmpeg (Homebrew on Apple
// silicon and on Intel, MacPorts; winget's links), tried after PATH: an app
// opened from Finder gets launchd's PATH, /usr/bin:/bin:/usr/sbin:/sbin,
// which holds none of them, and a running app keeps the PATH it started
// with after winget adds to it.
var packageDirs = map[string][]string{
	"darwin":  {"/opt/homebrew/bin", "/usr/local/bin", "/opt/local/bin"},
	"windows": {filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Links")},
}[runtime.GOOS]

// Find returns the ffmpeg to run: override when it is set, else the bundled
// one under resources, else the app-managed download under dataDir, else the
// one on PATH or in packageDirs. An override that does not exist is an error
// rather than a reason to fall back, so a mistyped path in the settings shows
// instead of quietly running another build.
func Find(override, resources, dataDir string) (string, Source, error) {
	if override != "" {
		path, err := exec.LookPath(override)
		if err != nil {
			return "", Override, err
		}
		return path, Override, nil
	}
	if resources != "" {
		path := filepath.Join(resources, "bin", localffmpeg.BinaryName(runtime.GOOS))
		if fi, err := os.Stat(path); err == nil && !fi.IsDir() {
			return path, Bundled, nil
		}
	}
	if path, _, ok := localffmpeg.Current(dataDir); ok {
		return path, Managed, nil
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

// InstalledRecord returns the active app-managed FFmpeg metadata under dataDir.
func InstalledRecord(dataDir string) (localffmpeg.Record, bool) {
	_, rec, ok := localffmpeg.Current(dataDir)
	return rec, ok
}

// RecommendedMajor is the oldest FFmpeg major version AMDL recommends
// (matching internal/media.RecommendedFFmpegMajor).
const RecommendedMajor = 8

// versionTimeout bounds ffmpeg -version.
const versionTimeout = 10 * time.Second

// Version runs path -version and returns the parsed version string (such as
// "8.1.4"), or an error when execution fails or the output cannot be parsed.
func Version(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-version")
	sysproc.NoConsole(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	v := ParseVersion(string(out))
	if v == "" {
		return "", errors.New("could not parse ffmpeg version output")
	}
	return v, nil
}

// ParseVersion reads "ffmpeg version 8.1.4 Copyright …" and returns the third
// whitespace-delimited token, or "" when the header does not match.
func ParseVersion(out string) string {
	line, _, _ := strings.Cut(out, "\n")
	if f := strings.Fields(line); len(f) >= 3 && f[1] == "version" {
		return f[2]
	}
	return ""
}

// Outdated reports whether version is a numeric version older than
// RecommendedMajor.
func Outdated(version string) bool {
	digits := version
	if i := strings.IndexFunc(version, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		digits = version[:i]
	}
	major, err := strconv.Atoi(digits)
	return err == nil && major < RecommendedMajor
}
