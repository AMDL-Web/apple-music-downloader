package wrapper_test

import (
	"testing"

	"amdl/internal/config"
	"amdl/internal/wrapper"
	"amdl/internal/wrapper/wrappertest"
)

func TestCloudLibraryPinsExactAccountAndSession(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	wrappertest.SeedAccount(t, dir, "acct-jp", "cloud@example.com", "143462-1,31", "5007", "MUT_5007")
	c, err := wrapper.Open(dir, wrapper.OpenOptions{KeyCacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	const lib = "1234ABCDEF123456"
	for _, alias := range []string{"", "jp", "cloud@example.com", "5007", "ACCT-JP", " acct-jp"} {
		if _, err := c.CloudLibrary(alias, lib); err == nil {
			t.Errorf("accepted alias %q", alias)
		}
	}
	first, err := c.CloudLibrary("acct-jp", lib)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := c.CloudLibrary("acct-jp", lib); err != nil || first != again {
		t.Fatal("session not reused", err)
	}
	files, err := c.ExportAccountFiles("acct-jp")
	if err != nil {
		t.Fatal(err)
	}
	if err = c.LogoutAccount(t.Context(), "acct-jp"); err != nil {
		t.Fatal(err)
	}
	if _, err = c.CloudLibrary("acct-jp", lib); err == nil {
		t.Fatal("returned cached client after logout")
	}
	account, err := c.ImportAccountFiles(t.Context(), files, false)
	if err != nil {
		t.Fatal(err)
	}
	next, err := c.CloudLibrary(account.ID, lib)
	if err != nil || next == first {
		t.Fatalf("stale session or error after import: %v", err)
	}
}

func TestCloudLibraryHybridRequiresLocalAccount(t *testing.T) {
	t.Parallel()
	const lib = "1234ABCDEF123456"
	opts := wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: "http://127.0.0.1:1"},
	}
	dir := t.TempDir()
	wrappertest.SeedAccount(t, dir, "acct-jp", "cloud@example.com", "143462-1,31", "5007", "MUT_5007")
	c, err := wrapper.Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if cl, err := c.CloudLibrary("acct-jp", lib); err != nil || cl == nil {
		t.Fatalf("local account in hybrid mode: %v", err)
	}
	for _, id := range []string{"jp", "cloud@example.com", "unknown"} {
		if _, err := c.CloudLibrary(id, lib); err == nil {
			t.Errorf("accepted %q", id)
		}
	}
	if err := c.LogoutAccount(t.Context(), "acct-jp"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CloudLibrary("acct-jp", lib); err == nil {
		t.Fatal("remote-only configuration resolved a logged-out account")
	}
}
