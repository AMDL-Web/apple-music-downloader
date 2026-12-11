package upgrade

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
)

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
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := mgr.Get("partial-fail-test")
		if snap.State == StateIdle && snap.Probe != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := mgr.StartRun("partial-fail-test", Options{}); err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(deadline) {
		snap, _ := mgr.Get("partial-fail-test")
		if snap.State != StateRunning {
			if snap.State != StateFailed {
				t.Fatalf("partial failure state = %q, want %q", snap.State, StateFailed)
			}
			if snap.LastRun == nil || snap.LastRun.Migrated != 2 || snap.LastRun.Failed != 1 {
				t.Fatalf("unexpected LastRun: %+v", snap.LastRun)
			}
			if snap.Probe == nil || snap.Probe.Actionable != 1 {
				t.Fatalf("expected Actionable decremented to 1 for retry, got %+v", snap.Probe)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for partialFailTool run")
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
