//go:build !unix

package sysproc

import (
	"bytes"
	"io"
	"os"
)

// WriteExecutable writes r to dst with perm.
func WriteExecutable(dst string, r io.Reader, perm os.FileMode) error {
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

// WriteExecutableFile writes data to path with perm.
func WriteExecutableFile(path string, data []byte, perm os.FileMode) error {
	return WriteExecutable(path, bytes.NewReader(data), perm)
}
