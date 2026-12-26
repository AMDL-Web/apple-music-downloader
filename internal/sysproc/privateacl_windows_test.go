//go:build windows

package sysproc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func sddlMatchesOwnerOnlyACE(sddl string, sid *windows.SID) bool {
	if strings.Count(sddl, "(") != 1 {
		return false
	}
	want := sid.String()
	if strings.Contains(sddl, ";"+want+")") {
		return true
	}
	// Windows SDDL abbreviates built-in Local Administrator (RID -500, used on
	// GitHub Actions Windows runners) as "LA" and LocalSystem as "SY".
	if strings.HasSuffix(want, "-500") && strings.Contains(sddl, ";LA)") {
		return true
	}
	if want == "S-1-5-18" && strings.Contains(sddl, ";SY)") {
		return true
	}
	return false
}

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
	// NTFS preserves SE_DACL_AUTO_INHERITED alongside SE_DACL_PROTECTED (e.g.
	// "D:PAI(...)"), so rely on SE_DACL_PROTECTED above plus a single
	// owner-only ACE rather than a literal "D:P(" prefix.
	if !sddlMatchesOwnerOnlyACE(sddl, u.User.Sid) {
		t.Fatalf("unexpected SDDL %q, want protected owner-only DACL for SID %s", sddl, wantSID)
	}
}

func TestCreatePrivateTempSetsProtectedOwnerOnlyDACLAtCreation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f, err := CreatePrivateTemp(dir, ".secret-*.tmp")
	if err != nil {
		t.Fatalf("CreatePrivateTemp: %v", err)
	}
	path := f.Name()
	defer func() {
		_ = f.Close()
		_ = os.Remove(path)
	}()

	base := filepath.Base(path)
	if !strings.HasPrefix(base, ".secret-") || !strings.HasSuffix(base, ".tmp") {
		t.Fatalf("unexpected temp filename %q", base)
	}

	// Verify the DACL is already protected and owner-only right after creation,
	// before writing any bytes and without calling RestrictPrivateFileACL.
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
		t.Fatalf("DACL not protected at creation time (control=0x%x, sddl=%s)", ctrl, sd.String())
	}
	sddl := sd.String()
	wantSID := u.User.Sid.String()
	if !sddlMatchesOwnerOnlyACE(sddl, u.User.Sid) {
		t.Fatalf("unexpected creation SDDL %q, want protected owner-only DACL for SID %s", sddl, wantSID)
	}

	if _, err := f.Write([]byte("secret-bytes")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "secret-bytes" {
		t.Fatalf("ReadFile = (%q, %v), want secret-bytes", got, err)
	}

	if bad, err := CreatePrivateTemp(dir, `..\escape-*`); err == nil {
		_ = bad.Close()
		_ = os.Remove(bad.Name())
		t.Fatal("CreatePrivateTemp accepted path separator in pattern")
	}
}
