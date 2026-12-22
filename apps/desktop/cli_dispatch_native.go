//go:build !js

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	amdlcli "amdl/apps/amdl/cli"
	"amdl/apps/desktop/internal/cliinstall"
	"amdl/apps/desktop/internal/credvault"
)

const (
	// envCLIMode forces the desktop binary into CLI mode. Set by the Windows
	// console stub (bin/amdl.exe) when forwarding a command to AMDL.exe.
	envCLIMode = "AMDL_CLI"
	// envCLIExe carries the user-facing amdl launcher path (e.g. bin\amdl.exe)
	// so `amdl service install` and `amdl cli setup` record the console stub
	// rather than the GUI executable.
	envCLIExe = "AMDL_CLI_EXE"
	// cliModeFlag explicitly switches the desktop binary into CLI mode when
	// invoked directly as `AMDL --cli <args...>`.
	cliModeFlag = "--cli"
	// uninstallCLIFlag is invoked silently by the Windows NSIS uninstaller
	// before removing the app folder so the user's PATH entry is cleaned up.
	uninstallCLIFlag = "--uninstall-cli"
)

func maybeRunCLI() (bool, int) {
	if len(os.Args) == 2 && os.Args[1] == uninstallCLIFlag {
		_, _ = cliinstall.Uninstall()
		return true, 0
	}
	cliArgs, ok := detectCLIInvocation(runtime.GOOS, os.Args, os.Getenv)
	if !ok {
		return false, 0
	}
	attachParentConsole()
	exe, prefix := resolveCLIExecutable(runtime.GOOS, os.Args[0], os.Getenv(envCLIExe), os.Executable)
	opts := amdlcli.Options{
		ExePrefixArgs:   prefix,
		CredentialVault: credvault.New(),
	}
	if exe != "" {
		opts.Executable = func() (string, error) { return exe, nil }
	}
	return true, amdlcli.RunProcess(cliArgs, opts)
}

// detectCLIInvocation reports whether the process was launched as the amdl
// command-line tool and returns the argument slice to forward to the CLI.
//
// On macOS/Linux the desktop bundle executable is named "AMDL" or
// "amdl-desktop", while the installed CLI symlink is exact lowercase "amdl",
// so case-sensitive basename matching cleanly separates GUI launches from CLI
// invocations. On Windows filenames are case-insensitive and the GUI binary is
// "AMDL.exe", so Windows CLI invocations always enter via the console stub
// (setting AMDL_CLI=1) or explicit `--cli`.
func detectCLIInvocation(goos string, args []string, getenv func(string) string) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}
	if goos != "windows" && isUnixAMDLCommandName(args[0]) {
		return args[1:], true
	}
	if getenv != nil && strings.TrimSpace(getenv(envCLIMode)) == "1" {
		rest := args[1:]
		if len(rest) > 0 && rest[0] == cliModeFlag {
			rest = rest[1:]
		}
		return rest, true
	}
	if len(args) > 1 && args[1] == cliModeFlag {
		return args[2:], true
	}
	return nil, false
}

// isUnixAMDLCommandName reports whether argv0 has the exact lowercase basename
// "amdl" (for example "amdl", "/usr/local/bin/amdl", or "~/.local/bin/amdl"),
// deliberately excluding macOS's uppercase "AMDL" bundle executable.
func isUnixAMDLCommandName(argv0 string) bool {
	trimmed := strings.TrimSpace(argv0)
	if trimmed == "" {
		return false
	}
	return filepath.Base(trimmed) == "amdl"
}

// resolveCLIExecutable picks a stable executable path (and optional prefix
// arguments) for `amdl service install` and `amdl cli setup` so generated
// service definitions and MCP commands never accidentally launch the GUI.
func resolveCLIExecutable(goos, argv0, envExe string, osExe func() (string, error)) (string, []string) {
	if p := strings.TrimSpace(envExe); p != "" {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		return p, nil
	}
	realExe, realErr := osExe()
	if goos != "windows" && isUnixAMDLCommandName(argv0) {
		if candidate := resolveArgv0Path(argv0); candidate != "" {
			if realErr != nil || sameExecutable(candidate, realExe) {
				return candidate, nil
			}
		}
	}
	if realErr != nil || realExe == "" {
		return "", nil
	}
	if goos != "windows" && isUnixAMDLCommandName(realExe) {
		return realExe, nil
	}
	return realExe, []string{cliModeFlag}
}

func resolveArgv0Path(argv0 string) string {
	argv0 = strings.TrimSpace(argv0)
	if argv0 == "" {
		return ""
	}
	if filepath.IsAbs(argv0) {
		return filepath.Clean(argv0)
	}
	if strings.ContainsRune(argv0, filepath.Separator) || strings.ContainsRune(argv0, '/') {
		if abs, err := filepath.Abs(argv0); err == nil {
			return abs
		}
		return ""
	}
	if found, err := exec.LookPath(argv0); err == nil {
		if abs, err := filepath.Abs(found); err == nil {
			return abs
		}
		return found
	}
	return ""
}

func sameExecutable(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	if errA != nil || errB != nil {
		return false
	}
	return os.SameFile(ia, ib)
}
