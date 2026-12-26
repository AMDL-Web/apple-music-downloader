//go:build freebsd

package api

import (
	"bytes"
	"fmt"
	"strings"

	"golang.org/x/sys/unix"
)

func inspectDisk(path string) (diskDetails, error) {
	probePath, err := resolveInspectableDir(path, dirWritable)
	if err != nil {
		return diskDetails{}, err
	}
	path = probePath
	var sfs unix.Statfs_t
	if err := unix.Statfs(path, &sfs); err != nil {
		return diskDetails{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	bsize := uint64(sfs.Bsize)
	var avail uint64
	if sfs.Bavail > 0 {
		avail = uint64(sfs.Bavail) * bsize
	}
	fsType := strings.ToLower(freebsdCString(sfs.Fstypename[:]))
	isNet := (sfs.Flags & unix.MNT_LOCAL) == 0
	if !isNet {
		switch fsType {
		case "nfs", "nfs4", "smbfs", "cifs":
			isNet = true
		}
	}
	out := diskDetails{
		FreeBytes:  avail,
		TotalBytes: uint64(sfs.Blocks) * bsize,
		FSType:     fsType,
		IsNetwork:  isNet,
	}
	var fi unix.Stat_t
	if err := unix.Stat(path, &fi); err == nil {
		id := fmt.Sprintf("freebsd:fsid:%d:%d:dev:%d", sfs.Fsid.Val[0], sfs.Fsid.Val[1], fi.Dev)
		out.VolumeID = id
		out.FSID = id
	}
	return out, nil
}

func freebsdCString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

func dirWritable(path string) bool {
	return unix.Access(path, unix.W_OK|unix.X_OK) == nil
}
