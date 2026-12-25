//go:build darwin || linux

package cliinstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnixInstallLifecycleAndEdgeCases(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	src := filepath.Join(tmp, "opt", "amdl-desktop", "amdl-desktop")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("desktop-bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := unixEnv{
		goos:       "linux",
		sourcePath: src,
		homeDir:    home,
		pathEnv:    "/usr/bin:" + localBin,
		lookPath: func(string) (string, error) {
			p := filepath.Join(localBin, "amdl")
			if _, err := os.Stat(p); err == nil {
				return p, nil
			}
			return "", os.ErrNotExist
		},
		canWriteDir: dirWritable,
	}

	// Initially not installed.
	st := env.check()
	if st.State != StateNotInstalled || st.TargetPath != filepath.Join(localBin, "amdl") {
		t.Fatalf("initial status = %+v, want StateNotInstalled at %s", st, filepath.Join(localBin, "amdl"))
	}

	// Install creates symlink and becomes StateInstalled.
	st, err := env.install(false)
	if err != nil {
		t.Fatalf("install err=%v", err)
	}
	if st.State != StateInstalled {
		t.Fatalf("after install state=%v, want StateInstalled (%+v)", st.State, st)
	}

	// Missing directory in PATH reports StateNeedsPath.
	noPathEnv := env
	noPathEnv.pathEnv = "/usr/bin:/bin"
	st = noPathEnv.check()
	if st.State != StateNeedsPath || st.PathDir != localBin {
		t.Fatalf("without PATH state=%+v, want StateNeedsPath dir=%s", st, localBin)
	}

	// Earlier PATH binary reports StateShadowed.
	otherBin := filepath.Join(tmp, "brew", "amdl")
	if err := os.MkdirAll(filepath.Dir(otherBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherBin, []byte("other"), 0o755); err != nil {
		t.Fatal(err)
	}
	shadowEnv := env
	shadowEnv.lookPath = func(string) (string, error) { return otherBin, nil }
	st = shadowEnv.check()
	if st.State != StateShadowed || st.ActivePath != otherBin {
		t.Fatalf("shadowed state=%+v, want StateShadowed active=%s", st, otherBin)
	}

	// Uninstall removes our symlink and returns to StateNotInstalled.
	st, err = env.uninstall()
	if err != nil {
		t.Fatalf("uninstall err=%v", err)
	}
	if st.State != StateNotInstalled {
		t.Fatalf("after uninstall state=%v, want StateNotInstalled", st.State)
	}

	// Pre-existing external file triggers StateConflict; force=false refuses, force=true replaces.
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localBin, "amdl"), []byte("external"), 0o755); err != nil {
		t.Fatal(err)
	}
	st = env.check()
	if st.State != StateConflict {
		t.Fatalf("conflict state=%v, want StateConflict", st.State)
	}
	if _, err := env.install(false); err == nil {
		t.Fatal("expected install(false) to reject conflict")
	}
	// Uninstall refuses to delete external file.
	if st, err := env.uninstall(); err != nil || st.State != StateConflict {
		t.Fatalf("uninstall on conflict got (%+v, %v), want untouched StateConflict", st, err)
	}
	// Force install replaces external file.
	st, err = env.install(true)
	if err != nil || st.State != StateInstalled {
		t.Fatalf("install(true) got (%+v, %v), want StateInstalled", st, err)
	}
}

func TestMacOSTranslocationUserAppsAndElevation(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	home := filepath.Join(tmp, "Users", "lyjw")

	t.Run("App Translocation returns StateUnavailable", func(t *testing.T) {
		t.Parallel()
		env := unixEnv{
			goos:       "darwin",
			sourcePath: "/private/var/folders/xx/yy/T/AppTranslocation/1234/d/AMDL.app/Contents/MacOS/AMDL",
			homeDir:    home,
		}
		st := env.check()
		if st.State != StateUnavailable || st.Reason != ReasonTranslocated {
			t.Fatalf("got %+v, want StateUnavailable translocated", st)
		}
	})

	t.Run("user ~/Applications falls back to ~/.local/bin", func(t *testing.T) {
		t.Parallel()
		env := unixEnv{
			goos:        "darwin",
			sourcePath:  filepath.Join(home, "Applications", "AMDL.app", "Contents", "MacOS", "AMDL"),
			homeDir:     home,
			canWriteDir: func(string) bool { return true },
		}
		if got := env.targetDir(); got != filepath.Join(home, ".local", "bin") {
			t.Fatalf("targetDir=%q, want ~/.local/bin", got)
		}
	})

	t.Run("system /Applications targets /usr/local/bin and uses elevation when unwritable", func(t *testing.T) {
		t.Parallel()
		var ranCmd string
		env := unixEnv{
			goos:        "darwin",
			sourcePath:  "/Applications/AMDL's App.app/Contents/MacOS/AMDL",
			homeDir:     home,
			pathEnv:     "/usr/local/bin:/usr/bin",
			canWriteDir: func(string) bool { return false },
			elevate: func(shellCmd string) error {
				ranCmd = shellCmd
				return ErrCanceled
			},
		}
		if got := env.targetDir(); got != "/usr/local/bin" {
			t.Fatalf("targetDir=%q, want /usr/local/bin", got)
		}
		// Pass force=true because unixEnv.check stats the real host /usr/local/bin/amdl;
		// hosts that already have an amdl binary installed there would otherwise return
		// StateConflict before reaching the elevation hook. Non-force conflict rejection
		// is covered in TestUnixInstallLifecycleAndEdgeCases using t.TempDir().
		st, err := env.install(true)
		if !errors.Is(err, ErrCanceled) {
			t.Fatalf("expected ErrCanceled, got %v (status=%+v)", err, st)
		}
		if !strings.Contains(ranCmd, `'/Applications/AMDL'\''s App.app/Contents/MacOS/AMDL'`) {
			t.Fatalf("elevated shell command did not safely single-quote source path: %q", ranCmd)
		}
		if !strings.Contains(ranCmd, `'/usr/local/bin/amdl'`) {
			t.Fatalf("elevated shell command missing target: %q", ranCmd)
		}
	})

	t.Run("appleScriptStringLiteral escapes backslashes and quotes", func(t *testing.T) {
		t.Parallel()
		got := appleScriptStringLiteral(`echo "hi" \ there`)
		want := `"echo \"hi\" \\ there"`
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	})
}
