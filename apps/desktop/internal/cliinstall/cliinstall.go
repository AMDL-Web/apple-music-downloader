// Package cliinstall wires the desktop app's bundled `amdl` command-line tool
// into the user's PATH on macOS, Linux, and Windows, and reports conflicts or
// shadowing without silently overwriting external installations.
package cliinstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// State describes the installation state of the desktop app's `amdl` CLI.
type State int

const (
	// StateUnavailable means the current environment cannot install the CLI
	// (browser WASM, macOS App Translocation, or a Windows dev build without
	// the bundled bin/amdl.exe stub).
	StateUnavailable State = iota
	// StateNotInstalled means the CLI is ready to be installed into PATH.
	StateNotInstalled
	// StateInstalled means the CLI is installed and active as `amdl` on PATH.
	StateInstalled
	// StateNeedsPath means the CLI symlink was installed into a user directory
	// (such as ~/.local/bin) that is not currently present in PATH.
	StateNeedsPath
	// StateShadowed means this app's CLI is installed, but another `amdl`
	// executable earlier in PATH (for example /opt/homebrew/bin/amdl) takes
	// precedence.
	StateShadowed
	// StateConflict means TargetPath already exists and points to a different
	// binary or external symlink not owned by this app.
	StateConflict
)

// Reason codes for StateUnavailable.
const (
	ReasonUnsupported  = "unsupported"
	ReasonTranslocated = "translocated"
	ReasonMissingStub  = "missing_stub"
)

// ErrCanceled is returned when the user dismisses a native privilege prompt
// (such as the macOS Touch ID / administrator password dialog).
var ErrCanceled = errors.New("canceled by user")

// Status is a snapshot of the CLI installation state.
type Status struct {
	State          State
	Reason         string
	TargetPath     string
	ActivePath     string
	SourcePath     string
	PathDir        string
	NeedsElevation bool
}

// Installed reports whether this app currently owns an installed CLI entry
// (even if PATH order shadows it or the directory is not yet on PATH).
func (s Status) Installed() bool {
	return s.State == StateInstalled || s.State == StateNeedsPath || s.State == StateShadowed
}

// Check inspects the current machine and returns the CLI installation status.
func Check() Status { return checkPlatform() }

// Install installs the CLI command into PATH. When TargetPath is occupied by
// an external binary or symlink (StateConflict), Install refuses to overwrite
// it unless force is true.
func Install(force bool) (Status, error) { return installPlatform(force) }

// Uninstall removes the CLI entry installed by this app. It never deletes an
// external binary or symlink owned by another installation.
func Uninstall() (Status, error) { return uninstallPlatform() }

func normalizePathEntry(dir string, caseInsensitive bool) string {
	dir = strings.TrimSpace(dir)
	dir = strings.Trim(dir, `"`)
	if dir == "" {
		return ""
	}
	if caseInsensitive {
		// Normalize Windows separators consistently even when unit-tested on Unix.
		clean := strings.ReplaceAll(dir, "/", `\`)
		for strings.Contains(clean, `\\`) {
			// Preserve UNC prefix (\\server\share) while collapsing inner repeats.
			if strings.HasPrefix(clean, `\\`) {
				clean = `\\` + strings.ReplaceAll(clean[2:], `\\`, `\`)
				break
			}
			clean = strings.ReplaceAll(clean, `\\`, `\`)
		}
		if len(clean) > 1 && strings.HasSuffix(clean, `\`) && !(len(clean) == 3 && clean[1] == ':') {
			clean = strings.TrimRight(clean, `\`)
		}
		return strings.ToLower(clean)
	}
	clean := filepath.Clean(dir)
	if len(clean) > 1 && strings.HasSuffix(clean, "/") {
		clean = strings.TrimRight(clean, "/")
	}
	return clean
}

func pathListContainsDir(pathEnv, dir, sep string, caseInsensitive bool) bool {
	want := normalizePathEntry(dir, caseInsensitive)
	if want == "" {
		return false
	}
	for _, entry := range strings.Split(pathEnv, sep) {
		if normalizePathEntry(entry, caseInsensitive) == want {
			return true
		}
	}
	return false
}

func appendDirToPath(pathEnv, dir, sep string, caseInsensitive bool) (string, bool) {
	if pathListContainsDir(pathEnv, dir, sep, caseInsensitive) {
		return pathEnv, false
	}
	trimmed := strings.TrimRight(pathEnv, sep)
	if trimmed == "" {
		return dir, true
	}
	return trimmed + sep + dir, true
}

func removeDirFromPath(pathEnv, dir, sep string, caseInsensitive bool) (string, bool) {
	want := normalizePathEntry(dir, caseInsensitive)
	if want == "" {
		return pathEnv, false
	}
	parts := strings.Split(pathEnv, sep)
	kept := make([]string, 0, len(parts))
	removed := false
	for _, entry := range parts {
		if normalizePathEntry(entry, caseInsensitive) == want {
			removed = true
			continue
		}
		if entry != "" {
			kept = append(kept, entry)
		}
	}
	if !removed {
		return pathEnv, false
	}
	return strings.Join(kept, sep), true
}

func sameFileOrPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	if errA == nil && errB == nil && os.SameFile(ia, ib) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && filepath.Clean(ra) == filepath.Clean(rb)
}
