package api

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"amdl/internal/domain"
)

// Storage recommendation values reported in SystemInfo.storage_relation and
// POST /api/v1/system/storage-probe.
const (
	StorageRecSameVolume          = "same_volume"
	StorageRecMoveTempSameDisk    = "move_temp_same_disk"
	StorageRecKeepFastTemp        = "keep_fast_temp"
	StorageRecMoveTempToDownloads = "move_temp_to_downloads"
	StorageRecCrossVolumeUntested = "cross_volume_untested"
	StorageRecUnknown             = "unknown"
)

// Speed thresholds used to classify whether temp_dir is meaningfully faster
// than downloads_dir. When downloads_dir already writes at or above
// slowDownloadsWriteMBps (SATA/NVMe SSD class), keeping temp_dir separate only
// adds cross-volume copy overhead without protecting a slow drive.
const (
	slowDownloadsWriteMBps = 200.0
	fastTempSpeedRatio     = 2.0
)

// diskDetails is the platform-specific read-only metadata for one directory.
type diskDetails struct {
	FreeBytes      uint64
	TotalBytes     uint64
	VolumeID       string
	FSID           string
	PhysicalDiskID string
	FSType         string
	IsNetwork      bool
}

// storageInfo is the free space and topology of one configured directory.
// Either FreeBytes/TotalBytes or Error is set.
type storageInfo struct {
	Name           string  `json:"name"`
	Path           string  `json:"path"`
	FreeBytes      *uint64 `json:"free_bytes,omitempty"`
	TotalBytes     *uint64 `json:"total_bytes,omitempty"`
	VolumeID       string  `json:"volume_id,omitempty"`
	PhysicalDiskID string  `json:"physical_disk_id,omitempty"`
	FSType         string  `json:"fs_type,omitempty"`
	IsNetwork      *bool   `json:"is_network,omitempty"`
	Error          string  `json:"error,omitempty"`
}

// storageRelation summarizes how downloads_dir and temp_dir relate across
// volumes and physical disks, together with the current recommendation.
type storageRelation struct {
	SameVolume       *bool               `json:"same_volume,omitempty"`
	SamePhysicalDisk *bool               `json:"same_physical_disk,omitempty"`
	SameFilesystem   *bool               `json:"same_filesystem,omitempty"`
	Recommendation   string              `json:"recommendation"`
	SuggestedTempDir string              `json:"suggested_temp_dir,omitempty"`
	ProbeCached      bool                `json:"probe_cached"`
	CachedProbe      *storageProbeResult `json:"cached_probe,omitempty"`
}

// directoryInspection keeps both the public storageInfo and the internal
// filesystem superblock id (FSID) used to detect Linux/Docker dual bind mounts.
type directoryInspection struct {
	info storageInfo
	fsid string
}

