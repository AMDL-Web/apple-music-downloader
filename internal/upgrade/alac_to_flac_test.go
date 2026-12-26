package upgrade

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func TestUpgradeSkipsReplacedDoneFile(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"faststart", "convert", "sync"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			root, ctx := t.TempDir(), t.Context()
			store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
			path := filepath.Join(root, "A.m4a")
			flac := filepath.Join(root, "A.flac")
			var tool Tool = &FaststartTool{Store: store}
			if mode == "faststart" {
				if err := os.WriteFile(path, makeMinimalTailMP4(make([]byte, 512)), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				tool = &ALACToFLACTool{Store: store}
				ffmpeg, err := exec.LookPath("ffmpeg")
				if err != nil {
					t.Skip("ffmpeg not found on PATH")
				}
				wav := filepath.Join(root, "src.wav")
				if err := writeTinyWAVForUpgradeTest(wav, 44100, 2, 4096); err != nil {
					t.Fatal(err)
				}
				codec, dst := "alac", path
				if mode == "sync" {
					codec, dst = "flac", flac
				}
				if out, err := exec.Command(ffmpeg, "-v", "error", "-i", wav, "-c:a", codec, dst).CombinedOutput(); err != nil {
					t.Fatalf("ffmpeg: %v (%s)", err, out)
				}
			}
			now := time.Unix(1700000000, 0).UTC()
			key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "r", SongID: "1", Slot: domain.SlotMain}
			if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "r", SongIDs: []string{"1"}, Source: domain.SourceManual, Now: now}); err != nil {
				t.Fatal(err)
			}
			if err := store.MarkFileDone(ctx, key, db.FileOutcome{Path: path, Codec: "alac", Now: now}); err != nil {
				t.Fatal(err)
			}
			// The initial running notification is synchronous, after the scan
			// and before any migration. Replace the slot at this exact boundary.
			out := db.FileOutcome{Path: path, Codec: "alac", FileSize: 555, Now: now.Add(time.Second)}
			if mode != "convert" {
				out.Path, out.Codec = filepath.Join(root, "B.flac"), "flac"
			}
			run, err := tool.Run(ctx, tool.DefaultOptions(), func(progress RunProgress) {
				if progress.Phase == "running" && progress.Processed == 0 {
					if err := store.MarkFileDone(ctx, key, out); err != nil {
						t.Error(err)
					}
				}
			})
			if err != nil || run.Failed != 0 || run.Synced != 0 {
				t.Fatalf("stale migration: %+v, %v", run, err)
			}
			got, err := store.GetFile(ctx, key)
			if err != nil || got.Path != filepath.Base(out.Path) || got.Codec != out.Codec || got.FileSize != out.FileSize ||
				got.AudioState != domain.AudioDone || !got.UpdatedAt.Equal(out.Now) {
				t.Fatalf("replacement overwritten: %+v, %v", got, err)
			}
			if mode == "convert" {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("stale conversion removed source: %v", err)
				}
				if _, err := os.Stat(flac); !os.IsNotExist(err) || run.Skipped != 1 {
					t.Fatalf("stale conversion not rolled back: %+v, %v", run, err)
				}
			}
		})
	}
}

