//go:build !linux

package sysproc

// CgroupMemoryLimit returns (0, false) on platforms without Linux cgroups.
func CgroupMemoryLimit() (int64, bool) {
	return 0, false
}
