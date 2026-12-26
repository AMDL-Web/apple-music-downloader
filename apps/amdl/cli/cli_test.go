package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"reflect"
	"syscall"
	"testing"
)

// runProcessCaptured invokes RunProcess with process stdout/stderr piped into
// buffers so tests never pollute test output or leave global stdio redirected.
func runProcessCaptured(t *testing.T, args []string, opts Options) (code int, stdout, stderr string) {
	t.Helper()
	// Isolate any accidental config/home lookup away from ~/.config/AMDL.
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("XDG_CONFIG_HOME", tmp)
	t.Setenv("APPDATA", tmp)

	origOut, origErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		t.Fatalf("stderr pipe: %v", err)
	}
	os.Stdout, os.Stderr = outW, errW

	var outBuf, errBuf bytes.Buffer
	doneOut := make(chan struct{})
	doneErr := make(chan struct{})
	go func() {
		_, _ = io.Copy(&outBuf, outR)
		close(doneOut)
	}()
	go func() {
		_, _ = io.Copy(&errBuf, errR)
		close(doneErr)
	}()

	defer func() {
		os.Stdout, os.Stderr = origOut, origErr
		_ = outW.Close()
		_ = errW.Close()
		<-doneOut
		<-doneErr
		_ = outR.Close()
		_ = errR.Close()
	}()

	code = RunProcess(args, opts)
	os.Stdout, os.Stderr = origOut, origErr
	_ = outW.Close()
	_ = errW.Close()
	<-doneOut
	<-doneErr
	return code, outBuf.String(), errBuf.String()
}

// unignoreSIGHUP ensures SIGHUP starts un-ignored even when the test runner
// inherited SIG_IGN from a non-interactive shell, and restores the prior state.
func unignoreSIGHUP(t *testing.T) {
	t.Helper()
	wasIgnored := signal.Ignored(syscall.SIGHUP)
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP)
	t.Cleanup(func() {
		signal.Stop(ch)
		if wasIgnored {
			signal.Ignore(syscall.SIGHUP)
		} else {
			signal.Reset(syscall.SIGHUP)
		}
	})
}

func TestRunProcessForwardsOptionsAndExitCodes(t *testing.T) {
	unignoreSIGHUP(t)

	code, stdout, stderr := runProcessCaptured(t,
		[]string{"cli", "setup", "--server", "http://127.0.0.1:18080"},
		Options{
			Executable:    func() (string, error) { return "/opt/amdl-desktop", nil },
			ExePrefixArgs: []string{"--cli"},
		},
	)
	if code != 0 {
		t.Fatalf("cli setup exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if signal.Ignored(syscall.SIGHUP) {
		t.Fatal("non-serve command unexpectedly ignored SIGHUP")
	}

	var payload struct {
		MCPJSON struct {
			MCPServers struct {
				AMDL struct {
					Command string   `json:"command"`
					Args    []string `json:"args"`
				} `json:"amdl"`
			} `json:"mcpServers"`
		} `json:"mcp_json"`
	}
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("unmarshal cli setup stdout (%q): %v", stdout, err)
	}
	got := payload.MCPJSON.MCPServers.AMDL
	if got.Command != "/opt/amdl-desktop" {
		t.Fatalf("mcp command = %q, want /opt/amdl-desktop", got.Command)
	}
	wantArgs := []string{"--cli", "mcp", "--server", "http://127.0.0.1:18080"}
	if !reflect.DeepEqual(got.Args, wantArgs) {
		t.Fatalf("mcp args = %v, want %v", got.Args, wantArgs)
	}

	badCode, _, _ := runProcessCaptured(t, []string{"not-a-real-subcommand"}, Options{})
	if badCode == 0 {
		t.Fatal("unknown subcommand returned exit code 0, want non-zero")
	}
}

func TestRunProcessServeIgnoresSIGHUP(t *testing.T) {
	unignoreSIGHUP(t)

	if signal.Ignored(syscall.SIGHUP) {
		t.Fatal("SIGHUP still ignored before RunProcess(serve)")
	}
	code, _, stderr := runProcessCaptured(t, []string{"serve", "--help"}, Options{})
	if code != 0 {
		t.Fatalf("serve --help exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !signal.Ignored(syscall.SIGHUP) {
		t.Fatal("RunProcess(serve) did not ignore SIGHUP")
	}
}