func writeTinyWAVForUpgradeTest(path string, sampleRate, channels, frames int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	dataSize := frames * channels * 2
	var hdr [44]byte
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(36+dataSize))
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16)
	binary.LittleEndian.PutUint16(hdr[20:22], 1)
	binary.LittleEndian.PutUint16(hdr[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(hdr[28:32], uint32(sampleRate*channels*2))
	binary.LittleEndian.PutUint16(hdr[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(hdr[34:36], 16)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], uint32(dataSize))
	if _, err := f.Write(hdr[:]); err != nil {
		return err
	}
	buf := make([]byte, dataSize)
	for i := range frames {
		v := int16(math.Sin(float64(i)*0.1) * 12000)
		for ch := range channels {
			binary.LittleEndian.PutUint16(buf[(i*channels+ch)*2:], uint16(v))
		}
	}
	_, err = f.Write(buf)
	return err
}

func TestALACToFLACToolProbeAndRunUpdatesDB(t *testing.T) {
	t.Parallel()
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found on PATH")
	}

	dir := t.TempDir()
	musicDir := filepath.Join(dir, "music")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wavPath := filepath.Join(dir, "src.wav")
	if err := writeTinyWAVForUpgradeTest(wavPath, 44100, 2, 4096); err != nil {
		t.Fatal(err)
	}
	alacPath := filepath.Join(musicDir, "01. Lossless.m4a")
	aacPath := filepath.Join(musicDir, "02. Lossy.m4a")
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", alacPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg alac: %v (%s)", err, string(out))
	}
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "aac", "-b:a", "256k", aacPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg aac: %v (%s)", err, string(out))
	}

	store, err := db.OpenWith(filepath.Join(dir, "amdl.db"), db.Options{DownloadsDir: musicDir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "alb1", Name: "Test Album", ArtistName: "Test Artist"},
		Tracks: []domain.Track{
			{SongID: "s1", Name: "Lossless", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available},
			{SongID: "s2", Name: "Lossy", TrackNumber: 2, SongNumber: 2, Wanted: true, Availability: domain.Available},
		},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	alacKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain}
	aacKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s2", Slot: domain.SlotMain}
	for _, tc := range []struct {
		key   domain.FileKey
		path  string
		codec string
	}{
		{alacKey, alacPath, "alac"},
		{aacKey, aacPath, "aac"},
	} {
		st, _ := os.Stat(tc.path)
		if err := store.ClaimPath(ctx, tc.key, tc.path, "run1", now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileDone(ctx, tc.key, db.FileOutcome{
			Path:     tc.path,
			Codec:    tc.codec,
			FileSize: st.Size(),
			RunID:    "run1",
			Now:      now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	tool := &ALACToFLACTool{
		Store:        store,
		DownloadsDir: func() string { return musicDir },
		Concurrency:  1,
	}

	probe, err := tool.Probe(ctx, tool.DefaultOptions(), nil)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if probe.Scanned != 2 || probe.Actionable != 1 || probe.Unsupported != 1 || probe.Compliant != 0 {
		t.Fatalf("unexpected probe: %+v", probe)
	}

	run, err := tool.Run(ctx, Options{
		Scope:            ScopeDB,
		PreserveModTime:  BoolPtr(true),
		CompressionLevel: IntPtr(5),
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if run.Migrated != 1 || run.Skipped != 1 || run.Failed != 0 {
		t.Fatalf("unexpected run: %+v", run)
	}

	// Verify DB row updated to .flac + codec=flac, while AAC stayed .m4a + codec=aac.
	doneFiles, err := store.DoneFiles(ctx, domain.ResourceAlbum, "alb1")
	if err != nil {
		t.Fatal(err)
	}
	gotBySong := map[string]db.DoneFile{}
	for _, df := range doneFiles {
		gotBySong[df.Key.SongID] = df
	}
	wantFLAC := filepath.Join(musicDir, "01. Lossless.flac")
	if gotBySong["s1"].Path != wantFLAC {
		t.Fatalf("s1 after migrate = %+v, want path=%q", gotBySong["s1"], wantFLAC)
	}
	if gotBySong["s2"].Path != aacPath {
		t.Fatalf("s2 after migrate = %+v, want unchanged AAC", gotBySong["s2"])
	}
	// Verify DB codec column is updated to "flac" by checking RequestSlot("alac") -> ErrQualityPresent.
	alacExtra := alacKey
	alacExtra.Slot = "alac"
	if err := store.RequestSlot(ctx, alacExtra, now.Add(time.Minute)); err != db.ErrQualityPresent {
		t.Fatalf("RequestSlot(alac) after migration = %v, want db.ErrQualityPresent", err)
	}

	// Second probe reports 1 compliant (the new .flac) and 1 unsupported (AAC).
	probe2, err := tool.Probe(ctx, tool.DefaultOptions(), nil)
	if err != nil {
		t.Fatalf("Probe after run: %v", err)
	}
	if probe2.Actionable != 0 || probe2.Compliant != 1 || probe2.Unsupported != 1 {
		t.Fatalf("unexpected second probe: %+v", probe2)
	}
}

type partialFailTool struct{}

func (partialFailTool) ID() string              { return "partial-fail-test" }
func (partialFailTool) MinVersion() string      { return "2.5.0" }
func (partialFailTool) DefaultOptions() Options { return Options{Scope: ScopeDB} }
func (partialFailTool) Probe(context.Context, Options, func(RunProgress)) (ProbeSummary, error) {
	return ProbeSummary{Scanned: 3, Actionable: 3, Scope: ScopeDB}, nil
}
func (partialFailTool) Run(context.Context, Options, func(RunProgress)) (RunSummary, error) {
	return RunSummary{Migrated: 2, Failed: 1, LastError: "corrupt track"}, nil
}

func TestManagerPartialFailureTransitionsToFailedNotDone(t *testing.T) {
	t.Parallel()
	mgr := NewManager(nil, nil, partialFailTool{})
	defer mgr.Close()

	if _, err := mgr.StartScan("partial-fail-test", Options{}); err != nil {
		t.Fatal(err)
	}
	snap := waitUntilIdleOrDone(t, mgr, "partial-fail-test")
	if snap.State != StateIdle || snap.Probe == nil {
		t.Fatalf("unexpected scan result: %+v", snap)
	}
	if _, err := mgr.StartRun("partial-fail-test", Options{}); err != nil {
		t.Fatal(err)
	}
	snap = waitUntilIdleOrDone(t, mgr, "partial-fail-test")
	if snap.State != StateFailed {
		t.Fatalf("partial failure state = %q, want %q", snap.State, StateFailed)
	}
	if snap.LastRun == nil || snap.LastRun.Migrated != 2 || snap.LastRun.Failed != 1 {
		t.Fatalf("unexpected LastRun: %+v", snap.LastRun)
	}
	if snap.Probe == nil || snap.Probe.Actionable != 1 {
		t.Fatalf("expected Actionable decremented to 1 for retry, got %+v", snap.Probe)
	}
}

func TestALACToFLACWorkersForCPUs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		cpus int
		want int
	}{
		{1, 2},
		{2, 2},
		{4, 2},
		{6, 4},
		{8, 6},
		{10, 8},
		{16, 8},
		{24, 8},
	}
	for _, tc := range cases {
		if got := alacToFLACWorkersForCPUs(tc.cpus); got != tc.want {
			t.Errorf("alacToFLACWorkersForCPUs(%d) = %d, want %d", tc.cpus, got, tc.want)
		}
	}
}

func TestALACToFLACToolProbeDamagedExistingFLACAndHookDBSync(t *testing.T) {
	t.Parallel()
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found on PATH")
	}

	dir := t.TempDir()
	musicDir := filepath.Join(dir, "music")
	albDir := filepath.Join(musicDir, "Artist", "Album")
	if err := os.MkdirAll(albDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wavPath := filepath.Join(dir, "src.wav")
	if err := writeTinyWAVForUpgradeTest(wavPath, 44100, 2, 4096); err != nil {
		t.Fatal(err)
	}

	// 1. DB-recorded damaged ALAC track (already patched at download time).
	damagedDBPath := filepath.Join(albDir, "01. Damaged DB.m4a")
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", damagedDBPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg alac 1: %v (%s)", err, string(out))
	}
	// 2. Track with BOTH .m4a and pre-existing sibling .flac on disk (must be flagged and skipped).
	existingM4A := filepath.Join(albDir, "02. Already Has FLAC.m4a")
	existingFLAC := filepath.Join(albDir, "02. Already Has FLAC.flac")
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", existingM4A).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg alac 2: %v (%s)", err, string(out))
	}
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "flac", existingFLAC).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg flac 2: %v (%s)", err, string(out))
	}
	existingFLACStatBefore, _ := os.Stat(existingFLAC)

	// 3. Hook-converted track: DB still points to .m4a (now gone), valid .flac exists on disk.
	hookM4A := filepath.Join(albDir, "03. Hook Converted.m4a")
	hookFLAC := filepath.Join(albDir, "03. Hook Converted.flac")
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "flac", hookFLAC).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg flac 3: %v (%s)", err, string(out))
	}

	// 4. Untouched damaged ALAC track on disk (not in DB; detected under ScopeDir).
	noiseWAV := filepath.Join(dir, "noise.wav")
	if f, err := os.Create(noiseWAV); err != nil {
		t.Fatal(err)
	} else {
		frames := 4096 * 2
		dataSize := frames * 2 * 2
		var hdr [44]byte
		copy(hdr[0:4], "RIFF")
		binary.LittleEndian.PutUint32(hdr[4:8], uint32(36+dataSize))
		copy(hdr[8:12], "WAVE")
		copy(hdr[12:16], "fmt ")
		binary.LittleEndian.PutUint32(hdr[16:20], 16)
		binary.LittleEndian.PutUint16(hdr[20:22], 1)
		binary.LittleEndian.PutUint16(hdr[22:24], 2)
		binary.LittleEndian.PutUint32(hdr[24:28], 44100)
		binary.LittleEndian.PutUint32(hdr[28:32], 44100*4)
		binary.LittleEndian.PutUint16(hdr[32:34], 4)
		binary.LittleEndian.PutUint16(hdr[34:36], 16)
		copy(hdr[36:40], "data")
		binary.LittleEndian.PutUint32(hdr[40:44], uint32(dataSize))
		_, _ = f.Write(hdr[:])
		buf := make([]byte, dataSize)
		var rng uint64 = 0x9e3779b97f4a7c15
		for i := 0; i < dataSize; i += 2 {
			rng ^= rng << 13
			rng ^= rng >> 7
			rng ^= rng << 17
			binary.LittleEndian.PutUint16(buf[i:], uint16(rng))
		}
		_, _ = f.Write(buf)
		_ = f.Close()
	}
	untouchedDiskPath := filepath.Join(albDir, "04. Untouched Disk.m4a")
	if out, err := exec.Command(ffmpegPath, "-nostdin", "-y", "-v", "error", "-i", noiseWAV, "-c:a", "alac", untouchedDiskPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg escape 4: %v (%s)", err, string(out))
	}
	raw, err := os.ReadFile(untouchedDiskPath)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := ammp4.InspectMP4Layout(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(layout.Tracks) == 0 || layout.Tracks[0].ALAC == nil {
		t.Fatalf("InspectMP4Layout: %v", err)
	}
	loc := layout.Tracks[0].Samples[0]
	raw[loc.Offset+int64(loc.Size)-1] = 0x15
	if err := os.WriteFile(untouchedDiskPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := db.OpenWith(filepath.Join(dir, "amdl.db"), db.Options{DownloadsDir: musicDir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "alb1", Name: "Album", ArtistName: "Artist"},
		Tracks: []domain.Track{
			{SongID: "s1", Name: "Damaged DB", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available},
			{SongID: "s2", Name: "Already Has FLAC", TrackNumber: 2, SongNumber: 2, Wanted: true, Availability: domain.Available},
			{SongID: "s3", Name: "Hook Converted", TrackNumber: 3, SongNumber: 3, Wanted: true, Availability: domain.Available},
		},
		Storefront: "jp",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}

	k1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain}
	k2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s2", Slot: domain.SlotMain}
	k3 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s3", Slot: domain.SlotMain}

	for _, tc := range []struct {
		key  domain.FileKey
		path string
		dmg  *domain.ALACDamage
	}{
		{k1, damagedDBPath, &domain.ALACDamage{PatchedPackets: 2, DamagedEscapeFrames: 2, FrameIndices: []int{12, 45}, SamplesPerFrame: 4096}},
		{k2, existingM4A, nil},
		{k3, hookM4A, nil},
	} {
		if err := store.ClaimPath(ctx, tc.key, tc.path, "run1", now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileDone(ctx, tc.key, db.FileOutcome{
			Path:       tc.path,
			Codec:      "alac",
			SampleRate: 44100,
			FileSize:   12345,
			ALACDamage: tc.dmg,
			RunID:      "run1",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	tool := &ALACToFLACTool{
		Store:        store,
		DownloadsDir: func() string { return musicDir },
		Concurrency:  1,
	}

	// Probe in ScopeDB: s1 is actionable + damaged, s2 is existing_flac (not actionable), s3 is db_path_sync.
	probeDB, err := tool.Probe(ctx, Options{Scope: ScopeDB}, nil)
	if err != nil {
		t.Fatalf("Probe(db): %v", err)
	}
	if probeDB.Scanned != 3 || probeDB.Actionable != 1 || probeDB.DamagedSources != 1 || probeDB.ExistingFLAC != 1 || probeDB.DBPathSync != 1 || probeDB.Missing != 0 {
		t.Fatalf("unexpected Probe(db): %+v", probeDB)
	}
	if len(probeDB.DamagedFiles) != 1 || probeDB.DamagedFiles[0].Path != "Artist/Album/01. Damaged DB.m4a" || probeDB.DamagedFiles[0].DamagedEscapeFrames != 2 {
		t.Fatalf("unexpected DamagedFiles: %+v", probeDB.DamagedFiles)
	}
	if len(probeDB.ExistingFLACFiles) != 1 || probeDB.ExistingFLACFiles[0] != "Artist/Album/02. Already Has FLAC.m4a" {
		t.Fatalf("unexpected ExistingFLACFiles: %+v", probeDB.ExistingFLACFiles)
	}
	if len(probeDB.DBPathSyncFiles) != 1 || probeDB.DBPathSyncFiles[0] != "Artist/Album/03. Hook Converted.flac" {
		t.Fatalf("unexpected DBPathSyncFiles: %+v", probeDB.DBPathSyncFiles)
	}

	// Probe in ScopeDir also discovers the untouched damaged disk-only file without double-counting hookFLAC.
	probeDir, err := tool.Probe(ctx, Options{Scope: ScopeDir}, nil)
	if err != nil {
		t.Fatalf("Probe(dir): %v", err)
	}
	if probeDir.Actionable != 2 || probeDir.DamagedSources != 2 || probeDir.ExistingFLAC != 1 || probeDir.DBPathSync != 1 {
		t.Fatalf("unexpected Probe(dir): %+v", probeDir)
	}
	if len(probeDir.DamagedFiles) != 2 || !probeDir.DamagedFiles[1].Untouched {
		t.Fatalf("expected untouched disk file in DamagedFiles: %+v", probeDir.DamagedFiles)
	}

	// Run in ScopeDB: converts s1, syncs DB path for s3, skips s2 without touching existing .flac or .m4a.
	run, err := tool.Run(ctx, Options{Scope: ScopeDB, PreserveModTime: BoolPtr(true)}, nil)
	if err != nil {
		t.Fatalf("Run(db): %v", err)
	}
	if run.Migrated != 1 || run.Synced != 1 || run.Skipped != 1 || run.Failed != 0 {
		t.Fatalf("unexpected Run(db): %+v", run)
	}

	// Verify s3 DB row was synced to hookFLAC with codec=flac and actual file size.
	s3File, err := store.GetFile(ctx, k3)
	if err != nil {
		t.Fatal(err)
	}
	hookStat, _ := os.Stat(hookFLAC)
	if s3File.Codec != "flac" || s3File.FileSize != hookStat.Size() || filepath.Base(s3File.Path) != "03. Hook Converted.flac" {
		t.Fatalf("s3 after DB path sync = %+v", s3File)
	}
	// Verify s2's existing .flac and .m4a were both left completely untouched.
	if _, err := os.Stat(existingM4A); err != nil {
		t.Fatalf("existingM4A should stay untouched: %v", err)
	}
	existingFLACStatAfter, err := os.Stat(existingFLAC)
	if err != nil || existingFLACStatAfter.Size() != existingFLACStatBefore.Size() {
		t.Fatalf("existingFLAC modified unexpectedly: err=%v before=%d after=%d", err, existingFLACStatBefore.Size(), existingFLACStatAfter.Size())
	}
	// Verify s1 preserved alac_damage in DB after converting to .flac.
	s1File, err := store.GetFile(ctx, k1)
	if err != nil {
		t.Fatal(err)
	}
	if s1File.Codec != "flac" || !s1File.ALACDamage.HasEscapeDamage() {
		t.Fatalf("s1 after migration lost codec or alac_damage: %+v", s1File)
	}
}

func TestALACToFLACPartialRunRecalculatesEstimatedBytes(t *testing.T) {
	t.Parallel()
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found on PATH")
	}

	dir := t.TempDir()
	musicDir := filepath.Join(dir, "music")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wavSmall := filepath.Join(dir, "small.wav")
	wavLarge := filepath.Join(dir, "large.wav")
	if err := writeTinyWAVForUpgradeTest(wavSmall, 44100, 2, 4096); err != nil {
		t.Fatal(err)
	}
	if err := writeTinyWAVForUpgradeTest(wavLarge, 44100, 2, 44100); err != nil {
		t.Fatal(err)
	}
	track1 := filepath.Join(musicDir, "01. Small.m4a")
	track2 := filepath.Join(musicDir, "02. Large.m4a")
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavSmall, "-c:a", "alac", track1).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg track1: %v (%s)", err, string(out))
	}
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavLarge, "-c:a", "alac", track2).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg track2: %v (%s)", err, string(out))
	}
	st1, err := os.Stat(track1)
	if err != nil {
		t.Fatal(err)
	}
	st2, err := os.Stat(track2)
	if err != nil {
		t.Fatal(err)
	}

	store := dbtest.OpenWith(t, db.Options{DownloadsDir: musicDir})
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb1", SongIDs: []string{"s1", "s2"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		song string
		path string
		size int64
	}{
		{"s1", track1, st1.Size()},
		{"s2", track2, st2.Size()},
	} {
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: tc.song, Slot: domain.SlotMain}
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{Path: tc.path, Codec: "alac", FileSize: tc.size, Now: now}); err != nil {
			t.Fatal(err)
		}
	}

	calls := 0
	tool := &ALACToFLACTool{
		Store:        store,
		DownloadsDir: func() string { return musicDir },
		Concurrency:  1,
		FreeSpaceFn: func(string) (uint64, error) {
			calls++
			if calls == 2 {
				return 0, nil // force disk-space stop after first track
			}
			return 1 << 40, nil
		},
	}
	mgr := NewManager(store, nil, tool)
	defer mgr.Close()

	if _, err := mgr.StartScan(ToolIDALACToFLAC, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	scanned := waitUntilIdleOrDone(t, mgr, ToolIDALACToFLAC)
	if scanned.Probe == nil || scanned.Probe.Actionable != 2 || scanned.Probe.EstimatedBytes != st1.Size()+st2.Size() {
		t.Fatalf("initial scan = %+v, want actionable=2 bytes=%d", scanned.Probe, st1.Size()+st2.Size())
	}

	// Partial run stops after migrating track1; remaining probe must carry exact track2 size.
	if _, err := mgr.StartRun(ToolIDALACToFLAC, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	partial := waitUntilIdleOrDone(t, mgr, ToolIDALACToFLAC)
	if partial.LastRun == nil || partial.LastRun.Migrated != 1 {
		t.Fatalf("partial last_run = %+v, want migrated=1", partial.LastRun)
	}
	if partial.Probe == nil || partial.Probe.Actionable != 1 || partial.Probe.Compliant != 1 || partial.Probe.EstimatedBytes != st2.Size() {
		t.Fatalf("partial remaining probe = %+v, want actionable=1 compliant=1 estimated_bytes=%d", partial.Probe, st2.Size())
	}

	// Resuming migrates only track2 and zeros EstimatedBytes.
	if _, err := mgr.StartRun(ToolIDALACToFLAC, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	done := waitUntilIdleOrDone(t, mgr, ToolIDALACToFLAC)
	if done.State != StateDone || done.LastRun == nil || done.LastRun.Migrated != 1 {
		t.Fatalf("resume result = %+v, want done with migrated=1", done)
	}
	if done.Probe == nil || done.Probe.Actionable != 0 || done.Probe.Compliant != 2 || done.Probe.EstimatedBytes != 0 {
		t.Fatalf("final probe = %+v, want actionable=0 compliant=2 estimated_bytes=0", done.Probe)
	}
}
