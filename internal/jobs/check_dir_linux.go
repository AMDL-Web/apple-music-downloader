//go:build linux

package jobs

import (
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
	switch int64(sfs.Type) {
	case 0x6969, // NFS_SUPER_MAGIC
		0xFF534D42, // CIFS_MAGIC_NUMBER
		0xFE534D42, // SMB2_MAGIC_NUMBER
		0x517B,     // SMB_SUPER_MAGIC
		0x65735546, // FUSE_SUPER_MAGIC
		0x01021997, // V9FS_MAGIC
		0x00C36400, // CEPH_SUPER_MAGIC
		0x5346414F, // AFS_SUPER_MAGIC
		0x564C,     // NCP_SUPER_MAGIC
		0x73757245: // CODA_SUPER_MAGIC
		return false
	default:
		return true
	}
}
