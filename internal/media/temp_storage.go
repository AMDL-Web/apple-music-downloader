package media

import (
	"os"
	"path/filepath"
	"runtime"
)

const maxLocalLiveDecryptSessions = 6

// liveDecryptSlotsForTempDir picks the concurrent speculative live-decrypt
// session cap for tempDir. Network filesystems, confirmed spinning HDDs, and
// low-core (<4 CPU) hosts stay at the conservative cap (2) so concurrent
// downloads do not contend on slow I/O; multi-core hosts with fast local
// storage scale up to 6 so album tail tracks overlap FLAC/M4A processing with
// their downloads.
func liveDecryptSlotsForTempDir(decryptSlots int, tempDir string) int {
	return liveDecryptSlotsForStorage(decryptSlots, runtime.GOMAXPROCS(0), tempDirIsFastLocal(tempDir))
}

func liveDecryptSlotsForStorage(decryptSlots, maxProcs int, localFast bool) int {
	if localFast && maxProcs >= 4 {
		return min(max(decryptSlots, 1), maxLocalLiveDecryptSessions)
	}
	return liveDecryptSlots(decryptSlots)
}

func existingTempAncestor(dir string) string {
	if dir == "" {
		return ""
	}
	cur := filepath.Clean(dir)
	for {
		if _, err := os.Stat(cur); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}
