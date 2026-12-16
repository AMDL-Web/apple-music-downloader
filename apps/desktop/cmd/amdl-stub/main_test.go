package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestResolveTargetExe(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(binDir, "amdl.exe")
	target := filepath.Join(tmp, "AMDL.exe")
	if err := os.WriteFile(target, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := resolveTargetExe(stub)
	if err != nil {
		t.Fatalf("resolveTargetExe(%q) err=%v", stub, err)
	}
	if got != target {
		t.Fatalf("resolveTargetExe(%q)=%q, want %q", stub, got, target)
	}
}

func TestBuildEnvReplacesPreviousCLIVars(t *testing.T) {
	t.Parallel()

	base := []string{
		"PATH=C:\\Windows",
		"amdl_cli=0",
		"AMDL_CLI_EXE=C:\\old\\amdl.exe",
		"USER=lyjw",
	}
	got := buildEnv(base, `C:\Users\lyjw\AppData\Local\Programs\AMDL Desktop\bin\amdl.exe`)
	want := []string{
		"PATH=C:\\Windows",
		"USER=lyjw",
		"AMDL_CLI=1",
		`AMDL_CLI_EXE=C:\Users\lyjw\AppData\Local\Programs\AMDL Desktop\bin\amdl.exe`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildEnv=%v, want %v", got, want)
	}
}
