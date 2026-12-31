//go:build linux

package media

import (
	"os"

	"golang.org/x/sys/unix"
)

// fadviseDontNeed hints the Linux kernel to drop clean cached file pages after
// a committed write or sequential copy completes (following Sync) so container
// cgroup page cache does not grow unboundedly toward a tight memory limit
// (e.g. 512 MiB without swap).
func fadviseDontNeed(f *os.File) {
	if f == nil {
		return
	}
	_ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
}
