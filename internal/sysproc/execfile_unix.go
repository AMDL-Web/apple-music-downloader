//go:build unix

package sysproc

import (
	"bytes"
	"io"
	"os"
	"syscall"
)

// WriteExecutable writes r to dst with perm while holding syscall.ForkLock for
// reading, so no concurrent fork+exec in this process can inherit the open
// writable descriptor and trigger ETXTBSY when dst is executed immediately
// after (https://go.dev/issue/22315).
func WriteExecutable(dst string, r io.Reader, perm os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// WriteExecutableFile writes data to path with perm without exposing the
// writable descriptor to concurrent fork+exec calls.
func WriteExecutableFile(path string, data []byte, perm os.FileMode) error {
	return WriteExecutable(path, bytes.NewReader(data), perm)
}
