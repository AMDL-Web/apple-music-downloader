//go:build unix

package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestExecHookTimeoutKillsProcessGroup verifies that when an exec hook times
// out, not just the direct `sh` process but the whole process group it spawned
// is killed — so a grandchild the script backgrounded does not outlive the
// hook. Without Setpgid + group kill, exec.CommandContext would leave the
// grandchild running.
func TestExecHookTimeoutKillsProcessGroup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")

	// Background a long-lived grandchild, record its PID, then keep the shell
	// itself alive long enough to be killed by the timeout.
	command := "sleep 30 & echo $! > " + pidFile + "; sleep 30"
	entry := Entry{Name: "slow", Type: "exec", Events: []string{"job_finished"}, Command: command}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := (&execRunner{}).Run(ctx, entry, Payload{Event: "job_finished"})
	if err == nil {
		t.Fatal("Run returned nil, want an error from the timed-out exec hook")
	}
	if elapsed := time.Since(start); elapsed > 6*time.Second {
		t.Fatalf("Run took %s; WaitDelay should bound the post-cancel wait", elapsed)
	}

	pid := readPIDFile(t, pidFile)
	if pid <= 0 {
		t.Fatalf("read grandchild pid = %d, want a positive pid", pid)
	}

	// The grandchild must die once the group is killed. Poll briefly because
	// reparenting to init and reaping take a moment.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return // gone
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Best-effort cleanup if the test is about to fail.
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	t.Fatalf("grandchild pid %d still alive after hook timeout; process group was not killed", pid)
}

func readPIDFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			if s := strings.TrimSpace(string(raw)); s != "" {
				pid, convErr := strconv.Atoi(s)
				if convErr == nil {
					return pid
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid file %s not written in time", path)
	return 0
}

// A failing script that floods stderr must not put megabytes into the
// hook_failed message; the end of its output, where the reason usually is,
// survives.
func TestExecHookFailureKeepsOnlyTheStderrTail(t *testing.T) {
	t.Parallel()
	entry := Entry{Name: "noisy", Type: "exec", Events: []string{"job_finished"},
		Command: "i=0; while [ $i -lt 2000 ]; do echo 'noise noise noise noise noise noise noise' >&2; i=$((i+1)); done; echo 'the real reason' >&2; exit 3"}
	err := (&execRunner{}).Run(context.Background(), entry, Payload{Event: "job_finished"})
	if err == nil {
		t.Fatal("Run returned nil for a command that exits 3")
	}
	msg := err.Error()
	if !strings.Contains(msg, "the real reason") {
		t.Errorf("error does not end with the last stderr line: %.200q", msg)
	}
	if len(msg) > stderrTailBytes+256 {
		t.Errorf("error message is %d bytes, want at most the %d-byte stderr tail plus the exit status", len(msg), stderrTailBytes)
	}
}

// The backend's own AMDL_* variables, secrets included, never reach a hook
// process.
func TestExecHookDoesNotInheritBackendVariables(t *testing.T) {
	t.Setenv("AMDL_CATALOG_MEDIA_USER_TOKEN", "secret")
	t.Setenv("HOOK_TEST_INHERITED", "kept")
	entry := Entry{Name: "env", Type: "exec", Events: []string{"job_finished"},
		Command: `test -z "${AMDL_CATALOG_MEDIA_USER_TOKEN+set}" && test "$HOOK_TEST_INHERITED" = kept && test "$AMDL_JOB_ID" = job_1`}
	if err := (&execRunner{}).Run(context.Background(), entry, Payload{Event: "job_finished", Job: JobPayload{ID: "job_1"}}); err != nil {
		t.Fatalf("hook environment check failed: %v", err)
	}
}

// TestExecHookGracefulSIGTERMAllowsCleanup verifies that a cancelled/timed-out
// script receives SIGTERM first and has a grace window to finish atomic cleanup
// before SIGKILL is sent.
func TestExecHookGracefulSIGTERMAllowsCleanup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	readyFile := filepath.Join(dir, "ready")
	cleanedFile := filepath.Join(dir, "cleaned")

	cmd := "trap 'echo cleaned > " + cleanedFile + "; exit 0' TERM; echo ready > " + readyFile + "; while true; do sleep 0.05; done"
	entry := Entry{Name: "graceful", Type: "exec", Events: []string{"job_finished"}, Command: cmd}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- (&execRunner{}).Run(ctx, entry, Payload{Event: "job_finished"})
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(readyFile); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(readyFile); err != nil {
		t.Fatalf("script never reached ready state")
	}

	cancel()
	err := <-done
	if err == nil {
		t.Fatal("Run returned nil after context cancellation, want cancellation error")
	}
	if raw, readErr := os.ReadFile(cleanedFile); readErr != nil || strings.TrimSpace(string(raw)) != "cleaned" {
		t.Fatalf("cleanup marker = %q (err=%v), want SIGTERM trap to write 'cleaned'", string(raw), readErr)
	}
}

// TestExecHookEscalatesToSIGKILLWhenGrandchildIgnoresSIGTERM covers both
// Astra's Unix edge cases: a grandchild that ignores SIGTERM while holding
// stderr open (killed after grace) and a grandchild that ignores SIGTERM after
// closing stdio pipes (reaped immediately when the shell exits).
func TestExecHookEscalatesToSIGKILLWhenGrandchildIgnoresSIGTERM(t *testing.T) {
	origGrace := execGracePeriod
	execGracePeriod = 250 * time.Millisecond
	t.Cleanup(func() { execGracePeriod = origGrace })

	t.Run("grandchild holds stderr pipe open", func(t *testing.T) {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "child.pid")
		// Grandchild traps TERM and keeps stderr open; shell exits on TERM.
		cmd := `(trap '' TERM; sleep 30) & echo $! > ` + pidFile + `; sleep 30`
		entry := Entry{Name: "pipe-holder", Type: "exec", Events: []string{"job_finished"}, Command: cmd}

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		err := (&execRunner{}).Run(ctx, entry, Payload{Event: "job_finished"})
		if err == nil {
			t.Fatal("Run returned nil, want timeout error")
		}
		if elapsed := time.Since(start); elapsed > 4*time.Second {
			t.Fatalf("Run took %s, expected SIGKILL escalation shortly after grace period", elapsed)
		}
		pid := readPIDFile(t, pidFile)
		assertPIDDead(t, pid)
	})

	t.Run("grandchild closed stdio pipes and ignores TERM", func(t *testing.T) {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "detached.pid")
		cmd := `(trap '' TERM; exec </dev/null >/dev/null 2>&1; sleep 30) & echo $! > ` + pidFile + `; sleep 30`
		entry := Entry{Name: "detached", Type: "exec", Events: []string{"job_finished"}, Command: cmd}

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		err := (&execRunner{}).Run(ctx, entry, Payload{Event: "job_finished"})
		if err == nil {
			t.Fatal("Run returned nil, want timeout error")
		}
		pid := readPIDFile(t, pidFile)
		assertPIDDead(t, pid)
	})
}

func assertPIDDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("pid %d still alive after hook cancellation", pid)
}
