//go:build !windows

package db

import (
	"os"
	"syscall"
)

func cloudStamp(path string, info os.FileInfo) (cloudFileStamp, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return cloudFileStamp{}, &os.PathError{Op: "stat", Path: path, Err: os.ErrInvalid}
	}
	return cloudFileStamp{Device: uint64(stat.Dev), Index: uint64(stat.Ino), Size: info.Size(), Modified: info.ModTime().UnixNano()}, nil
}
