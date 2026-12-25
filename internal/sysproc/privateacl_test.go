package sysproc

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCreatePrivateTempCreatesOwnerOnlyFileAndValidatesPattern(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f, err := CreatePrivateTemp(dir, ".private-*.tmp")
	if err != nil {
		t.Fatalf("CreatePrivateTemp: %v", err)
	}
	path := f.Name()
	defer os.Remove(path)

	base := filepath.Base(path)
	if !strings.HasPrefix(base, ".private-") || !strings.HasSuffix(base, ".tmp") {
		t.Fatalf("temp name = %q, want .private-*.tmp", base)
	}
	if _, err := f.Write([]byte("secret")); err != nil {
		_ = f.Close()
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 0600", info.Mode().Perm())
	}

	for _, bad := range []string{"../escape-*", `sub\file-*`, "a/b-*"} {
		if f, err := CreatePrivateTemp(dir, bad); err == nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
			t.Errorf("CreatePrivateTemp(%q) succeeded, want error", bad)
		}
	}
}
