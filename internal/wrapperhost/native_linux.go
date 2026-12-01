package wrapperhost

import (
	"os"
	"os/exec"
	"syscall"
)

// tieNative has the kernel send the native manager SIGTERM when this
// process dies: the manager then stops the wrapper-lite processes it started,
// which live in their own process groups.
func tieNative(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}

// terminate asks a native manager to stop its accounts and exit.
func terminate(p *os.Process) error { return p.Signal(syscall.SIGTERM) }
