//go:build linux

package api

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	out := diskDetails{
		FreeBytes:  uint64(sfs.Bavail) * bsize,
		TotalBytes: uint64(sfs.Blocks) * bsize,
	}

	var stx unix.Statx_t
	var devMajor, devMinor uint32
	var mntID uint64
	hasMntID := false
	if err := unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_BASIC_STATS|unix.STATX_MNT_ID, &stx); err == nil {
		devMajor, devMinor = stx.Dev_major, stx.Dev_minor
		if stx.Mask&unix.STATX_MNT_ID != 0 {
			mntID = stx.Mnt_id
			hasMntID = true
		}
	} else {
		var st unix.Stat_t
		if statErr := unix.Stat(path, &st); statErr == nil {
			devMajor = unix.Major(uint64(st.Dev))
			devMinor = unix.Minor(uint64(st.Dev))
		}
	}

	if devMajor != 0 || devMinor != 0 {
		out.FSID = fmt.Sprintf("dev:%d:%d", devMajor, devMinor)
	}
	absPath, _ := filepath.Abs(path)
	if resolved, err := filepath.EvalSymlinks(absPath); err == nil {
		absPath = resolved
	}
	mi, hasMI := lookupLinuxMountInfo(mntID, hasMntID, absPath, devMajor, devMinor)
	// Include both mount ID and st_dev in VolumeID: different mount IDs catch
	// Linux/Docker dual bind mounts of one host filesystem, while different
	// st_dev under one mount ID catches Btrfs subvolumes where rename(2) still
	// returns EXDEV.
	if hasMntID {
		out.VolumeID = fmt.Sprintf("mnt:%d:dev:%d:%d", mntID, devMajor, devMinor)
	} else if hasMI && mi.mntID != "" {
		out.VolumeID = fmt.Sprintf("mnt:%s:dev:%d:%d", mi.mntID, devMajor, devMinor)
	} else if out.FSID != "" {
		out.VolumeID = out.FSID
	}

	fsType := ""
	if hasMI {
		fsType = strings.ToLower(mi.fsType)
	}
	if fsType == "" {
		fsType = linuxFSTypeFromMagic(int64(sfs.Type))
	}
	out.FSType = fsType
	out.IsNetwork = isLinuxNetworkFS(fsType, int64(sfs.Type))

	if !out.IsNetwork {
		out.PhysicalDiskID = resolveLinuxPhysicalDisk(devMajor, devMinor, mi)
	}
	return out, nil
}

type linuxMountEntry struct {
	mntID       string
	fsType      string
	mountSource string
}

func lookupLinuxMountInfo(mntID uint64, hasMntID bool, absPath string, devMajor, devMinor uint32) (linuxMountEntry, bool) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return linuxMountEntry{}, false
	}
	defer f.Close()

	wantMnt := ""
	if hasMntID {
		wantMnt = strconv.FormatUint(mntID, 10)
	}
	wantDev := fmt.Sprintf("%d:%d", devMajor, devMinor)

	var bestPrefix linuxMountEntry
	bestPrefixLen := -1
	var fallback linuxMountEntry
	hasFallback := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		left, right, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		lfields := strings.Fields(left)
		rfields := strings.Fields(right)
		if len(lfields) < 5 || len(rfields) < 2 {
			continue
		}
		entry := linuxMountEntry{
			mntID:       lfields[0],
			fsType:      rfields[0],
			mountSource: rfields[1],
		}
		if hasMntID && lfields[0] == wantMnt {
			return entry, true
		}
		if !hasMntID && absPath != "" {
			mntPoint := unescapeMountInfoField(lfields[4])
			if mountPointMatches(absPath, mntPoint) && len(mntPoint) > bestPrefixLen {
				bestPrefix = entry
				bestPrefixLen = len(mntPoint)
			}
		}
		if !hasFallback && lfields[2] == wantDev {
			fallback = entry
			hasFallback = true
		}
	}
	if bestPrefixLen >= 0 {
		return bestPrefix, true
	}
	return fallback, hasFallback
}

