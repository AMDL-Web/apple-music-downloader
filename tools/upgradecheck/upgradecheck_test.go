package upgradecheck

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"amdl/internal/sysproc"
)

// The fake candidate is this test binary run as "amdl serve --local" (for
// legacy-guest.sh via UPGRADECHECK_FAKE) or as old/new binaries for run.sh
// (via UPGRADECHECK_RUN_FAKE).
func TestMain(m *testing.M) {
	if mode := os.Getenv("UPGRADECHECK_RUN_FAKE"); mode != "" {
		runUpgradeFake(mode)
		return
	}
	if mode := os.Getenv("UPGRADECHECK_FAKE"); mode != "" {
		runFake(mode)
		return
	}
	os.Exit(m.Run())
}

func wrapperDir() string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(os.Getenv("HOME"), "Library", "Application Support", "AMDL", "wrapper")
	}
	return filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "AMDL", "wrapper")
}

func runFake(mode string) {
	var addr string
	for i, a := range os.Args {
		if a == "--listen" && i+1 < len(os.Args) {
			addr = os.Args[i+1]
		}
	}
	if mode == "nostart" {
		fmt.Println("amdl backend failed: boom")
		os.Exit(1)
	}
	w := wrapperDir()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/health", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(200) })
	mux.HandleFunc("/api/v1/wrapper/status", func(rw http.ResponseWriter, _ *http.Request) {
		switch mode {
		case "managed":
			_, _ = rw.Write([]byte(`{"ready":false,"managed":{"mode":"stopped"}}`))
		case "status500":
			rw.WriteHeader(500)
		case "good":
			rw.WriteHeader(200)
			_, _ = rw.Write([]byte(`{"ready":false,"regions":[]}`))
		default:
			rw.WriteHeader(503)
		}
	})
	ln := fakeListener(addr)
	go func() { _ = http.Serve(ln, mux) }()
	time.Sleep(700 * time.Millisecond)
	switch mode {
	case "rewrite":
		_ = os.WriteFile(filepath.Join(w, "installed.json"), []byte(`{"kind":"manager"}`), 0o600)
	case "movedisk":
		_ = os.Rename(filepath.Join(w, "data.img"), filepath.Join(w, "data-lite-1.img"))
	case "changedisk":
		f, _ := os.OpenFile(filepath.Join(w, "data.img"), os.O_WRONLY|os.O_APPEND, 0)
		_, _ = f.WriteString("x")
		f.Close()
	case "state":
		_ = os.WriteFile(filepath.Join(w, "state.json"), []byte(`{"mode":"starting"}`), 0o600)
	case "child":
		_ = exec.Command("sleep", "30").Start()
	case "exits":
		os.Exit(0)
	}
	time.Sleep(time.Minute)
}

