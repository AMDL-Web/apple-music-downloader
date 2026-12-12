//go:build linux

package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveLinuxDiagnosticsExportDir(t *testing.T) {
	t.Parallel()

	t.Run("prefers XDG_DOWNLOAD_DIR env override", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		envDir := filepath.Join(home, "CustomDL")
		if err := os.MkdirAll(envDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(home, "Downloads"), 0o755); err != nil {
			t.Fatal(err)
		}
		got := resolveLinuxDiagnosticsExportDir(home, filepath.Join(home, ".config"), envDir, "")
		if got != envDir {
			t.Fatalf("got %q, want %q", got, envDir)
		}
	})

	t.Run("parses localized XDG_DOWNLOAD_DIR from user-dirs.dirs", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		cfg := filepath.Join(home, ".config")
		localized := filepath.Join(home, "下载")
		if err := os.MkdirAll(cfg, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(localized, 0o755); err != nil {
			t.Fatal(err)
		}
		content := "# comment\nXDG_DESKTOP_DIR=\"$HOME/桌面\"\nXDG_DOWNLOAD_DIR=\"$HOME/下载\"\n"
		if err := os.WriteFile(filepath.Join(cfg, "user-dirs.dirs"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		got := resolveLinuxDiagnosticsExportDir(home, cfg, "", "")
		if got != localized {
			t.Fatalf("got %q, want %q", got, localized)
		}
	})

	t.Run("falls back from Downloads to Desktop to home", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		cfg := filepath.Join(home, ".config")

		if got := resolveLinuxDiagnosticsExportDir(home, cfg, "", ""); got != home {
			t.Fatalf("empty home fallback = %q, want %q", got, home)
		}

		desktop := filepath.Join(home, "Desktop")
		if err := os.MkdirAll(desktop, 0o755); err != nil {
			t.Fatal(err)
		}
		if got := resolveLinuxDiagnosticsExportDir(home, cfg, "", ""); got != desktop {
			t.Fatalf("desktop fallback = %q, want %q", got, desktop)
		}

		downloads := filepath.Join(home, "Downloads")
		if err := os.MkdirAll(downloads, 0o755); err != nil {
			t.Fatal(err)
		}
		if got := resolveLinuxDiagnosticsExportDir(home, cfg, "", ""); got != downloads {
			t.Fatalf("downloads fallback = %q, want %q", got, downloads)
		}
	})
}
