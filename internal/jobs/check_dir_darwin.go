//go:build darwin

package jobs

import (
	"bytes"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

type localFSDevCache struct {
	mu         sync.RWMutex
	localByDev map[uint64]bool
}

func newLocalFSDevCache() *localFSDevCache {
	return &localFSDevCache{localByDev: make(map[uint64]bool)}
}

func (c *localFSDevCache) isLocal(dev uint64, dir string) bool {
	c.mu.RLock()
	local, ok := c.localByDev[dev]
	c.mu.RUnlock()
	if ok {
		return local
	}
	local = isLocalPOSIXFS(dir)
	c.mu.Lock()
	c.localByDev[dev] = local
	c.mu.Unlock()
	return local
}

func statLocalDirIdentity(dir string, devCache *localFSDevCache) (dirIdentity, bool) {
	var st unix.Stat_t
	if err := unix.Stat(dir, &st); err != nil {
		return dirIdentity{}, false
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return dirIdentity{}, false
	}
	dev := uint64(st.Dev)
	if devCache != nil && !devCache.isLocal(dev, dir) {
		return dirIdentity{}, false
	}
	if devCache == nil && !isLocalPOSIXFS(dir) {
		return dirIdentity{}, false
	}
	return dirIdentity{
		dev:     dev,
		ino:     uint64(st.Ino),
		mtimeNS: st.Mtim.Nano(),
		ctimeNS: st.Ctim.Nano(),
	}, true
}

func isLocalPOSIXFS(dir string) bool {
	var sfs unix.Statfs_t
	if err := unix.Statfs(dir, &sfs); err != nil {
		return false
	}
	if sfs.Flags&unix.MNT_LOCAL == 0 {
		return false
	}
	raw := make([]byte, 0, len(sfs.Fstypename))
	for _, c := range sfs.Fstypename {
		if c == 0 {
			break
		}
		raw = append(raw, byte(c))
	}
	switch strings.ToLower(string(bytes.TrimSpace(raw))) {
	case "smbfs", "nfs", "afpfs", "webdav", "ftp", "osxfuse", "macfuse", "fusefs":
		return false
	default:
		return true
	}
}
