//go:build linux

package media

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func tempDirIsFastLocal(dir string) bool {
	target := existingTempAncestor(dir)
	if target == "" {
		return false
	}
	var sfs unix.Statfs_t
	if err := unix.Statfs(target, &sfs); err != nil {
		return false
	}
	if isLinuxNetworkFSMagic(int64(sfs.Type)) {
		return false
	}
	if sfs.Type == unix.TMPFS_MAGIC || sfs.Type == unix.RAMFS_MAGIC {
		return true
	}
	var st unix.Stat_t
	if err := unix.Stat(target, &st); err == nil {
		major := unix.Major(uint64(st.Dev))
		minor := unix.Minor(uint64(st.Dev))
		if major != 0 && isLinuxRotationalDevice(major, minor) {
			return false
		}
	}
	return true
}

func isLinuxNetworkFSMagic(magic int64) bool {
	switch magic {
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
		return true
	default:
		return false
	}
}

func isLinuxRotationalDevice(major, minor uint32) bool {
	devLink := fmt.Sprintf("/sys/dev/block/%d:%d", major, minor)
	resolved, err := filepath.EvalSymlinks(devLink)
	if err != nil {
		return false
	}
	for _, candidate := range []string{
		filepath.Join(resolved, "queue", "rotational"),
		filepath.Join(filepath.Dir(resolved), "queue", "rotational"),
	} {
		data, err := os.ReadFile(candidate)
		if err == nil {
			return strings.TrimSpace(string(data)) == "1"
		}
	}
	return false
}
