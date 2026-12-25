//go:build !unix && !windows

package hooks

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"time"

	"amdl/internal/sysproc"
)

// runExecCommand runs entry.Command via sh -c on non-Unix platforms that do
// not provide a dedicated runner.
func runExecCommand(ctx context.Context, entry Entry, stdin []byte, env []string, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, "sh", "-c", entry.Command)
	cmd.Dir = entry.Workdir
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second
	sysproc.NoConsole(cmd)
	return cmd.Run()
}
