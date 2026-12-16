//go:build !darwin && !linux && !windows

package cliinstall

import "errors"

func checkPlatform() Status {
	return Status{State: StateUnavailable, Reason: ReasonUnsupported}
}

func installPlatform(_ bool) (Status, error) {
	return checkPlatform(), errors.New("command-line tool installation is not supported on this platform")
}

func uninstallPlatform() (Status, error) {
	return checkPlatform(), nil
}
