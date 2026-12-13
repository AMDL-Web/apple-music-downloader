package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"amdl/internal/domain"
)

const (
	storageProbeTotalTimeout = 10 * time.Second
	storageProbePhaseBudget  = 3500 * time.Millisecond
	storageProbeChunkBytes   = 1 << 20 // 1 MiB
	storageProbeTargetChunks = 16      // 16 MiB target per directory
	storageProbeMinChunks    = 4       // 4 MiB minimum before budget cut
	storageProbeMinFreeBytes = 256 << 20
	storageProbeFilePrefix   = ".amdl-probe-"
	storageProbeAlignBytes   = 4096
)

type storageProbeRequest struct {
	Refresh bool `json:"refresh,omitempty"`
}

// storageDirProbe is the bounded sequential R/W measurement for one directory.
type storageDirProbe struct {
	Path        string  `json:"path"`
	VolumeID    string  `json:"volume_id,omitempty"`
	WriteMBps   float64 `json:"write_mbps,omitempty"`
	ReadMBps    float64 `json:"read_mbps,omitempty"`
	BytesTested int64   `json:"bytes_tested,omitempty"`
	DurationMS  int64   `json:"duration_ms,omitempty"`
	Error       string  `json:"error,omitempty"`
}

// storageProbeResult is the response of POST /api/v1/system/storage-probe and
// the cached payload surfaced in SystemInfo.storage_relation.cached_probe.
type storageProbeResult struct {
	MeasuredAt       time.Time       `json:"measured_at"`
	Cached           bool            `json:"cached"`
	ActiveDownloads  bool            `json:"active_downloads"`
	SameVolume       *bool           `json:"same_volume,omitempty"`
	SamePhysicalDisk *bool           `json:"same_physical_disk,omitempty"`
	SameFilesystem   *bool           `json:"same_filesystem,omitempty"`
	Recommendation   string          `json:"recommendation"`
	SuggestedTempDir string          `json:"suggested_temp_dir,omitempty"`
	Downloads        storageDirProbe `json:"downloads"`
	Temp             storageDirProbe `json:"temp"`
}

type storageProbeKey struct {
	downloadsPath  string
	downloadsVolID string
	tempPath       string
	tempVolID      string
}

type cachedStorageProbe struct {
	key    storageProbeKey
	result storageProbeResult
}

func makeStorageProbeKey(dl, tmp directoryInspection) storageProbeKey {
	return storageProbeKey{
		downloadsPath:  dl.info.Path,
		downloadsVolID: dl.info.VolumeID,
		tempPath:       tmp.info.Path,
		tempVolID:      tmp.info.VolumeID,
	}
}

func (s *Server) lookupCachedStorageProbe(key storageProbeKey) *storageProbeResult {
	s.storageCacheMu.Lock()
	defer s.storageCacheMu.Unlock()
	if s.storageCache == nil || s.storageCache.key != key {
		return nil
	}
	cp := s.storageCache.result
	cp.Cached = true
	return &cp
}

func (s *Server) storeCachedStorageProbe(key storageProbeKey, res storageProbeResult) {
	s.storageCacheMu.Lock()
	s.storageCache = &cachedStorageProbe{key: key, result: res}
	s.storageCacheMu.Unlock()
	s.invalidate(domain.StateSystem)
}

// decodeOptionalStorageProbeRequest accepts either an empty request body or a
// single JSON object matching storageProbeRequest.
func decodeOptionalStorageProbeRequest(w http.ResponseWriter, r *http.Request, dst *storageProbeRequest) bool {
	if r.Body == nil || r.ContentLength == 0 {
		return true
	}
	if r.ContentLength > maxJSONBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, CodeRequestTooLarge, fmt.Sprintf("JSON request body exceeds %d bytes", maxJSONBodyBytes))
		return false
	}
	limited := http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	raw, err := io.ReadAll(limited)
	if err != nil {
		writeJSONBodyError(w, err)
		return false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeJSONBodyError(w, err)
		return false
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errTrailingJSON
		}
		writeJSONBodyError(w, err)
		return false
	}
	return true
}

