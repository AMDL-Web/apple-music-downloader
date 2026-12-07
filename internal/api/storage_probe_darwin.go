//go:build darwin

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
	if err != nil {
		return nil, false, err
	}
	_, _ = unix.FcntlInt(f.Fd(), unix.F_NOCACHE, 1)
	return f, false, nil
}

func openProbeReadFile(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	_, _ = unix.FcntlInt(f.Fd(), unix.F_NOCACHE, 1)
	return f, nil
}

func dropProbeFileCache(*os.File) {}
