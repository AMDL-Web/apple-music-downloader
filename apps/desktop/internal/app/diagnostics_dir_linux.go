//go:build linux

package app

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

func defaultDiagnosticsExportDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	return resolveLinuxDiagnosticsExportDir(
		home,
		configHome,
		os.Getenv("XDG_DOWNLOAD_DIR"),
		os.Getenv("XDG_DESKTOP_DIR"),
	)
}

func resolveLinuxDiagnosticsExportDir(home, configHome, envDownload, envDesktop string) string {
	userDirs := readXDGUserDirs(filepath.Join(configHome, "user-dirs.dirs"), home)
	return firstExistingDir(
		expandXDGPath(envDownload, home),
		userDirs["XDG_DOWNLOAD_DIR"],
		filepath.Join(home, "Downloads"),
		expandXDGPath(envDesktop, home),
		userDirs["XDG_DESKTOP_DIR"],
		filepath.Join(home, "Desktop"),
		home,
	)
}

func readXDGUserDirs(path, home string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	dirs := make(map[string]string)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			val = val[1 : len(val)-1]
			val = strings.ReplaceAll(val, `\"`, `"`)
			val = strings.ReplaceAll(val, `\\`, `\`)
		}
		if resolved := expandXDGPath(val, home); resolved != "" {
			dirs[key] = resolved
		}
	}
	return dirs
}

func expandXDGPath(raw, home string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	switch {
	case raw == "$HOME":
		return home
	case strings.HasPrefix(raw, "$HOME/"):
		return filepath.Join(home, raw[len("$HOME/"):])
	case strings.HasPrefix(raw, "${HOME}/"):
		return filepath.Join(home, raw[len("${HOME}/"):])
	case raw == "${HOME}":
		return home
	case filepath.IsAbs(raw):
		return filepath.Clean(raw)
	default:
		return ""
	}
}
