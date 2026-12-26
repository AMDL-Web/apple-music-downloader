//go:build windows

package api

import (
	"encoding/binary"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const ioctlVolumeGetVolumeDiskExtents = 0x00560000

func inspectDisk(path string) (diskDetails, error) {
	probePath, err := resolveInspectableDir(path, dirWritable)
	if err != nil {
		return diskDetails{}, err
	}
	path = probePath
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return diskDetails{}, err
	}
	var avail, size, all uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, &size, &all); err != nil {
		return diskDetails{}, fmt.Errorf("GetDiskFreeSpaceEx %s: %w", path, err)
	}
	out := diskDetails{
		FreeBytes:  avail,
		TotalBytes: size,
	}

	volRootBuf := make([]uint16, windows.MAX_LONG_PATH)
	if err := windows.GetVolumePathName(p, &volRootBuf[0], uint32(len(volRootBuf))); err == nil {
		volRoot := windows.UTF16ToString(volRootBuf)
		volRootPtr, _ := windows.UTF16PtrFromString(volRoot)
		if volRootPtr != nil {
			dt := windows.GetDriveType(volRootPtr)
			out.IsNetwork = dt == windows.DRIVE_REMOTE

			var fsNameBuf [64]uint16
			if err := windows.GetVolumeInformation(volRootPtr, nil, 0, nil, nil, nil, &fsNameBuf[0], uint32(len(fsNameBuf))); err == nil {
				out.FSType = strings.ToLower(windows.UTF16ToString(fsNameBuf[:]))
			}

			var volGUIDBuf [64]uint16
			if err := windows.GetVolumeNameForVolumeMountPoint(volRootPtr, &volGUIDBuf[0], uint32(len(volGUIDBuf))); err == nil {
				volGUID := windows.UTF16ToString(volGUIDBuf[:])
				id := "win:vol:" + strings.ToLower(volGUID)
				out.VolumeID = id
				out.FSID = id
				if !out.IsNetwork {
					out.PhysicalDiskID = windowsVolumePhysicalDisk(volGUID)
				}
			} else if volRoot != "" {
				id := "win:root:" + strings.ToLower(volRoot)
				out.VolumeID = id
				out.FSID = id
			}
		}
	}
	return out, nil
}

// windowsVolumePhysicalDisk queries IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS on a
// metadata-only (desiredAccess = 0) handle to the volume GUID, which works
// without Administrator privileges on standard local volumes.
func windowsVolumePhysicalDisk(volGUID string) string {
	trimmed := strings.TrimRight(volGUID, `\`)
	if trimmed == "" {
		return ""
	}
	p, err := windows.UTF16PtrFromString(trimmed)
	if err != nil {
		return ""
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)

	// VOLUME_DISK_EXTENTS layout on 64-bit & 32-bit Windows:
	//   uint32 NumberOfDiskExtents (offset 0)
	//   uint32 _pad                (offset 4, alignment for int64 in DISK_EXTENT)
	//   DISK_EXTENT Extents[]      (each 24 bytes: uint32 DiskNumber, uint32 pad, int64 StartingOffset, int64 ExtentLength)
	const headerSize = 8
	const extentSize = 24
	buf := make([]byte, headerSize+16*extentSize)
	var returned uint32
	err = windows.DeviceIoControl(h, ioctlVolumeGetVolumeDiskExtents, nil, 0, (*byte)(unsafe.Pointer(&buf[0])), uint32(len(buf)), &returned, nil)
	if err != nil || returned < headerSize {
		return ""
	}
	count := int(binary.LittleEndian.Uint32(buf[0:4]))
	if count <= 0 {
		return ""
	}
	maxFit := int(returned-headerSize) / extentSize
	if count > maxFit {
		count = maxFit
	}
	var nums []string
	for i := range count {
		off := headerSize + i*extentSize
		diskNum := binary.LittleEndian.Uint32(buf[off : off+4])
		nums = append(nums, strconv.FormatUint(uint64(diskNum), 10))
	}
	slices.Sort(nums)
	nums = slices.Compact(nums)
	if len(nums) == 1 {
		return "win:disk:" + nums[0]
	}
	return "win:disks:" + strings.Join(nums, "+")
}

const (
	winFileAddFile         = windows.FILE_WRITE_DATA  // 0x00000002
	winFileAddSubdirectory = windows.FILE_APPEND_DATA // 0x00000004
)

func dirWritable(path string) bool {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return false
	}
	// Request FILE_ADD_FILE | FILE_ADD_SUBDIRECTORY with
	// FILE_FLAG_BACKUP_SEMANTICS so Windows evaluates the real NTFS/share ACL
	// instead of relying on FILE_ATTRIBUTE_READONLY (which Windows sets on
	// normal shell folders and clears on ACL-restricted system directories).
	h, err := windows.CreateFile(
		p,
		winFileAddFile|winFileAddSubdirectory,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(h)
	return true
}
