package cliinstall

import "testing"

func TestPathListOperations(t *testing.T) {
	t.Parallel()

	t.Run("windows case-insensitive append and remove", func(t *testing.T) {
		t.Parallel()
		dir := `C:\Users\lyjw\AppData\Local\Programs\AMDL Desktop\bin`
		base := `C:\Windows\System32;%USERPROFILE%\bin`

		if pathListContainsDir(base, dir, ";", true) {
			t.Fatal("base should not contain dir yet")
		}
		added, changed := appendDirToPath(base, dir, ";", true)
		if !changed {
			t.Fatal("expected append to mark changed")
		}
		if !pathListContainsDir(added, `c:\users\lyjw\appdata\local\programs\amdl desktop\bin\`, ";", true) {
			t.Fatalf("added path %q should match case-insensitively with trailing slash", added)
		}
		again, changed := appendDirToPath(added, `c:\users\lyjw\appdata\local\programs\amdl desktop\bin`, ";", true)
		if changed || again != added {
			t.Fatalf("duplicate append should be a no-op: changed=%v, got=%q", changed, again)
		}

		removed, changed := removeDirFromPath(added, dir, ";", true)
		if !changed || removed != base {
			t.Fatalf("removeDirFromPath got (%q, %v), want (%q, true)", removed, changed, base)
		}
		_, changed = removeDirFromPath(removed, dir, ";", true)
		if changed {
			t.Fatal("second remove should be a no-op")
		}
	})

	t.Run("unix case-sensitive path check", func(t *testing.T) {
		t.Parallel()
		if !pathListContainsDir("/usr/bin:/home/lyjw/.local/bin/", "/home/lyjw/.local/bin", ":", false) {
			t.Fatal("expected trailing slash normalization on unix")
		}
		if pathListContainsDir("/usr/bin:/home/lyjw/.Local/bin", "/home/lyjw/.local/bin", ":", false) {
			t.Fatal("unix path matching should stay case-sensitive")
		}
	})
}
