//go:build !linux

package wrapperhost

import (
	"os"
	"os/exec"
)

func tieNative(*exec.Cmd) {}

func terminate(p *os.Process) error { return p.Kill() }
