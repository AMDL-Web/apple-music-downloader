//go:build windows

package api

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winFileFlagNoBuffering  = 0x20000000
	winFileFlagWriteThrough = 0x80000000
)

func alignedProbeBuffer(size int) []byte {
	raw := make([]byte, size+storageProbeAlignBytes)
	addr := uintptr(unsafe.Pointer(&raw[0]))
	rem := int(addr % storageProbeAlignBytes)
	off := 0
	if rem != 0 {
		off = storageProbeAlignBytes - rem
	}
	return raw[off : off+size]
}

func openProbeWriteFile(path string) (*os.File, bool, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err == nil {
		h, cerr := windows.CreateFile(
			p,
			windows.GENERIC_WRITE,
			0,
			nil,
			windows.CREATE_NEW,
			windows.FILE_ATTRIBUTE_TEMPORARY|winFileFlagNoBuffering|winFileFlagWriteThrough,
			0,
		)
		if cerr == nil {
			return os.NewFile(uintptr(h), path), true, nil
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	return f, false, err
}

func openProbeReadFile(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err == nil {
		h, cerr := windows.CreateFile(
			p,
			windows.GENERIC_READ,
			windows.FILE_SHARE_READ,
			nil,
			windows.OPEN_EXISTING,
			winFileFlagNoBuffering,
			0,
		)
		if cerr == nil {
			return os.NewFile(uintptr(h), path), nil
		}
	}
	return os.Open(path)
}

func dropProbeFileCache(*os.File) {}
