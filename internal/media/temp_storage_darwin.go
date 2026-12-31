//go:build darwin

package media

import (
	"bytes"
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
	if sfs.Flags&unix.MNT_LOCAL == 0 {
		return false
	}
	raw := sfs.Fstypename[:]
	if i := bytes.IndexByte(raw, 0); i >= 0 {
		raw = raw[:i]
	}
	switch strings.ToLower(string(raw)) {
	case "smbfs", "nfs", "afpfs", "webdav", "ftp", "osxfuse", "macfuse":
		return false
	default:
		return true
	}
}

func sameFilesystem(dirA, dirB string) (same, known bool) {
	var stA, stB unix.Stat_t
	if unix.Stat(dirA, &stA) != nil || unix.Stat(dirB, &stB) != nil {
		return false, false
	}
	return stA.Dev == stB.Dev, true
}
