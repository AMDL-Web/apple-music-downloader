//go:build !darwin && !windows && !linux

package app

import (
	"os"
	"path/filepath"
)

func defaultDiagnosticsExportDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return firstExistingDir(
		filepath.Join(home, "Downloads"),
		filepath.Join(home, "Desktop"),
		home,
	)
}
