//go:build windows

package buildinfo

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func detectPlatformDetails() []string {
	v := windows.RtlGetVersion()
	if v == nil || v.MajorVersion == 0 {
		return nil
	}
	return []string{fmt.Sprintf("Windows %d.%d.%d", v.MajorVersion, v.MinorVersion, v.BuildNumber)}
}
