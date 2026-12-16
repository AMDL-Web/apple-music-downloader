// Command amdl-stub is a tiny Windows console-subsystem launcher shipped at
// <installDir>/bin/amdl.exe alongside the GUI-subsystem AMDL.exe desktop
// executable. Running through a console-subsystem parent ensures cmd.exe and
// PowerShell wait synchronously, inherit stdio pipes cleanly, and propagate
// exit codes and Ctrl+C while reusing the single multi-call desktop binary.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	envCLIMode = "AMDL_CLI"
	envCLIExe  = "AMDL_CLI_EXE"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	stubPath, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "amdl: locate launcher: %v\n", err)
		return 1
	}
	if abs, err := filepath.Abs(stubPath); err == nil {
		stubPath = abs
	}
	target, err := resolveTargetExe(stubPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "amdl: %v\n", err)
		return 1
	}

	ignoreParentCtrlC()

	cmd := exec.Command(target, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = buildEnv(os.Environ(), stubPath)
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "amdl: launch %s: %v\n", target, err)
		return 1
	}
	return 0
}

func resolveTargetExe(stubPath string) (string, error) {
	dir := filepath.Dir(stubPath)
	candidates := []string{
		filepath.Join(dir, "..", "AMDL.exe"),
		filepath.Join(dir, "AMDL.exe"),
	}
	for _, cand := range candidates {
		clean := filepath.Clean(cand)
		if info, err := os.Stat(clean); err == nil && !info.IsDir() {
			return clean, nil
		}
	}
	return "", fmt.Errorf("AMDL.exe not found next to %s", stubPath)
}

func buildEnv(base []string, stubPath string) []string {
	out := make([]string, 0, len(base)+2)
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, envCLIMode) || strings.EqualFold(k, envCLIExe) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, envCLIMode+"=1", envCLIExe+"="+stubPath)
	return out
}
