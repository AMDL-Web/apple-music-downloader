package db

import (
	"os"

	"golang.org/x/sys/windows"
)

// Windows can preserve a replaced file's creation time. Compare the volume
// and file index from its handle, the same identity os.SameFile uses.
func cloudStamp(path string, info os.FileInfo) (cloudFileStamp, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return cloudFileStamp{}, err
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return cloudFileStamp{}, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)
	var data windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &data); err != nil {
		return cloudFileStamp{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return cloudFileStamp{Device: uint64(data.VolumeSerialNumber), Index: uint64(data.FileIndexHigh)<<32 | uint64(data.FileIndexLow), Size: info.Size(), Modified: info.ModTime().UnixNano()}, nil
}
