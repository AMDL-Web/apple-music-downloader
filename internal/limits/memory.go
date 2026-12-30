package limits

import (
	"sync"

	"amdl/internal/sysproc"
)

// ConstrainedCgroupThreshold is the container cgroup memory ceiling at or below
// which AMDL trims caches, segment buffers, and speculative hedge fan-out.
const ConstrainedCgroupThreshold int64 = 768 << 20

// Use one process-wide budget for pool sizing and per-track decisions.
// Walking procfs and every ancestor cgroup for each track is expensive.
var constrainedMemory = sync.OnceValue(func() bool {
	limit, ok := sysproc.CgroupMemoryLimit()
	return ok && limit <= ConstrainedCgroupThreshold
})

// ConstrainedMemory reports whether the Linux cgroup memory limit at first
// use was at or below ConstrainedCgroupThreshold.
func ConstrainedMemory() bool {
	return constrainedMemory()
}
