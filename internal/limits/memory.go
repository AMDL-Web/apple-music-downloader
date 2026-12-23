package limits

import (
	"os"
	"runtime"

	"amdl/internal/sysproc"
)

// ConstrainedCgroupThreshold is the container cgroup memory ceiling at or below
// which AMDL trims caches, segment buffers, and speculative hedge fan-out.
const ConstrainedCgroupThreshold int64 = 768 << 20

// ConstrainedMemory also covers mobile browser workers, where the page,
// buffered audio and download filesystem share the process memory budget.
func ConstrainedMemory() bool {
	if runtime.GOOS == "js" && os.Getenv("BROWSER_CONSTRAINED_MEMORY") == "1" {
		return true
	}
	limit, ok := sysproc.CgroupMemoryLimit()
	return ok && limit <= ConstrainedCgroupThreshold
}