// resolveInspectableDir validates raw and returns the nearest existing
// writable directory ancestor that can be probed for capacity/topology.
// Regular files, broken/dangling symlinks, inaccessible paths, and unwritable
// directories are rejected. Both PUT /config validation and inspectDisk share
// this resolver so multi-level new directories stay consistent while keeping
// the original configured path for display.
func resolveInspectableDir(raw string, writableFn func(string) bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("no directory configured")
	}
	if strings.IndexByte(trimmed, 0) >= 0 {
		return "", errors.New("directory path contains NUL byte")
	}
	if writableFn == nil {
		writableFn = dirWritable
	}
	abs := domain.AbsolutePath(trimmed)
	cur := filepath.Clean(abs)
	if strings.Contains(cur, "../") || strings.Contains(cur, `..\`) {
		return "", fmt.Errorf("%s contains unresolved path traversal", cur)
	}
	for {
		linfo, lerr := os.Lstat(cur)
		if lerr == nil {
			if linfo.Mode()&os.ModeSymlink != 0 {
				info, err := os.Stat(cur)
				if err != nil {
					return "", fmt.Errorf("%s is a broken symlink: %w", cur, err)
				}
				if !info.IsDir() {
					return "", fmt.Errorf("%s is not a directory", cur)
				}
				if !writableFn(cur) {
					return "", fmt.Errorf("%s is not writable", cur)
				}
				return cur, nil
			}
			if !linfo.IsDir() {
				return "", fmt.Errorf("%s is not a directory", cur)
			}
			if !writableFn(cur) {
				return "", fmt.Errorf("%s is not writable", cur)
			}
			return cur, nil
		}
		if !errors.Is(lerr, os.ErrNotExist) {
			return "", fmt.Errorf("%s is not accessible: %w", cur, lerr)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("%s has no accessible parent directory", abs)
		}
		cur = parent
	}
}

// FreeDiskSpace returns the available free bytes on the volume holding dir.
func FreeDiskSpace(dir string) (uint64, error) {
	details, err := inspectDisk(domain.AbsolutePath(dir))
	if err != nil {
		return 0, err
	}
	return details.FreeBytes, nil
}

func inspectDirectory(name, path string) directoryInspection {
	absPath := ""
	if path != "" {
		absPath = domain.AbsolutePath(path)
	}
	info := storageInfo{Name: name, Path: absPath}
	details, err := inspectDisk(absPath)
	if err != nil {
		info.Error = err.Error()
		return directoryInspection{info: info}
	}
	free, total := details.FreeBytes, details.TotalBytes
	isNet := details.IsNetwork
	info.FreeBytes = &free
	info.TotalBytes = &total
	info.VolumeID = details.VolumeID
	info.PhysicalDiskID = details.PhysicalDiskID
	info.FSType = details.FSType
	info.IsNetwork = &isNet
	return directoryInspection{info: info, fsid: details.FSID}
}

// evaluateStorageRelation computes the cross-volume relationship and advice
// from read-only inspection results plus an optional matching cached probe.
func evaluateStorageRelation(dl, tmp directoryInspection, cached *storageProbeResult, volOf func(string) string, writable func(string) bool) storageRelation {
	if dl.info.Error != "" || tmp.info.Error != "" || dl.info.VolumeID == "" || tmp.info.VolumeID == "" {
		return storageRelation{Recommendation: StorageRecUnknown}
	}
	sameVol := dl.info.VolumeID == tmp.info.VolumeID
	sameFS := sameVol
	if dl.fsid != "" && tmp.fsid != "" {
		sameFS = dl.fsid == tmp.fsid
	}
	var samePhys *bool
	switch {
	case sameVol:
		v := true
		samePhys = &v
	case dl.info.PhysicalDiskID != "" && tmp.info.PhysicalDiskID != "":
		v := dl.info.PhysicalDiskID == tmp.info.PhysicalDiskID
		samePhys = &v
	case sameFS:
		// Two different mounts backed by the same underlying filesystem
		// superblock (for example Docker dual bind mounts from one host
		// partition) necessarily share the same physical storage.
		v := true
		samePhys = &v
	}

	rel := storageRelation{
		SameVolume:       &sameVol,
		SamePhysicalDisk: samePhys,
		SameFilesystem:   &sameFS,
	}
	if sameVol {
		rel.Recommendation = StorageRecSameVolume
		return rel
	}

	rel.SuggestedTempDir = suggestSameVolumeTempDir(dl.info.Path, dl.info.VolumeID, volOf, writable)

	if samePhys != nil && *samePhys {
		rel.Recommendation = StorageRecMoveTempSameDisk
		return rel
	}
	dlNet := dl.info.IsNetwork != nil && *dl.info.IsNetwork
	tmpNet := tmp.info.IsNetwork != nil && *tmp.info.IsNetwork
	if dlNet && !tmpNet {
		rel.Recommendation = StorageRecKeepFastTemp
		if cached != nil {
			rel.ProbeCached = true
			rel.CachedProbe = cached
		}
		return rel
	}
	if tmpNet && !dlNet {
		rel.Recommendation = StorageRecMoveTempToDownloads
		if cached != nil {
			rel.ProbeCached = true
			rel.CachedProbe = cached
		}
		return rel
	}
	if cached != nil {
		rel.ProbeCached = true
		rel.CachedProbe = cached
		if rec := classifyByProbe(cached); rec != "" {
			rel.Recommendation = rec
			return rel
		}
	}
	rel.Recommendation = StorageRecCrossVolumeUntested
	return rel
}

// classifyByProbe derives a recommendation from a completed speed probe when
// both directories yielded positive write speeds.
func classifyByProbe(p *storageProbeResult) string {
	if p == nil || p.Downloads.Error != "" || p.Temp.Error != "" {
		return ""
	}
	if p.Downloads.WriteMBps <= 0 || p.Temp.WriteMBps <= 0 {
		return ""
	}
	if p.Downloads.WriteMBps < slowDownloadsWriteMBps && p.Temp.WriteMBps >= p.Downloads.WriteMBps*fastTempSpeedRatio {
		return StorageRecKeepFastTemp
	}
	return StorageRecMoveTempToDownloads
}

// suggestSameVolumeTempDir picks a safe, writable temp_dir on the same volume
// as downloadsAbs. When the parent directory exists on the same volume and is
// writable, it prefers a sibling "amdl-tmp" folder so media servers scanning
// downloads_dir never traverse staging files; otherwise it falls back to a
// hidden ".amdl-tmp" inside downloads_dir. An existing non-directory entry or
// symlink to another volume is rejected so one-click migration never saves an
// unusable path.
func suggestSameVolumeTempDir(downloadsAbs, downloadsVolID string, volOf func(string) string, writable func(string) bool) string {
	if downloadsAbs == "" {
		return ""
	}
	if writable == nil {
		writable = dirWritable
	}
	clean := filepath.Clean(downloadsAbs)
	parent := filepath.Dir(clean)
	if parent != "" && parent != clean {
		cand := filepath.Join(parent, "amdl-tmp")
		if cand != clean && isUsableTempCandidate(cand, parent, downloadsVolID, volOf, writable) {
			return cand
		}
	}
	fallback := filepath.Join(clean, ".amdl-tmp")
	if isUsableTempCandidate(fallback, clean, downloadsVolID, volOf, writable) {
		return fallback
	}
	return ""
}

func isUsableTempCandidate(cand, parent, downloadsVolID string, volOf func(string) string, writable func(string) bool) bool {
	if _, lerr := os.Lstat(cand); lerr == nil {
		// Entry exists (possibly a symlink). Require the resolved target to
		// exist as a writable directory on downloadsVolID so dangling symlinks
		// and regular files are never suggested.
		fi, err := os.Stat(cand)
		if err != nil || !fi.IsDir() {
			return false
		}
		if downloadsVolID != "" && volOf != nil && volOf(cand) != downloadsVolID {
			return false
		}
		return writable(cand)
	} else if !os.IsNotExist(lerr) {
		return false
	}
	if downloadsVolID != "" && volOf != nil && volOf(parent) != downloadsVolID {
		return false
	}
	return writable(parent)
}

func pathVolumeID(path string) string {
	details, err := inspectDisk(path)
	if err != nil {
		return ""
	}
	return details.VolumeID
}
