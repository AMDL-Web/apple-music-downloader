//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly && !windows

package api

import "errors"

func inspectDisk(path string) (diskDetails, error) {
	if path == "" {
		return diskDetails{}, errors.New("no directory configured")
	}
	return diskDetails{}, errors.New("disk inspection is not supported on this platform")
}

func dirWritable(string) bool { return false }
