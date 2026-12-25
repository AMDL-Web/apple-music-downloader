//go:build unix

package hooks

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"syscall"
	"time"

	"amdl/internal/sysproc"
)

// execGracePeriod is how long a cancelled or timed-out Unix exec hook's
// process group gets after SIGTERM before SIGKILL is sent. Together with
// execPipeWaitDelay (5s total), this stays well within server.hookCancelTimeout
// (10s) so hook_failed still has budget to persist on shutdown.
var execGracePeriod = 3 * time.Second

const execPipeWaitDelay = 2 * time.Second

// runExecCommand runs entry.Command in its own Unix process group. On context
// timeout or cancellation it sends SIGTERM to the process group first so
// external taggers or sync tools can finish in-flight writes cleanly, then
// escalates to SIGKILL after execGracePeriod (and always reaps detached
// grandchildren in the same process group).
func runExecCommand(ctx context.Context, entry Entry, stdin []byte, env []string, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command("sh", "-c", entry.Command)
	cmd.Dir = entry.Workdir
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = execPipeWaitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	sysproc.NoConsole(cmd)

	if err := cmd.Start(); err != nil {
		return err
	}
	pgid := cmd.Process.Pid

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	select {
	case err := <-waitCh:
		return err
	case <-ctx.Done():
		// Send SIGTERM to the entire process group first.
		if err := syscall.Kill(-pgid, syscall.SIGTERM); err != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
		timer := time.NewTimer(execGracePeriod)
		defer timer.Stop()
		select {
		case err := <-waitCh:
			// Reap any detached grandchild in the process group that closed
			// inherited pipes and ignored SIGTERM.
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			if err != nil {
				return err
			}
			return ctx.Err()
		case <-timer.C:
			if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil {
				_ = cmd.Process.Kill()
			}
			err := <-waitCh
			if err != nil {
				return err
			}
			return ctx.Err()
		}
	}
}
