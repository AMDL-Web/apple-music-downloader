//go:build darwin || linux

package cliinstall

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type unixEnv struct {
	goos        string
	sourcePath  string
	homeDir     string
	pathEnv     string
	lookPath    func(string) (string, error)
	canWriteDir func(string) bool
	elevate     func(shellCmd string) error
}

func (u unixEnv) targetDir() string {
	if u.goos == "darwin" {
		// If the user runs AMDL.app from their personal ~/Applications folder,
		// avoid pointing the system-wide /usr/local/bin at a private home path.
		if u.homeDir != "" {
			userApps := filepath.Clean(filepath.Join(u.homeDir, "Applications")) + string(filepath.Separator)
			if strings.HasPrefix(filepath.Clean(u.sourcePath), userApps) {
				return filepath.Join(u.homeDir, ".local", "bin")
			}
		}
		return "/usr/local/bin"
	}
	if u.homeDir == "" {
		return ""
	}
	return filepath.Join(u.homeDir, ".local", "bin")
}

func (u unixEnv) isTranslocated() bool {
	return u.goos == "darwin" && strings.Contains(u.sourcePath, "/AppTranslocation/")
}

func (u unixEnv) check() Status {
	if u.sourcePath == "" {
		return Status{State: StateUnavailable, Reason: ReasonUnsupported}
	}
	if u.isTranslocated() {
		return Status{State: StateUnavailable, Reason: ReasonTranslocated, SourcePath: u.sourcePath}
	}
	dir := u.targetDir()
	if dir == "" {
		return Status{State: StateUnavailable, Reason: ReasonUnsupported, SourcePath: u.sourcePath}
	}
	target := filepath.Join(dir, "amdl")
	needsElev := u.goos == "darwin" && dir == "/usr/local/bin" && !u.canWriteDir(dir)
	st := Status{
		TargetPath:     target,
		SourcePath:     u.sourcePath,
		NeedsElevation: needsElev,
	}

	fi, err := os.Lstat(target)
	switch {
	case errors.Is(err, os.ErrNotExist):
		st.State = StateNotInstalled
		if active := u.activeLookPath(); active != "" && !sameFileOrPath(active, u.sourcePath) {
			st.ActivePath = active
		}
		return st
	case err != nil:
		// If we cannot stat the target (for example, restricted parent dir),
		// treat as not installed so the user can still attempt installation.
		st.State = StateNotInstalled
		return st
	}

	owned := false
	if fi.Mode()&os.ModeSymlink != 0 {
		if dest, err := os.Readlink(target); err == nil {
			if !filepath.IsAbs(dest) {
				dest = filepath.Join(filepath.Dir(target), dest)
			}
			owned = sameFileOrPath(dest, u.sourcePath)
		}
	}
	if !owned {
		st.State = StateConflict
		st.ActivePath = target
		return st
	}

	if !pathListContainsDir(u.pathEnv, dir, ":", false) {
		st.State = StateNeedsPath
		st.PathDir = dir
		return st
	}

	if active := u.activeLookPath(); active != "" && !sameFileOrPath(active, u.sourcePath) {
		st.State = StateShadowed
		st.ActivePath = active
		return st
	}

	st.State = StateInstalled
	st.ActivePath = target
	return st
}

func (u unixEnv) activeLookPath() string {
	if u.lookPath == nil {
		return ""
	}
	p, err := u.lookPath("amdl")
	if err != nil {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func (u unixEnv) install(force bool) (Status, error) {
	st := u.check()
	if st.State == StateUnavailable {
		return st, errors.New("command-line tool installation is unavailable from this location")
	}
	if st.State == StateConflict && !force {
		return st, fmt.Errorf("%s already exists and belongs to another installation", st.TargetPath)
	}

	dir := filepath.Dir(st.TargetPath)
	if !st.NeedsElevation && u.canWriteDir(dir) {
		if err := installSymlinkDirect(u.sourcePath, st.TargetPath); err != nil {
			if u.goos == "darwin" && dir == "/usr/local/bin" && os.IsPermission(err) && u.elevate != nil {
				if err := u.installElevated(dir, st.TargetPath); err != nil {
					return u.check(), err
				}
				return u.check(), nil
			}
			return u.check(), err
		}
		return u.check(), nil
	}
	if u.goos == "darwin" && u.elevate != nil {
		if err := u.installElevated(dir, st.TargetPath); err != nil {
			return u.check(), err
		}
		return u.check(), nil
	}
	return st, fmt.Errorf("cannot write to %s", dir)
}

func (u unixEnv) uninstall() (Status, error) {
	st := u.check()
	if !st.Installed() {
		return st, nil
	}
	dir := filepath.Dir(st.TargetPath)
	if !st.NeedsElevation && u.canWriteDir(dir) {
		if err := removeSymlinkDirect(st.TargetPath); err != nil {
			if u.goos == "darwin" && dir == "/usr/local/bin" && os.IsPermission(err) && u.elevate != nil {
				if err := u.uninstallElevated(st.TargetPath); err != nil {
					return u.check(), err
				}
				return u.check(), nil
			}
			return u.check(), err
		}
		return u.check(), nil
	}
	if u.goos == "darwin" && u.elevate != nil {
		if err := u.uninstallElevated(st.TargetPath); err != nil {
			return u.check(), err
		}
		return u.check(), nil
	}
	return st, fmt.Errorf("cannot remove %s", st.TargetPath)
}

func (u unixEnv) installElevated(dir, target string) error {
	if err := validateShellPath(dir); err != nil {
		return err
	}
	if err := validateShellPath(target); err != nil {
		return err
	}
	if err := validateShellPath(u.sourcePath); err != nil {
		return err
	}
	cmd := fmt.Sprintf("mkdir -p %s && ln -sfn %s %s",
		shellSingleQuote(dir),
		shellSingleQuote(u.sourcePath),
		shellSingleQuote(target),
	)
	return u.elevate(cmd)
}

func (u unixEnv) uninstallElevated(target string) error {
	if err := validateShellPath(target); err != nil {
		return err
	}
	cmd := fmt.Sprintf("[ -L %s ] && rm %s",
		shellSingleQuote(target),
		shellSingleQuote(target),
	)
	return u.elevate(cmd)
}

func installSymlinkDirect(source, target string) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".amdl-link-%d", os.Getpid()))
	_ = os.Remove(tmp)
	if err := os.Symlink(source, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func removeSymlinkDirect(target string) error {
	fi, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("refusing to remove non-symlink %s", target)
	}
	return os.Remove(target)
}

func dirWritable(dir string) bool {
	cur := dir
	for {
		info, err := os.Stat(cur)
		if err == nil {
			if !info.IsDir() {
				return false
			}
			f, err := os.CreateTemp(cur, ".amdl-write-check-*")
			if err != nil {
				return false
			}
			name := f.Name()
			_ = f.Close()
			_ = os.Remove(name)
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

func validateShellPath(p string) error {
	if p == "" || strings.ContainsAny(p, "\x00\r\n") {
		return fmt.Errorf("invalid path %q", p)
	}
	return nil
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func appleScriptStringLiteral(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

func resolveCurrentExe() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	return exe
}

func defaultUnixLookPath(name string) (string, error) {
	return exec.LookPath(name)
}
