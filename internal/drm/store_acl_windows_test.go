//go:build windows

package drm

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/widevine"
	"golang.org/x/sys/windows"
)

func TestStoreImportProtectsBlobWithOwnerOnlyDACL(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "drm")
	st, err := NewStore(dir, nil)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	cred, err := st.Import(context.Background(), "chrome.wvd", buildTestWVD(t, widevine.SecurityLevelL3, 4464, "Google", "ChromeCDM"), false)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("GetTokenUser: %v", err)
	}
	for _, path := range []string{filepath.Join(dir, cred.ID+".wvd"), filepath.Join(dir, indexFileName)} {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatalf("GetNamedSecurityInfo(%s): %v", path, err)
		}
		ctrl, _, err := sd.Control()
		if err != nil {
			t.Fatalf("Control(%s): %v", path, err)
		}
		if ctrl&windows.SE_DACL_PROTECTED == 0 {
			t.Fatalf("%s DACL not protected (sddl=%s)", path, sd.String())
		}
		sddl := sd.String()
		want := u.User.Sid.String()
		matchesUser := strings.Contains(sddl, ";"+want+")") ||
			(strings.HasSuffix(want, "-500") && strings.Contains(sddl, ";LA)")) ||
			(want == "S-1-5-18" && strings.Contains(sddl, ";SY)"))
		if !matchesUser || strings.Count(sddl, "(") != 1 {
			t.Fatalf("%s SDDL = %q, want owner-only ACE for %s", path, sddl, want)
		}
	}
}
