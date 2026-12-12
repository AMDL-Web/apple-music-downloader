//go:build windows

package app

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func defaultDiagnosticsExportDir() string {
	downloads, _ := windows.KnownFolderPath(windows.FOLDERID_Downloads, 0)
	desktop, _ := windows.KnownFolderPath(windows.FOLDERID_Desktop, 0)
	home, _ := os.UserHomeDir()
	var candidates []string
	candidates = append(candidates, downloads)
	if home != "" {
		candidates = append(candidates, filepath.Join(home, "Downloads"))
	}
	candidates = append(candidates, desktop)
	if home != "" {
		candidates = append(candidates, filepath.Join(home, "Desktop"), home)
	}
	return firstExistingDir(candidates...)
}