func mountPointMatches(absPath, mntPoint string) bool {
	if mntPoint == "/" {
		return strings.HasPrefix(absPath, "/")
	}
	return absPath == mntPoint || strings.HasPrefix(absPath, mntPoint+"/")
}

func unescapeMountInfoField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}

func dirWritable(path string) bool {
	return unix.Access(path, unix.W_OK|unix.X_OK) == nil
}

func linuxFSTypeFromMagic(magic int64) string {
	switch magic {
	case 0xef53:
		return "ext4"
	case 0x9123683e:
		return "btrfs"
	case 0x58465342:
		return "xfs"
	case 0x01021994:
		return "tmpfs"
	case 0x6969:
		return "nfs"
	case 0x517b:
		return "smb"
	case 0xfe534d42:
		return "smb2"
	case 0xff534d42:
		return "cifs"
	case 0x794c7630:
		return "overlay"
	case 0x2fc12fc1:
		return "zfs"
	case 0x2011bab0:
		return "exfat"
	case 0x4d44:
		return "vfat"
	case 0x5346544e, 0x7366746e:
		return "ntfs"
	default:
		return ""
	}
}

func isLinuxNetworkFS(fsType string, magic int64) bool {
	switch magic {
	case 0x6969, 0x517b, 0xfe534d42, 0xff534d42, 0x01021997:
		return true
	}
	switch fsType {
	case "nfs", "nfs4", "cifs", "smb", "smb2", "smb3", "smbfs", "fuse.sshfs", "fuse.rclone", "davfs", "9p":
		return true
	}
	return strings.HasPrefix(fsType, "nfs") || strings.HasPrefix(fsType, "smb") || strings.HasPrefix(fsType, "cifs")
}

func resolveLinuxPhysicalDisk(devMajor, devMinor uint32, mi linuxMountEntry) string {
	switch strings.ToLower(mi.fsType) {
	case "tmpfs", "ramfs":
		return "linux:memory"
	}
	maj, min := devMajor, devMinor
	// Virtual/anonymous filesystems such as btrfs report major 0 in statx;
	// resolve their backing block device via mountinfo's mount source.
	if maj == 0 && strings.HasPrefix(mi.mountSource, "/dev/") {
		var devSt unix.Stat_t
		if err := unix.Stat(mi.mountSource, &devSt); err == nil {
			maj = unix.Major(uint64(devSt.Rdev))
			min = unix.Minor(uint64(devSt.Rdev))
		}
	}
	if maj == 0 {
		return ""
	}
	seen := map[string]bool{}
	var disks []string
	collectLinuxBlockLeaves(fmt.Sprintf("/sys/dev/block/%d:%d", maj, min), seen, &disks, 0)
	if len(disks) == 0 {
		return ""
	}
	slices.Sort(disks)
	disks = slices.Compact(disks)
	return "linux:" + strings.Join(disks, "+")
}

func collectLinuxBlockLeaves(sysPath string, seen map[string]bool, out *[]string, depth int) {
	if depth > 8 {
		return
	}
	resolved, err := filepath.EvalSymlinks(sysPath)
	if err != nil {
		return
	}
	if seen[resolved] {
		return
	}
	seen[resolved] = true

	// Device-mapper (LUKS/LVM) and mdraid expose underlying block devices under slaves/.
	slavesDir := filepath.Join(resolved, "slaves")
	if entries, err := os.ReadDir(slavesDir); err == nil && len(entries) > 0 {
		for _, e := range entries {
			collectLinuxBlockLeaves(filepath.Join(slavesDir, e.Name()), seen, out, depth+1)
		}
		return
	}

	// Partitions have a "partition" file in sysfs; their parent directory is the whole disk.
	if _, err := os.Stat(filepath.Join(resolved, "partition")); err == nil {
		parent := filepath.Dir(resolved)
		if name := filepath.Base(parent); name != "" && name != "." && name != "/" {
			*out = append(*out, name)
			return
		}
	}

	if name := filepath.Base(resolved); name != "" && name != "." && name != "/" {
		*out = append(*out, name)
	}
}
