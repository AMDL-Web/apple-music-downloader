package sysproc

import (
	"os"
	"runtime/debug"
	"strings"
)

// cgroupSoftLimitFraction reserves ~22% of a container's cgroup memory ceiling
// for non-Go-heap allocations (SQLite off-heap pages, ffmpeg, page cache).
const cgroupSoftLimitFraction = 0.78

// ApplyCgroupMemoryLimit sets Go's soft memory limit to 78% of the detected
// Linux cgroup memory limit when GOMEMLIMIT is not already set by the operator.
// It returns (softLimit, cgroupLimit, true) when applied.
func ApplyCgroupMemoryLimit() (softLimit, cgroupLimit int64, applied bool) {
	if strings.TrimSpace(os.Getenv("GOMEMLIMIT")) != "" {
		return 0, 0, false
	}
	limit, ok := CgroupMemoryLimit()
	if !ok {
		return 0, 0, false
	}
	soft := int64(float64(limit) * cgroupSoftLimitFraction)
	if soft <= 0 {
		return 0, 0, false
	}
	debug.SetMemoryLimit(soft)
	return soft, limit, true
}
