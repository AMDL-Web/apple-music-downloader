//go:build !unix

package wrapperhost

import (
	"os/exec"
)

func setNativeProcGroup(*exec.Cmd) {}

func signalNativeGroup(cmd *exec.Cmd, _ bool) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}

func syncDir(string) error { return nil }
