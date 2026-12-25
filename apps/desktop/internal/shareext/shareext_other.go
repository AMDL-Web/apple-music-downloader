//go:build !darwin

package shareext

import "errors"

func checkPlatform() Status { return Status{State: StateUnavailable} }

func setEnabledPlatform(bool) (Status, error) {
	return Status{State: StateUnavailable}, errors.New("macOS Share Extension is only available on macOS")
}
