//go:build darwin

package buildinfo

import (
	"strings"

	"golang.org/x/sys/unix"
)

func detectPlatformDetails() []string {
	if v, err := unix.Sysctl("kern.osproductversion"); err == nil {
		if v = strings.TrimSpace(v); v != "" {
			return []string{"macOS " + v}
		}
	}
	if rel, err := unix.Sysctl("kern.osrelease"); err == nil {
		if rel = strings.TrimSpace(rel); rel != "" {
			return []string{"Darwin " + rel}
		}
	}
	return nil
}
