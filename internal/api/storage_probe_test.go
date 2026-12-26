package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"amdl/internal/client"
	"amdl/internal/config"
)

func boolPtr(v bool) *bool { return &v }

func TestEvaluateStorageRelation(t *testing.T) {
	t.Parallel()
	mntMusic := filepath.FromSlash("/mnt/music")
	mntMusicDL := filepath.FromSlash("/mnt/music/dl")
	mntMusicTmp := filepath.FromSlash("/mnt/music/tmp")
	mntNASTmp := filepath.FromSlash("/mnt/nas/tmp")
	mntNASMusic := filepath.FromSlash("/mnt/nas/music")
	varTmpAMDL := filepath.FromSlash("/var/tmp/amdl")
	dockerMount := filepath.FromSlash("/docker-mount")
	dockerTmp := filepath.FromSlash("/docker-tmp")
	rootPath := filepath.FromSlash("/")
	volMap := map[string]string{
		mntMusic:    "mnt:10",
		mntMusicDL:  "mnt:10",
		dockerMount: "mnt:20",
		rootPath:    "mnt:1",
	}
	volOf := func(p string) string { return volMap[p] }
	writable := func(string) bool { return true }

	t.Run("same volume", func(t *testing.T) {
		dl := directoryInspection{info: storageInfo{Name: "downloads_dir", Path: mntMusicDL, VolumeID: "mnt:10", PhysicalDiskID: "linux:nvme0n1", IsNetwork: boolPtr(false)}, fsid: "dev:259:1"}
		tmp := directoryInspection{info: storageInfo{Name: "temp_dir", Path: mntMusicTmp, VolumeID: "mnt:10", PhysicalDiskID: "linux:nvme0n1", IsNetwork: boolPtr(false)}, fsid: "dev:259:1"}
		rel := evaluateStorageRelation(dl, tmp, nil, volOf, writable)
		if rel.Recommendation != StorageRecSameVolume {
			t.Fatalf("recommendation = %q, want %q", rel.Recommendation, StorageRecSameVolume)
		}
		if rel.SameVolume == nil || !*rel.SameVolume || rel.SuggestedTempDir != "" {
			t.Fatalf("unexpected relation: %+v", rel)
		}
	})

	t.Run("same physical disk different partitions", func(t *testing.T) {
		dl := directoryInspection{info: storageInfo{Name: "downloads_dir", Path: mntMusicDL, VolumeID: "mnt:10", PhysicalDiskID: "linux:nvme0n1", IsNetwork: boolPtr(false)}, fsid: "dev:259:2"}
		tmp := directoryInspection{info: storageInfo{Name: "temp_dir", Path: varTmpAMDL, VolumeID: "mnt:11", PhysicalDiskID: "linux:nvme0n1", IsNetwork: boolPtr(false)}, fsid: "dev:259:1"}
		rel := evaluateStorageRelation(dl, tmp, nil, volOf, writable)
		if rel.Recommendation != StorageRecMoveTempSameDisk {
			t.Fatalf("recommendation = %q, want %q", rel.Recommendation, StorageRecMoveTempSameDisk)
		}
		if rel.SamePhysicalDisk == nil || !*rel.SamePhysicalDisk {
			t.Fatalf("same_physical_disk = %v, want true", rel.SamePhysicalDisk)
		}
		want := filepath.Join(mntMusic, "amdl-tmp")
		if rel.SuggestedTempDir != want {
			t.Fatalf("suggested_temp_dir = %q, want %q", rel.SuggestedTempDir, want)
		}
	})

	t.Run("unwritable parent falls back to hidden folder inside downloads_dir", func(t *testing.T) {
		dl := directoryInspection{info: storageInfo{Name: "downloads_dir", Path: mntMusicDL, VolumeID: "mnt:10", PhysicalDiskID: "linux:nvme0n1", IsNetwork: boolPtr(false)}, fsid: "dev:259:2"}
		tmp := directoryInspection{info: storageInfo{Name: "temp_dir", Path: varTmpAMDL, VolumeID: "mnt:11", PhysicalDiskID: "linux:nvme0n1", IsNetwork: boolPtr(false)}, fsid: "dev:259:1"}
		onlyDLWritable := func(p string) bool { return p == mntMusicDL }
		rel := evaluateStorageRelation(dl, tmp, nil, volOf, onlyDLWritable)
		want := filepath.Join(mntMusicDL, ".amdl-tmp")
		if rel.SuggestedTempDir != want {
			t.Fatalf("suggested_temp_dir = %q, want %q", rel.SuggestedTempDir, want)
		}
	})

	t.Run("existing regular file at sibling path falls back to hidden folder", func(t *testing.T) {
		root := t.TempDir()
		dlDir := filepath.Join(root, "downloads")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "amdl-tmp"), []byte("not a dir"), 0o644); err != nil {
			t.Fatal(err)
		}
		sameVolOf := func(string) string { return "mnt:test" }
		got := suggestSameVolumeTempDir(dlDir, "mnt:test", sameVolOf, writable)
		want := filepath.Join(dlDir, ".amdl-tmp")
		if got != want {
			t.Fatalf("suggestSameVolumeTempDir = %q, want %q", got, want)
		}
	})

	t.Run("dangling symlink at sibling path falls back to hidden folder", func(t *testing.T) {
		root := t.TempDir()
		dlDir := filepath.Join(root, "downloads")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "does-not-exist"), filepath.Join(root, "amdl-tmp")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		sameVolOf := func(string) string { return "mnt:test" }
		got := suggestSameVolumeTempDir(dlDir, "mnt:test", sameVolOf, writable)
		want := filepath.Join(dlDir, ".amdl-tmp")
		if got != want {
			t.Fatalf("suggestSameVolumeTempDir with dangling symlink = %q, want %q", got, want)
		}
	})

	t.Run("network temp with local downloads recommends moving temp without probe", func(t *testing.T) {
		dl := directoryInspection{info: storageInfo{Name: "downloads_dir", Path: mntMusicDL, VolumeID: "mnt:10", PhysicalDiskID: "linux:nvme0n1", IsNetwork: boolPtr(false)}, fsid: "dev:259:1"}
		tmp := directoryInspection{info: storageInfo{Name: "temp_dir", Path: mntNASTmp, VolumeID: "mnt:99", FSType: "cifs", IsNetwork: boolPtr(true)}, fsid: "dev:0:99"}
		rel := evaluateStorageRelation(dl, tmp, nil, volOf, writable)
		if rel.Recommendation != StorageRecMoveTempToDownloads {
			t.Fatalf("recommendation = %q, want %q", rel.Recommendation, StorageRecMoveTempToDownloads)
		}
	})

	t.Run("docker dual bind mount same host filesystem", func(t *testing.T) {
		dl := directoryInspection{info: storageInfo{Name: "downloads_dir", Path: dockerMount, VolumeID: "mnt:20", IsNetwork: boolPtr(false)}, fsid: "dev:8:1"}
		tmp := directoryInspection{info: storageInfo{Name: "temp_dir", Path: dockerTmp, VolumeID: "mnt:21", IsNetwork: boolPtr(false)}, fsid: "dev:8:1"}
		rel := evaluateStorageRelation(dl, tmp, nil, volOf, writable)
		if rel.Recommendation != StorageRecMoveTempSameDisk {
			t.Fatalf("recommendation = %q, want %q", rel.Recommendation, StorageRecMoveTempSameDisk)
		}
		if rel.SamePhysicalDisk == nil || !*rel.SamePhysicalDisk || rel.SameFilesystem == nil || !*rel.SameFilesystem {
			t.Fatalf("unexpected flags: %+v", rel)
		}
		// Parent "/" is on mnt:1 != mnt:20, so must fall back to hidden folder inside /docker-mount.
		want := filepath.Join(dockerMount, ".amdl-tmp")
		if rel.SuggestedTempDir != want {
			t.Fatalf("suggested_temp_dir = %q, want %q", rel.SuggestedTempDir, want)
		}
	})

	t.Run("network downloads with local temp recommends keeping fast temp without probe", func(t *testing.T) {
		dl := directoryInspection{info: storageInfo{Name: "downloads_dir", Path: mntNASMusic, VolumeID: "mnt:99", FSType: "cifs", IsNetwork: boolPtr(true)}, fsid: "dev:0:99"}
		tmp := directoryInspection{info: storageInfo{Name: "temp_dir", Path: varTmpAMDL, VolumeID: "mnt:11", PhysicalDiskID: "linux:nvme0n1", IsNetwork: boolPtr(false)}, fsid: "dev:259:1"}
		rel := evaluateStorageRelation(dl, tmp, nil, volOf, writable)
		if rel.Recommendation != StorageRecKeepFastTemp {
			t.Fatalf("recommendation = %q, want %q", rel.Recommendation, StorageRecKeepFastTemp)
		}
	})

	t.Run("different local disks untested then classified by probe", func(t *testing.T) {
		dl := directoryInspection{info: storageInfo{Name: "downloads_dir", Path: mntMusicDL, VolumeID: "mnt:10", PhysicalDiskID: "linux:sda", IsNetwork: boolPtr(false)}, fsid: "dev:8:1"}
		tmp := directoryInspection{info: storageInfo{Name: "temp_dir", Path: varTmpAMDL, VolumeID: "mnt:11", PhysicalDiskID: "linux:nvme0n1", IsNetwork: boolPtr(false)}, fsid: "dev:259:1"}

		rel := evaluateStorageRelation(dl, tmp, nil, volOf, writable)
		if rel.Recommendation != StorageRecCrossVolumeUntested {
			t.Fatalf("untested recommendation = %q, want %q", rel.Recommendation, StorageRecCrossVolumeUntested)
		}

		// Slow HDD downloads (110 MB/s) vs fast NVMe temp (1500 MB/s) -> keep_fast_temp.
		slowHDD := &storageProbeResult{
			Downloads: storageDirProbe{Path: dl.info.Path, WriteMBps: 110, ReadMBps: 125},
			Temp:      storageDirProbe{Path: tmp.info.Path, WriteMBps: 1500, ReadMBps: 2400},
		}
		rel = evaluateStorageRelation(dl, tmp, slowHDD, volOf, writable)
		if rel.Recommendation != StorageRecKeepFastTemp || !rel.ProbeCached {
			t.Fatalf("slow HDD recommendation = %+v, want keep_fast_temp", rel)
		}

		// Two fast NVMe SSDs (1000 MB/s vs 2400 MB/s, ratio > 2x but downloads already >= 200 MB/s) -> move_temp_to_downloads.
		twoNVMe := &storageProbeResult{
			Downloads: storageDirProbe{Path: dl.info.Path, WriteMBps: 1000, ReadMBps: 1800},
			Temp:      storageDirProbe{Path: tmp.info.Path, WriteMBps: 2400, ReadMBps: 3500},
		}
		rel = evaluateStorageRelation(dl, tmp, twoNVMe, volOf, writable)
		if rel.Recommendation != StorageRecMoveTempToDownloads {
			t.Fatalf("two NVMe recommendation = %q, want %q", rel.Recommendation, StorageRecMoveTempToDownloads)
		}

		// Similar slower disks (120 vs 160 MB/s, ratio < 2x) -> move_temp_to_downloads.
		similar := &storageProbeResult{
			Downloads: storageDirProbe{Path: dl.info.Path, WriteMBps: 120, ReadMBps: 140},
			Temp:      storageDirProbe{Path: tmp.info.Path, WriteMBps: 160, ReadMBps: 180},
		}
		rel = evaluateStorageRelation(dl, tmp, similar, volOf, writable)
		if rel.Recommendation != StorageRecMoveTempToDownloads {
			t.Fatalf("similar speed recommendation = %q, want %q", rel.Recommendation, StorageRecMoveTempToDownloads)
		}
	})
}

