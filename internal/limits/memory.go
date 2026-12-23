package limits

import "amdl/internal/sysproc"

// ConstrainedCgroupThreshold is the container cgroup memory ceiling at or below
// which AMDL trims caches, segment buffers, and speculative hedge fan-out.
const ConstrainedCgroupThreshold int64 = 768 << 20

// ConstrainedMemory reports whether the process is running inside a Linux
// cgroup whose finite memory limit is at or below ConstrainedCgroupThreshold.
func ConstrainedMemory() bool {
	limit, ok := sysproc.CgroupMemoryLimit()
	return ok && limit <= ConstrainedCgroupThreshold
}
