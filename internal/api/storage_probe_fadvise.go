//go:build linux || freebsd

package api

import (
	"os"

	"golang.org/x/sys/unix"
)

func alignedProbeBuffer(size int) []byte {
	return make([]byte, size)
}

func openProbeWriteFile(path string) (*os.File, bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	return f, false, err
}

func openProbeReadFile(path string) (*os.File, error) {
	return os.Open(path)
}

func dropProbeFileCache(f *os.File) {
	if f == nil {
		return
	}
	_ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
}