func TestStorageProbeEndpointSameVolumeAndLiveDir(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	base := t.TempDir()
	cfg.Download.DownloadsDir = filepath.Join(base, "downloads")
	cfg.Download.TempDir = filepath.Join(base, "tmp")
	if err := os.MkdirAll(cfg.Download.DownloadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.Download.TempDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	server := newServer(t, Deps{Config: config.NewStore(cfg)})
	server.probeStorageDir = func(_ context.Context, dir string, _ uint64) storageDirProbe {
		calls.Add(1)
		return storageDirProbe{Path: dir, WriteMBps: 500, ReadMBps: 900, BytesTested: 16 << 20, DurationMS: 30}
	}

	// Same volume with empty body (OpenAPI requestBody is optional): succeeds
	// without running probeStorageDir.
	rec := requestJSON(t, server.Routes(), http.MethodPost, "/api/v1/system/storage-probe", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("empty body status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got storageProbeResult
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Recommendation != StorageRecSameVolume {
		t.Fatalf("recommendation = %q, want %q", got.Recommendation, StorageRecSameVolume)
	}
	if calls.Load() != 0 {
		t.Fatalf("same-volume probe called probeStorageDir %d times, want 0", calls.Load())
	}

	// Verify Go client ProbeStorage(ctx, false) end-to-end against live handler.
	ts := httptest.NewServer(server.Routes())
	defer ts.Close()
	cl, err := client.New(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if clRes, err := cl.ProbeStorage(context.Background(), false); err != nil || clRes.Recommendation != StorageRecSameVolume {
		t.Fatalf("client.ProbeStorage(false) = %+v, err=%v", clRes, err)
	}

	// Verify defaultProbeStorageDir directly on a real temp dir: low space guard & real cleanup.
	low := defaultProbeStorageDir(context.Background(), cfg.Download.TempDir, 64<<20)
	if !strings.Contains(low.Error, "insufficient free space") {
		t.Fatalf("low free space error = %q, want insufficient free space", low.Error)
	}

	// Only run live write test when temp dir actually has plenty of space.
	if info, err := inspectDisk(cfg.Download.TempDir); err == nil && info.FreeBytes >= storageProbeMinFreeBytes {
		real := defaultProbeStorageDir(context.Background(), cfg.Download.TempDir, info.FreeBytes)
		if real.Error != "" {
			t.Fatalf("real probe error = %q", real.Error)
		}
		if real.WriteMBps <= 0 || real.ReadMBps <= 0 || real.BytesTested <= 0 {
			t.Fatalf("real probe invalid numbers: %+v", real)
		}
		entries, err := os.ReadDir(cfg.Download.TempDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("probe left temporary files behind: %v", entries)
		}
	}
}

func TestConfigUpdateCreatesLeafTempDir(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	base := t.TempDir()
	cfg.Download.DownloadsDir = filepath.Join(base, "downloads")
	cfg.Download.TempDir = filepath.Join(base, "old-tmp")
	if err := os.MkdirAll(cfg.Download.DownloadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.Download.TempDir, 0o755); err != nil {
		t.Fatal(err)
	}
	server := newServer(t, Deps{Config: config.NewStore(cfg)})

	nextTemp := filepath.Join(base, "amdl-tmp")
	body, _ := json.Marshal(map[string]any{"download": map[string]any{"temp_dir": nextTemp}})
	rec := requestJSON(t, server.Routes(), http.MethodPut, "/api/v1/config", string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /config status = %d, body = %s", rec.Code, rec.Body.String())
	}
	info, err := os.Stat(nextTemp)
	if err != nil || !info.IsDir() {
		t.Fatalf("expected leaf temp_dir %q to be created, err=%v", nextTemp, err)
	}
}

func TestStorageProbeCachingRefreshAndSystemSurfacing(t *testing.T) {
	t.Parallel()
	mntHDD := filepath.FromSlash("/mnt/hdd")
	mntHDDMusic := filepath.FromSlash("/mnt/hdd/music")
	varTmpAMDL := filepath.FromSlash("/var/tmp/amdl")

	cfg := config.Default()
	cfg.Download.DownloadsDir = mntHDDMusic
	cfg.Download.TempDir = varTmpAMDL

	freeDL := uint64(500 << 30)
	totalDL := uint64(1000 << 30)
	freeTmp := uint64(100 << 30)
	totalTmp := uint64(500 << 30)

	var probeCalls atomic.Int32
	server := newServer(t, Deps{Config: config.NewStore(cfg)})
	server.volumeIDOf = func(p string) string {
		if p == mntHDD {
			return "mnt:hdd"
		}
		return "mnt:root"
	}
	server.dirWritableFn = func(string) bool { return true }
	server.inspectDir = func(name, path string) directoryInspection {
		if name == "downloads_dir" {
			return directoryInspection{
				info: storageInfo{
					Name: name, Path: path, FreeBytes: &freeDL, TotalBytes: &totalDL,
					VolumeID: "mnt:hdd", PhysicalDiskID: "linux:sda", FSType: "ext4", IsNetwork: boolPtr(false),
				},
				fsid: "dev:8:1",
			}
		}
		return directoryInspection{
			info: storageInfo{
				Name: name, Path: path, FreeBytes: &freeTmp, TotalBytes: &totalTmp,
				VolumeID: "mnt:nvme", PhysicalDiskID: "linux:nvme0n1", FSType: "btrfs", IsNetwork: boolPtr(false),
			},
			fsid: "dev:259:1",
		}
	}
	server.probeStorageDir = func(_ context.Context, dir string, _ uint64) storageDirProbe {
		probeCalls.Add(1)
		if dir == mntHDDMusic {
			return storageDirProbe{Path: dir, WriteMBps: 95.5, ReadMBps: 112.0, BytesTested: 16 << 20, DurationMS: 310}
		}
		return storageDirProbe{Path: dir, WriteMBps: 1480.0, ReadMBps: 2300.0, BytesTested: 16 << 20, DurationMS: 18}
	}

	// Before probe: GET /system reports cross_volume_untested and probe_cached: false.
	sysBefore := requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/system", "")
	if sysBefore.Code != http.StatusOK {
		t.Fatalf("GET /system status = %d, body = %s", sysBefore.Code, sysBefore.Body.String())
	}
	var sysObj struct {
		StorageRelation storageRelation `json:"storage_relation"`
	}
	if err := json.Unmarshal(sysBefore.Body.Bytes(), &sysObj); err != nil {
		t.Fatal(err)
	}
	if sysObj.StorageRelation.Recommendation != StorageRecCrossVolumeUntested || sysObj.StorageRelation.ProbeCached {
		t.Fatalf("before probe storage_relation = %+v", sysObj.StorageRelation)
	}

	// First POST runs the probe (2 dir calls) and classifies as keep_fast_temp.
	rec1 := requestJSON(t, server.Routes(), http.MethodPost, "/api/v1/system/storage-probe", `{}`)
	if rec1.Code != http.StatusOK {
		t.Fatalf("POST probe #1 status = %d, body = %s", rec1.Code, rec1.Body.String())
	}
	var res1 storageProbeResult
	if err := json.Unmarshal(rec1.Body.Bytes(), &res1); err != nil {
		t.Fatal(err)
	}
	if res1.Cached || res1.Recommendation != StorageRecKeepFastTemp || probeCalls.Load() != 2 {
		t.Fatalf("probe #1 = %+v, calls = %d", res1, probeCalls.Load())
	}

	// Second POST without refresh hits cache (still 2 calls total).
	rec2 := requestJSON(t, server.Routes(), http.MethodPost, "/api/v1/system/storage-probe", `{}`)
	var res2 storageProbeResult
	if err := json.Unmarshal(rec2.Body.Bytes(), &res2); err != nil {
		t.Fatal(err)
	}
	if !res2.Cached || probeCalls.Load() != 2 {
		t.Fatalf("probe #2 = %+v, calls = %d, want cached with 2 calls", res2, probeCalls.Load())
	}

	// GET /system now surfaces probe_cached: true and cached_probe without running any disk write.
	sysAfter := requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/system", "")
	if err := json.Unmarshal(sysAfter.Body.Bytes(), &sysObj); err != nil {
		t.Fatal(err)
	}
	if !sysObj.StorageRelation.ProbeCached || sysObj.StorageRelation.Recommendation != StorageRecKeepFastTemp || sysObj.StorageRelation.CachedProbe == nil {
		t.Fatalf("after probe storage_relation = %+v", sysObj.StorageRelation)
	}

	// POST with refresh: true re-runs the probe (4 calls total).
	rec3 := requestJSON(t, server.Routes(), http.MethodPost, "/api/v1/system/storage-probe", `{"refresh":true}`)
	var res3 storageProbeResult
	if err := json.Unmarshal(rec3.Body.Bytes(), &res3); err != nil {
		t.Fatal(err)
	}
	if res3.Cached || probeCalls.Load() != 4 {
		t.Fatalf("probe #3 = %+v, calls = %d, want fresh with 4 calls", res3, probeCalls.Load())
	}
}

func TestInspectDiskRejectsRegularFileAndReadOnlyDirectory(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	regularFile := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(regularFile, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectDisk(regularFile); err == nil {
		t.Fatalf("inspectDisk(%q) succeeded on a regular file, want error", regularFile)
	}
	fileInsp := inspectDirectory("downloads_dir", regularFile)
	if fileInsp.info.Error == "" || fileInsp.info.FreeBytes != nil || fileInsp.info.TotalBytes != nil {
		t.Fatalf("inspectDirectory on regular file = %+v, want error without free/total bytes", fileInsp.info)
	}

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		roDir := filepath.Join(base, "readonly")
		if err := os.MkdirAll(roDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })
		if _, err := inspectDisk(roDir); err == nil {
			t.Fatalf("inspectDisk(%q) succeeded on read-only directory, want error", roDir)
		}
		roInsp := inspectDirectory("downloads_dir", roDir)
		if roInsp.info.Error == "" || roInsp.info.FreeBytes != nil || roInsp.info.TotalBytes != nil {
			t.Fatalf("inspectDirectory on read-only dir = %+v, want error without free/total bytes", roInsp.info)
		}
		// Multi-level non-existent child under read-only ancestor must also fail.
		roNested := filepath.Join(roDir, "level1", "level2")
		if _, err := inspectDisk(roNested); err == nil {
			t.Fatalf("inspectDisk(%q) succeeded under read-only ancestor, want error", roNested)
		}
	}

	// R3 regression: multi-level non-existent subdir under a writable ancestor
	// passes both config validation and inspectDirectory, preserving display path.
	nested := filepath.Join(base, "new1", "new2", "downloads")
	if err := validateConfiguredDir("download.downloads_dir", nested, nil); err != nil {
		t.Fatalf("validateConfiguredDir(%q) = %v, want nil", nested, err)
	}
	nestedInsp := inspectDirectory("downloads_dir", nested)
	if nestedInsp.info.Error != "" || nestedInsp.info.FreeBytes == nil || nestedInsp.info.TotalBytes == nil {
		t.Fatalf("inspectDirectory(%q) = %+v, want healthy capacity from nearest writable ancestor", nested, nestedInsp.info)
	}
	if nestedInsp.info.Path != nested {
		t.Fatalf("inspectDirectory display Path = %q, want original %q", nestedInsp.info.Path, nested)
	}

	// Broken/dangling symlink must be rejected by both validation and inspectDisk.
	if runtime.GOOS != "windows" {
		dangling := filepath.Join(base, "dangling-link")
		if err := os.Symlink(filepath.Join(base, "does-not-exist-target"), dangling); err != nil {
			t.Fatal(err)
		}
		if err := validateConfiguredDir("download.downloads_dir", dangling, nil); err == nil {
			t.Fatalf("validateConfiguredDir accepted broken symlink %q", dangling)
		}
		if _, err := inspectDisk(dangling); err == nil {
			t.Fatalf("inspectDisk accepted broken symlink %q", dangling)
		}
		if _, err := inspectDisk(filepath.Join(dangling, "child")); err == nil {
			t.Fatalf("inspectDisk accepted child under broken symlink %q", dangling)
		}
	}
}
