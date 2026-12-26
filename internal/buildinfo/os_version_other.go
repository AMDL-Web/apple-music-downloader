//go:build !darwin && !windows && !linux

package buildinfo

func detectPlatformDetails() []string {
	return nil
}