func runGate(t *testing.T, mode string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cand := filepath.Join(dir, "amdl")
	if err := sysproc.WriteExecutableFile(cand, []byte("#!/bin/sh\nexec '"+self+"' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "legacy-guest.sh", cand, work)
	port := fakePort(t, cmd)
	cmd.Env = append(os.Environ(), "UPGRADECHECK_FAKE="+mode, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "LEGACY_WAIT=2", "LEGACY_PORT="+port)
	cmd.WaitDelay = 5 * time.Second
	timer := time.AfterFunc(90*time.Second, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestLegacyGuestGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("upgradecheck shell harness targets Linux/macOS")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	cases := []struct {
		mode string
		want string // empty: the gate passes
	}{
		{"good", ""},
		{"nostart", "the candidate did not start"},
		{"managed", "reports a managed guest"},
		{"status500", "wrapper status did not answer (HTTP 500)"},
		{"rewrite", "installed.json changed"},
		{"changedisk", "the account disk changed"},
		{"movedisk", "the account disk was moved aside"},
		{"state", "a guest was started (state.json)"},
		{"child", "started a guest process"},
		{"exits", "the backend exited"},
	}
	for _, c := range cases {
		t.Run(c.mode, func(t *testing.T) {
			t.Parallel()
			out, err := runGate(t, c.mode)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("a candidate that leaves the guest alone failed the gate: %v\n%s", err, out)
			case c.want != "" && err == nil:
				t.Fatalf("the gate passed a candidate that should fail with %q\n%s", c.want, out)
			case c.want != "" && !strings.Contains(out, c.want):
				t.Fatalf("the gate failed, but not with %q\n%s", c.want, out)
			}
		})
	}
}

func TestLegacyGuestGateUsage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("upgradecheck shell harness targets Linux/macOS")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	for _, args := range [][]string{{}, {"/nonexistent", t.TempDir()}, {"/bin/sh"}} {
		cmd := exec.Command("bash", append([]string{"legacy-guest.sh"}, args...)...)
		err := cmd.Run()
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 2 {
			t.Errorf("legacy-guest.sh %v: %v, want exit 2", args, err)
		}
	}
}

func runUpgradeFake(mode string) {
	if len(os.Args) < 2 {
		os.Exit(0)
	}
	if os.Args[1] != "serve" {
		// Non-serve CLI invocations: download, system get --help, --server embedded system get.
		os.Exit(0)
	}
	// legacy-guest.sh invokes `serve --local --listen <addr>`.
	for _, a := range os.Args[2:] {
		if a == "--local" {
			runFake("good")
			return
		}
	}

	var addr string
	for i, a := range os.Args {
		if a == "--init" && i+1 < len(os.Args) && strings.HasPrefix(os.Args[i+1], "server.listen=") {
			addr = strings.TrimPrefix(os.Args[i+1], "server.listen=")
		}
	}
	if addr == "" {
		fmt.Println("missing --init server.listen=...")
		os.Exit(1)
	}

	cfgPath := filepath.Join("configs", "config.yaml")
	hooksPath := filepath.Join("configs", "hooks.yaml")
	dbMaxAttempts := filepath.Join("data", "max_attempts")
	dbLogLevel := filepath.Join("data", "log_level")
	dbHooks := filepath.Join("data", "hooks")

	_ = os.MkdirAll("configs", 0o755)
	_ = os.MkdirAll("data", 0o755)

	switch mode {
	case "old-legacy":
		_ = os.WriteFile(cfgPath, []byte("# Configuration example.\nserver:\n  listen: "+addr+"\n"), 0o600)
	case "old-sqlite":
		_ = os.WriteFile(cfgPath, []byte("# Bootstrap configuration for amdl (server.listen / database.path).\nserver:\n  listen: "+addr+"\n"), 0o600)
	case "new-ok", "new-spurious-config-backup", "new-missing-config-backup":
		if raw, err := os.ReadFile(cfgPath); err == nil {
			if strings.HasPrefix(string(raw), "# Managed by the amdl backend:") {
				_ = os.WriteFile(dbMaxAttempts, []byte("5"), 0o600)
				if mode != "new-missing-config-backup" {
					_ = os.WriteFile(cfgPath+".migrated", raw, 0o600)
					_ = os.WriteFile(cfgPath, []byte("# Bootstrap configuration for amdl (server.listen / database.path).\nserver:\n  listen: "+addr+"\n"), 0o600)
				}
			} else if mode == "new-spurious-config-backup" {
				_ = os.WriteFile(cfgPath+".migrated", raw, 0o600)
			}
		}
		if raw, err := os.ReadFile(hooksPath); err == nil {
			_ = os.WriteFile(hooksPath+".migrated", raw, 0o600)
			_ = os.Remove(hooksPath)
			_ = os.WriteFile(dbHooks, []byte("upgrade-webhook"), 0o600)
		}
	default:
		fmt.Println("unknown UPGRADECHECK_RUN_FAKE mode:", mode)
		os.Exit(1)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/health", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(200) })
	mux.HandleFunc("/api/v1/config", func(rw http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			switch mode {
			case "old-legacy":
				_ = os.WriteFile(cfgPath, []byte("# Managed by the amdl backend:\ndownload:\n  max_attempts: 5\n"), 0o600)
			case "old-sqlite":
				if strings.Contains(string(body), `"max_attempts":5`) {
					_ = os.WriteFile(dbMaxAttempts, []byte("5"), 0o600)
				}
			default:
				if strings.Contains(string(body), `"level":"debug"`) {
					_ = os.WriteFile(dbLogLevel, []byte("debug"), 0o600)
				}
			}
			rw.WriteHeader(200)
		case http.MethodGet:
			ma := "3"
			if b, err := os.ReadFile(dbMaxAttempts); err == nil {
				ma = strings.TrimSpace(string(b))
			}
			lvl := "info"
			if b, err := os.ReadFile(dbLogLevel); err == nil {
				lvl = strings.TrimSpace(string(b))
			}
			_, _ = fmt.Fprintf(rw, `{"persisted":true,"config":{"download":{"max_attempts":%s},"logging":{"level":%q}}}`, ma, lvl)
		}
	})
	mux.HandleFunc("/api/v1/hooks", func(rw http.ResponseWriter, _ *http.Request) {
		name := ""
		if b, err := os.ReadFile(dbHooks); err == nil {
			name = strings.TrimSpace(string(b))
		}
		_, _ = fmt.Fprintf(rw, `{"enabled":true,"entries":[{"name":%q}]}`, name)
	})

	ln := fakeListener(addr)
	go func() { _ = http.Serve(ln, mux) }()
	time.Sleep(time.Minute)
}

// Keep the socket bound through the shell and across fake backend restarts.
// Closing it after choosing a port lets a parallel case claim the same port
// and even answer the health check for a backend that failed to start.
func fakePort(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if runtime.GOOS != "windows" { // os/exec.ExtraFiles is Unix-only.
		file, err := ln.File()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		cmd.ExtraFiles = append(cmd.ExtraFiles, file)
	}
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

func fakeListener(addr string) net.Listener {
	if runtime.GOOS == "windows" {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		return ln
	}
	// The fake candidates run sequentially, including the legacy guest.
	file := os.NewFile(3, "upgradecheck")
	ln, err := net.FileListener(file)
	file.Close()
	if err != nil || ln.Addr().String() != addr {
		fmt.Printf("expected inherited listener for %s: %v\n", addr, err)
		os.Exit(1)
	}
	return ln
}

func TestUpgradeCheckConfigBackupSemantics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("upgradecheck shell harness targets Linux/macOS")
	}
	// Exercise the system Bash 3.2 even when Homebrew comes first on PATH.
	bash := "bash"
	if runtime.GOOS == "darwin" {
		bash = "/bin/bash"
	}
	if _, err := exec.LookPath(bash); err != nil {
		t.Skip("bash is not installed")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		prev    string
		oldMode string
		newMode string
		wantErr string // empty: run.sh must pass
	}{
		{
			name:    "sqlite_baseline_passes_without_config_migrated",
			prev:    "v2.5.0-rc.1",
			oldMode: "old-sqlite",
			newMode: "new-ok",
		},
		{
			name:    "sqlite_baseline_rejects_spurious_config_migrated",
			prev:    "v2.5.0-rc.1",
			oldMode: "old-sqlite",
			newMode: "new-spurious-config-backup",
			wantErr: "unexpected config.yaml.migrated backup",
		},
		{
			name:    "legacy_baseline_passes_with_config_migrated",
			prev:    "v2.4.1",
			oldMode: "old-legacy",
			newMode: "new-ok",
		},
		{
			name:    "legacy_baseline_requires_config_migrated",
			prev:    "v2.4.1",
			oldMode: "old-legacy",
			newMode: "new-missing-config-backup",
			wantErr: "expected config.yaml.migrated backup",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			oldBin := filepath.Join(dir, "old-amdl")
			newBin := filepath.Join(dir, "new-amdl")
			if err := sysproc.WriteExecutableFile(oldBin, []byte("#!/bin/sh\nUPGRADECHECK_RUN_FAKE="+tc.oldMode+" exec '"+self+"' \"$@\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := sysproc.WriteExecutableFile(newBin, []byte("#!/bin/sh\nUPGRADECHECK_RUN_FAKE="+tc.newMode+" exec '"+self+"' \"$@\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			work := filepath.Join(dir, "work")
			if err := os.MkdirAll(work, 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bash, "run.sh", tc.prev, newBin)
			port := fakePort(t, cmd)
			cmd.Env = append(os.Environ(),
				"UPGRADECHECK_OLD_BIN="+oldBin,
				"UPGRADECHECK_WORK_DIR="+work,
				"UPGRADECHECK_PORT="+port,
				"LEGACY_PORT="+port,
				"LEGACY_WAIT=1",
			)
			cmd.WaitDelay = 5 * time.Second
			timer := time.AfterFunc(90*time.Second, func() { _ = cmd.Process.Kill() })
			defer timer.Stop()
			out, err := cmd.CombinedOutput()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("run.sh failed unexpectedly: %v\n%s", err, out)
			case tc.wantErr == "":
				// A bad array subscript can terminate Bash 3.2 with status 0.
				if _, err := os.Stat(filepath.Join(work, "legacy-status.json")); err != nil {
					t.Fatalf("run.sh returned success without reaching the final guest check: %v\n%s", err, out)
				}
			case tc.wantErr != "" && err == nil:
				t.Fatalf("run.sh passed, want failure containing %q\n%s", tc.wantErr, out)
			case tc.wantErr != "" && !strings.Contains(string(out), tc.wantErr):
				t.Fatalf("run.sh failed, but output did not contain %q\n%s", tc.wantErr, out)
			}
		})
	}
}
