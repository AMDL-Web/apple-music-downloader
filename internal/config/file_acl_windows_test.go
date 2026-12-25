//go:build windows

package config

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWriteFileAtomicProtectsConfigWithOwnerOnlyDACL(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := WriteFileAtomic(path, []byte("wrapper:\n  token: secret\n"), 0o600); err != nil {
		t.Fatalf("WriteFileAtomic: %v", err)
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("GetTokenUser: %v", err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo: %v", err)
	}
	ctrl, _, err := sd.Control()
	if err != nil {
		t.Fatalf("Control: %v", err)
	}
	if ctrl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("config.yaml DACL not protected (sddl=%s)", sd.String())
	}
	sddl := sd.String()
	if !strings.Contains(sddl, u.User.Sid.String()) || strings.Count(sddl, "(") != 1 {
		t.Fatalf("config.yaml SDDL = %q, want owner-only ACE for %s", sddl, u.User.Sid.String())
	}
}
