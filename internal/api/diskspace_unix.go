//go:build openbsd || netbsd || dragonfly

package api

import (
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

func inspectDisk(path string) (diskDetails, error) {
	probePath, err := resolveInspectableDir(path, dirWritable)
	if err != nil {
		return diskDetails{}, err
	}
	path = probePath
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return diskDetails{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	bsize := uint64(st.Bsize)
	out := diskDetails{
		FreeBytes:  uint64(st.Bavail) * bsize,
		TotalBytes: uint64(st.Blocks) * bsize,
	}
	var fi syscall.Stat_t
	if err := syscall.Stat(path, &fi); err == nil {
		id := fmt.Sprintf("dev:%d", fi.Dev)
		out.VolumeID = id
		out.FSID = id
	}
	return out, nil
}

func dirWritable(path string) bool {
	return unix.Access(path, unix.W_OK|unix.X_OK) == nil
}
