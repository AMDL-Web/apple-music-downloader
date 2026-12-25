//go:build windows

package usertoken

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestSetManualProtectsTokenFileWithOwnerOnlyDACL(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := reading("")
	if err := p.LoadManual(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetManual(implicitID, strings.Repeat("T", 100), ManualFallback); err != nil {
		t.Fatalf("SetManual: %v", err)
	}
	path := filepath.Join(dir, manualFilePrefix+StoreFileName)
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
		t.Fatalf("token file DACL not protected (sddl=%s)", sd.String())
	}
	sddl := sd.String()
	if !strings.Contains(sddl, u.User.Sid.String()) || strings.Count(sddl, "(") != 1 {
		t.Fatalf("token file SDDL = %q, want owner-only ACE for %s", sddl, u.User.Sid.String())
	}
}
