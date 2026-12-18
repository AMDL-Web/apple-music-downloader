//go:build windows

package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestExecHookWindowsStdinEnvQuotesAndSecretStrip(t *testing.T) {
	t.Setenv("amdl_catalog_media_user_token", "top-secret")
	t.Setenv("HOOK_WIN_KEPT", "yes")

	dir := t.TempDir()
	// Include a space in the output path to exercise cmd.exe /s /c quote preservation.
	outPath := filepath.Join(dir, "with space", "out.txt")
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := `findstr "^" > "` + outPath + `" && echo %AMDL_JOB_ID%:%HOOK_WIN_KEPT%:%amdl_catalog_media_user_token% >> "` + outPath + `"`
	entry := Entry{Name: "win-env", Type: "exec", Events: []string{"job_finished"}, Command: cmd}
	err := (&execRunner{}).Run(context.Background(), entry, Payload{
		Event: "job_finished",
		Job:   JobPayload{ID: "job_win_1", Status: "completed"},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, `"job_win_1"`) {
		t.Errorf("stdin JSON payload missing from output: %q", text)
	}
	if !strings.Contains(text, "job_win_1:yes:") {
		t.Errorf("expected AMDL_JOB_ID and HOOK_WIN_KEPT in output: %q", text)
	}
	if strings.Contains(text, "top-secret") {
		t.Errorf("lowercase amdl_* backend secret leaked into Windows exec hook: %q", text)
	}
}

func TestExecHookWindowsStderrTailOnFailure(t *testing.T) {
	t.Parallel()
	entry := Entry{
		Name:    "win-fail",
		Type:    "exec",
		Events:  []string{"job_finished"},
		Command: "echo hook failed reason 1>&2 && exit /b 7",
	}
	err := (&execRunner{}).Run(context.Background(), entry, Payload{Event: "job_finished"})
	if err == nil {
		t.Fatal("Run() error = nil, want exit status 7")
	}
	msg := err.Error()
	if !strings.Contains(msg, "exit status 7") || !strings.Contains(msg, "hook failed reason") {
		t.Fatalf("error = %q, want exit status 7 and stderr reason", msg)
	}
}

// TestExecHookWindowsTimeoutKillsProcessTree verifies that cancelling or timing
// out a Windows exec hook terminates not only cmd.exe but also a detached
// grandchild process spawned inside it via the Job Object.
func TestExecHookWindowsTimeoutKillsProcessTree(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "grandchild.pid")

	// Spawn a long-lived PowerShell grandchild that writes its own PID and
	// sleeps for 60s, while cmd.exe also waits.
	psScript := "$PID | Out-File -Encoding ascii -NoNewline '" + strings.ReplaceAll(pidFile, "'", "''") + "'; Start-Sleep -Seconds 60"
	cmd := `powershell.exe -NoProfile -NonInteractive -Command "` + psScript + `"`
	entry := Entry{Name: "win-slow", Type: "exec", Events: []string{"job_finished"}, Command: cmd}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- (&execRunner{}).Run(ctx, entry, Payload{Event: "job_finished"})
	}()

	// Wait until grandchild has actually started and written its PID.
	pid := waitForWindowsPIDFile(t, pidFile, 10*time.Second)

	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Run() returned nil after cancel, want error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run() did not return promptly after cancel")
	}

	// Verify the grandchild PID is gone (terminated by Job Object).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !windowsProcessAlive(pid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("grandchild pid %d still alive after Job Object termination", pid)
}

func waitForWindowsPIDFile(t *testing.T, path string, limit time.Duration) uint32 {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path); err == nil {
			if s := strings.TrimSpace(string(raw)); s != "" {
				if v, convErr := strconv.ParseUint(s, 10, 32); convErr == nil && v > 0 {
					return uint32(v)
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("grandchild pid file %s not written within %s", path, limit)
	return 0
}

func windowsProcessAlive(pid uint32) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}
