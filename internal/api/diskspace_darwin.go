//go:build darwin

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
	fsType := strings.ToLower(cString(sfs.Fstypename[:]))
	mntFrom := cString(sfs.Mntfromname[:])
	isNet := isDarwinNetworkFS(fsType)
	volID := fmt.Sprintf("darwin:fsid:%d:%d", sfs.Fsid.Val[0], sfs.Fsid.Val[1])

	out := diskDetails{
		FreeBytes:  uint64(sfs.Bavail) * bsize,
		TotalBytes: uint64(sfs.Blocks) * bsize,
		VolumeID:   volID,
		FSID:       volID,
		FSType:     fsType,
		IsNetwork:  isNet,
	}
	if !isNet {
		out.PhysicalDiskID = darwinWholeDisk(mntFrom)
	}
	return out, nil
}

func cString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

func isDarwinNetworkFS(fsType string) bool {
	switch fsType {
	case "smbfs", "nfs", "afpfs", "webdav", "ftp", "osxfuse", "macfuse":
		return true
	default:
		return false
	}
}

// darwinWholeDisk strips APFS/GPT slice suffixes from a BSD disk device path
// such as "/dev/disk3s1s1" or "/dev/disk4s2" -> "darwin:disk3".
func darwinWholeDisk(mntFrom string) string {
	dev, ok := strings.CutPrefix(mntFrom, "/dev/")
	if !ok || !strings.HasPrefix(dev, "disk") {
		return ""
	}
	rest := dev[len("disk"):]
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i == 0 {
		return ""
	}
	return "darwin:disk" + rest[:i]
}

func dirWritable(path string) bool {
	return unix.Access(path, unix.W_OK|unix.X_OK) == nil
}
