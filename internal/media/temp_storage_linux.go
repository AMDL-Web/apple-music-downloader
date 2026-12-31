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

// sameFilesystem reports whether existing directories dirA and dirB reside on
// the same filesystem mount so os.Rename can move files between them without
// EXDEV. It follows directory symlinks just like rename(2). When stat fails,
// known is false and callers must fall back to the default rename-then-EXDEV
// path.
func sameFilesystem(dirA, dirB string) (same, known bool) {
	var stxA, stxB unix.Statx_t
	errA := unix.Statx(unix.AT_FDCWD, dirA, 0, unix.STATX_MNT_ID, &stxA)
	errB := unix.Statx(unix.AT_FDCWD, dirB, 0, unix.STATX_MNT_ID, &stxB)
	if errA == nil && errB == nil {
		if stxA.Dev_major != stxB.Dev_major || stxA.Dev_minor != stxB.Dev_minor {
			return false, true
		}
		if stxA.Mask&unix.STATX_MNT_ID != 0 && stxB.Mask&unix.STATX_MNT_ID != 0 && stxA.Mnt_id != stxB.Mnt_id {
			return false, true
		}
		return true, true
	}
	var stA, stB unix.Stat_t
	if unix.Stat(dirA, &stA) != nil || unix.Stat(dirB, &stB) != nil {
		return false, false
	}
	return stA.Dev == stB.Dev, true
}