// probeStorage handles POST /api/v1/system/storage-probe. Probes are
// serialized and cached per (downloads_dir, volume_id, temp_dir, volume_id)
// pair so polled GET /api/v1/system never touches disk.
func (s *Server) probeStorage(w http.ResponseWriter, r *http.Request) {
	var req storageProbeRequest
	if !decodeOptionalStorageProbeRequest(w, r, &req) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), storageProbeTotalTimeout)
	defer cancel()

	// Honor request cancellation and total timeout even if another probe is
	// currently blocked on slow storage. Ownership of the semaphore slot is
	// transferred to the probe worker goroutine so a timed-out HTTP handler
	// returns promptly without allowing additional concurrent probes to pile up
	// behind a stalled mount.
	sem := s.storageProbeSem
	if sem != nil {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			writeError(w, http.StatusServiceUnavailable, CodeInternalError, "storage probe timed out waiting for an in-flight probe")
			return
		}
	}

	done := make(chan storageProbeResult, 1)
	go func() {
		if sem != nil {
			defer func() { <-sem }()
		}
		done <- s.executeStorageProbe(ctx, req.Refresh)
	}()

	select {
	case res := <-done:
		writeJSON(w, http.StatusOK, res)
	case <-ctx.Done():
		writeError(w, http.StatusServiceUnavailable, CodeInternalError, "storage probe timed out")
	}
}

func (s *Server) executeStorageProbe(ctx context.Context, refresh bool) storageProbeResult {
	cfg := s.currentConfig()
	dl := s.inspectDirFn()("downloads_dir", cfg.Download.DownloadsDir)
	tmp := s.inspectDirFn()("temp_dir", cfg.Download.TempDir)
	key := makeStorageProbeKey(dl, tmp)

	if !refresh {
		if cached := s.lookupCachedStorageProbe(key); cached != nil {
			return *cached
		}
	}

	volOf := s.pathVolumeIDFn()
	baseRel := evaluateStorageRelation(dl, tmp, nil, volOf, s.dirWritableFunc())
	activeDownloads := false
	if s.manager != nil {
		activeDownloads = s.manager.QueueStats().Active > 0
	}

	res := storageProbeResult{
		MeasuredAt:       s.clock().UTC(),
		Cached:           false,
		ActiveDownloads:  activeDownloads,
		SameVolume:       baseRel.SameVolume,
		SamePhysicalDisk: baseRel.SamePhysicalDisk,
		SameFilesystem:   baseRel.SameFilesystem,
		Recommendation:   baseRel.Recommendation,
		SuggestedTempDir: baseRel.SuggestedTempDir,
		Downloads:        storageDirProbe{Path: dl.info.Path, VolumeID: dl.info.VolumeID, Error: dl.info.Error},
		Temp:             storageDirProbe{Path: tmp.info.Path, VolumeID: tmp.info.VolumeID, Error: tmp.info.Error},
	}

	// Skip synthetic R/W probing when both folders already live on the same
	// volume or one of them cannot be inspected.
	if baseRel.Recommendation == StorageRecSameVolume || baseRel.Recommendation == StorageRecUnknown {
		return res
	}

	probeFn := s.probeStorageDir
	if probeFn == nil {
		probeFn = defaultProbeStorageDir
	}

	var dlFree, tmpFree uint64
	if dl.info.FreeBytes != nil {
		dlFree = *dl.info.FreeBytes
	}
	if tmp.info.FreeBytes != nil {
		tmpFree = *tmp.info.FreeBytes
	}

	res.Downloads = probeFn(ctx, dl.info.Path, dlFree)
	if res.Downloads.VolumeID == "" {
		res.Downloads.VolumeID = dl.info.VolumeID
	}
	res.Temp = probeFn(ctx, tmp.info.Path, tmpFree)
	if res.Temp.VolumeID == "" {
		res.Temp.VolumeID = tmp.info.VolumeID
	}
	res.MeasuredAt = s.clock().UTC()

	// Refine the recommendation using measured speeds when topology alone did
	// not already force same-physical-disk or local-vs-network advice.
	if baseRel.Recommendation != StorageRecMoveTempSameDisk {
		dlNet := dl.info.IsNetwork != nil && *dl.info.IsNetwork
		tmpNet := tmp.info.IsNetwork != nil && *tmp.info.IsNetwork
		if dlNet && !tmpNet {
			res.Recommendation = StorageRecKeepFastTemp
		} else if tmpNet && !dlNet {
			res.Recommendation = StorageRecMoveTempToDownloads
		} else if rec := classifyByProbe(&res); rec != "" {
			res.Recommendation = rec
		}
	}

	if res.Downloads.Error == "" && res.Temp.Error == "" {
		s.storeCachedStorageProbe(key, res)
	}
	return res
}

func (s *Server) dirWritableFunc() func(string) bool {
	if s.dirWritableFn != nil {
		return s.dirWritableFn
	}
	return dirWritable
}

func (s *Server) inspectDirFn() func(string, string) directoryInspection {
	if s.inspectDir != nil {
		return s.inspectDir
	}
	return inspectDirectory
}

