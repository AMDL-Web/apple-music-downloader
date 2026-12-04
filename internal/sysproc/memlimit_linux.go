//go:build linux

package sysproc

import (
	"os"
	"strconv"
	"strings"
)

const (
	// minCgroupMemoryBytes ignores implausibly small limits (e.g. corrupt or
	// synthetic entries) so we never throttle Go's GC into a spin loop.
	minCgroupMemoryBytes = 128 << 20
	// maxCgroupMemoryBytes treats huge sentinel values (such as cgroup v1's
	// PAGE_COUNTER_MAX ~9 EiB or multi-TiB hosts) as effectively unbounded.
	maxCgroupMemoryBytes = 64 << 30
)

// CgroupMemoryLimit returns the container's finite Linux cgroup memory limit
// in bytes when one is configured (cgroup v2 memory.max, falling back to
// cgroup v1 memory.limit_in_bytes). It reports (0, false) on bare-metal hosts
// or unbounded cgroups.
func CgroupMemoryLimit() (int64, bool) {
	return parseCgroupMemoryLimit(
		"/sys/fs/cgroup/memory.max",
		"/sys/fs/cgroup/memory/memory.limit_in_bytes",
	)
}

func parseCgroupMemoryLimit(paths ...string) (int64, bool) {
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if limit, ok := parseMemoryLimitValue(string(raw)); ok {
			return limit, true
		}
	}
	return 0, false
}

func parseMemoryLimitValue(raw string) (int64, bool) {
	text := strings.TrimSpace(raw)
	if text == "" || text == "max" {
		return 0, false
	}
	v, err := strconv.ParseInt(text, 10, 64)
	if err != nil || v < minCgroupMemoryBytes || v > maxCgroupMemoryBytes {
		return 0, false
	}
	return v, true
}
