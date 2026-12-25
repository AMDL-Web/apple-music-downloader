//go:build windows

package sysproc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestRestrictPrivateFileACLSetsProtectedOwnerOnlyDACL(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "secret.key")
	if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestrictPrivateFileACL(path); err != nil {
		t.Fatalf("RestrictPrivateFileACL: %v", err)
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
		t.Fatalf("DACL not protected against inheritance (control=0x%x, sddl=%s)", ctrl, sd.String())
	}
	sddl := sd.String()
	wantSID := u.User.Sid.String()
	if !strings.HasPrefix(sddl, "D:P(") || !strings.Contains(sddl, wantSID) {
		t.Fatalf("unexpected SDDL %q, want protected DACL for SID %s", sddl, wantSID)
	}
	if strings.Count(sddl, "(") != 1 {
		t.Fatalf("expected exactly one owner-only ACE in SDDL %q", sddl)
	}
}