func (s *Server) pathVolumeIDFn() func(string) string {
	if s.volumeIDOf != nil {
		return s.volumeIDOf
	}
	return pathVolumeID
}

func defaultProbeStorageDir(ctx context.Context, dir string, freeBytes uint64) storageDirProbe {
	out := storageDirProbe{Path: dir}
	if dir == "" {
		out.Error = "no directory configured"
		return out
	}
	if freeBytes < storageProbeMinFreeBytes {
		out.Error = fmt.Sprintf("insufficient free space for speed probe (need at least %d MiB)", storageProbeMinFreeBytes>>20)
		return out
	}
	if err := ctx.Err(); err != nil {
		out.Error = err.Error()
		return out
	}

	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	probePath := filepath.Join(dir, storageProbeFilePrefix+hex.EncodeToString(rnd[:])+".tmp")
	defer func() { _ = os.Remove(probePath) }()

	// Build a deterministic incompressible 1 MiB chunk on a 4 KiB-aligned
	// slice so filesystems with transparent compression (Btrfs/ZFS/APFS/NTFS)
	// cannot inflate throughput and Windows FILE_FLAG_NO_BUFFERING works.
	buf := alignedProbeBuffer(storageProbeChunkBytes)
	fillIncompressible(buf)

	totalStart := time.Now()
	writeStart := totalStart
	wf, usedDirectWrite, err := openProbeWriteFile(probePath)
	if err != nil {
		out.Error = fmt.Sprintf("create probe file: %v", err)
		return out
	}

	var bytesWritten int64
	for i := range storageProbeTargetChunks {
		if err := ctx.Err(); err != nil {
			_ = wf.Close()
			out.Error = err.Error()
			return out
		}
		if i >= storageProbeMinChunks && time.Since(writeStart) >= storageProbePhaseBudget {
			break
		}
		n, werr := wf.Write(buf)
		bytesWritten += int64(n)
		if werr != nil {
			_ = wf.Close()
			out.Error = fmt.Sprintf("write probe file: %v", werr)
			return out
		}
	}
	if !usedDirectWrite {
		if err := wf.Sync(); err != nil {
			_ = wf.Close()
			out.Error = fmt.Sprintf("sync probe file: %v", err)
			return out
		}
	}
	dropProbeFileCache(wf)
	if err := wf.Close(); err != nil {
		out.Error = fmt.Sprintf("close probe file: %v", err)
		return out
	}
	writeDur := time.Since(writeStart)

	readStart := time.Now()
	rf, err := openProbeReadFile(probePath)
	if err != nil {
		out.Error = fmt.Sprintf("open probe file for read: %v", err)
		return out
	}
	var bytesRead int64
	for bytesRead < bytesWritten {
		if err := ctx.Err(); err != nil {
			_ = rf.Close()
			out.Error = err.Error()
			return out
		}
		if bytesRead >= int64(storageProbeMinChunks*storageProbeChunkBytes) && time.Since(readStart) >= storageProbePhaseBudget {
			break
		}
		n, rerr := rf.Read(buf)
		bytesRead += int64(n)
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = rf.Close()
			out.Error = fmt.Sprintf("read probe file: %v", rerr)
			return out
		}
	}
	_ = rf.Close()
	readDur := time.Since(readStart)

	out.BytesTested = bytesWritten
	out.DurationMS = time.Since(totalStart).Milliseconds()
	out.WriteMBps = roundMBps(bytesWritten, writeDur)
	out.ReadMBps = roundMBps(bytesRead, readDur)
	return out
}

func fillIncompressible(buf []byte) {
	// SplitMix64 stream produces high-entropy incompressible bytes quickly
	// without burning OS CSPRNG entropy on 1 MiB.
	var state uint64 = 0x9e3779b97f4a7c15
	for i := 0; i+8 <= len(buf); i += 8 {
		state += 0x9e3779b97f4a7c15
		z := state
		z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		z ^= z >> 31
		buf[i+0] = byte(z)
		buf[i+1] = byte(z >> 8)
		buf[i+2] = byte(z >> 16)
		buf[i+3] = byte(z >> 24)
		buf[i+4] = byte(z >> 32)
		buf[i+5] = byte(z >> 40)
		buf[i+6] = byte(z >> 48)
		buf[i+7] = byte(z >> 56)
	}
}

func roundMBps(n int64, d time.Duration) float64 {
	if n <= 0 || d <= 0 {
		return 0
	}
	mbps := (float64(n) / (1024 * 1024)) / d.Seconds()
	return math.Round(mbps*10) / 10
}
