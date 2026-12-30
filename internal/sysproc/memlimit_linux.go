//go:build linux

package sysproc

import (
	"os"
	"path/filepath"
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

// CgroupMemoryLimit returns the smallest finite memory limit applying to
// this process, including limits inherited from ancestor cgroups.
func CgroupMemoryLimit() (int64, bool) {
	return cgroupMemoryLimitAt("/proc/self/cgroup", "/sys/fs/cgroup")
}

func cgroupMemoryLimitAt(proc, root string) (int64, bool) {
	const v2, v1 = "memory.max", "memory.limit_in_bytes"
	memoryRoot := filepath.Join(root, "memory")
	var paths []string
	// A missing procfs entry still leaves the two mount roots to check.
	raw, _ := os.ReadFile(proc)
	for line := range strings.SplitSeq(string(raw), "\n") {
		id, rest, _ := strings.Cut(line, ":")
		controllers, dir, ok := strings.Cut(rest, ":")
		if !ok || !filepath.IsAbs(dir) {
			continue
		}
		base, name := root, v2
		var alternate string
		if id == "0" && controllers == "" {
			// Hybrid hosts can mount the v2 hierarchy below the v1 tree.
			alternate = filepath.Join(root, "unified")
		} else {
			if !strings.Contains(","+controllers+",", ",memory,") {
				continue
			}
			base, name = memoryRoot, v1
			// A combined v1 mount need not have a "memory" symlink.
			if controllers != "memory" && !strings.ContainsAny(controllers, `/\`) && !strings.Contains(controllers, "..") {
				alternate = filepath.Join(root, controllers)
			}
		}
		if alternate != "" {
			paths = append(paths, filepath.Join(alternate, name))
		}
		// Clean the absolute membership path before joining so ".." in a
		// namespace-relative view can never walk above the mount.
		for dir = filepath.Clean(dir); dir != "/"; dir = filepath.Dir(dir) {
			paths = append(paths, filepath.Join(base, dir, name))
			if alternate != "" {
				paths = append(paths, filepath.Join(alternate, dir, name))
			}
		}
	}
	return parseCgroupMemoryLimit(append(paths, filepath.Join(root, v2), filepath.Join(memoryRoot, v1))...)
}

func parseCgroupMemoryLimit(paths ...string) (int64, bool) {
	var smallest int64
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if limit, ok := parseMemoryLimitValue(string(raw)); ok && (smallest == 0 || limit < smallest) {
			smallest = limit
		}
	}
	return smallest, smallest != 0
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
