package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/hooks"
	"amdl/internal/jobs"

	flacpcm "github.com/tphakala/go-flac/pcm"
)

const faultLyrics = `<tt><body><div><p begin="00:01.000">line</p></div></body></tt>`
const faultExit = 73

// Exit without unwinding finalizeTrackOutput's deferred sidecar cleanup.
type interruptedCommit struct {
	realMedia
	point string
}

func (m interruptedCommit) commit(staged stagedFile, dst string) (int64, error) {
	if m.point == "copy" {
		// stdin is a pipe held open by the parent, so the copy cannot reach
		// EOF or rename its staging file before we observe a partial write.
		go func() {
			for {
				entries, err := os.ReadDir(filepath.Dir(dst))
				if err != nil {
					panic(err)
				}
				for _, entry := range entries {
					if isStagedPart(entry.Name(), filepath.Base(dst)) {
						if info, err := entry.Info(); err == nil && info.Size() > 0 {
							os.Exit(faultExit)
						}
					}
				}
				time.Sleep(time.Millisecond)
			}
		}()
		return finalizeToOutputWithRenameSize("/dev/stdin", dst, nil, func(string, string) error { return syscall.EXDEV })
	}
	size, err := m.realMedia.commit(staged, dst)
	if err == nil && m.point == "rename" {
		os.Exit(faultExit)
	}
	return size, err
}

// TestOutputCrashProcess runs in a subprocess with the parent's isolated
// database. Only the transfer is replaced with a small, decodable FLAC.
func TestOutputCrashProcess(t *testing.T) {
	t.Parallel()
	point := os.Getenv("AMDL_TEST_OUTPUT_FAULT")
	if point == "" {
		t.Skip("subprocess only")
	}
	dst := os.Getenv("AMDL_TEST_OUTPUT_PATH")
	cfg := faultConfig(filepath.Dir(filepath.Dir(dst)), os.Getenv("AMDL_TEST_OUTPUT_TEMP"))
	store, err := db.OpenWith(os.Getenv("AMDL_TEST_OUTPUT_DB"), db.Options{DownloadsDir: cfg.Download.DownloadsDir})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	job, err := store.GetJob(ctx, "run")
	if err != nil {
		t.Fatal(err)
	}
	d := newTestDownloader(&Downloader{cfg: cfg})
	m := jobs.NewManager(store, events.NewHub(), d, 1, discardLogger())
	m.SetConfig(func() config.Config { return cfg })
	plan, err := m.PlanRun(ctx, job)
	if err != nil || len(plan.Slots) != 1 {
		t.Fatalf("plan = %+v, err = %v", plan, err)
	}
	items, err := m.ListItems(ctx, job.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	r := d.newTrackRun(job, items[0], applemusic.Song{}, trackTarget{}, nil, m)
	r.record, r.slot = m, &plan.Slots[0]
	if skip, err := r.claimOutput(ctx, dst, ""); err != nil || skip {
		t.Fatalf("claim = %v, %v", skip, err)
	}
	var audio bytes.Buffer
	if err := flacpcm.EncodeInterleaved(&audio, flacpcm.Config{SampleRate: 44100, Channels: 2, BitDepth: 16}, bytes.Repeat([]byte{1, 2, 3, 4}, 4096)); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(cfg.Download.TempDir, "flat.flac")
	if err := os.WriteFile(src, audio.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	lyrics, err := renderLyrics(faultLyrics, cfg.Download, cfg.Catalog.Language)
	if err != nil {
		t.Fatal(err)
	}
	r.item.HasLyrics = true
	r.item.LyricsStatus = domain.LyricsFetched
	err = d.finalizeTrackOutput(ctx, interruptedCommit{realMedia{d: d}, point}, trackOutput{
		job: job, item: &r.item, reporter: m, codec: "alac", lyrics: lyrics,
		staged: stagedFile{path: src, codec: "flac"}, outPath: dst, labels: enhancedOutputLabels,
	}, r.stageSetter(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if point == "installed" {
		os.Exit(faultExit)
	}
	if point != "slot" && point != "terminal" {
		t.Fatalf("missed interruption at %s", point)
	}
	if err := m.UpdateItem(ctx, &r.item); err != nil {
		t.Fatal(err)
	}
	r.reportSlot(ctx, nil)
	if point == "terminal" {
		// The terminal row and event committed, but dispatch has not run.
		job.Status, job.FinishedAt = domain.JobCompleted, &job.UpdatedAt
		if _, err := store.FinalizeJob(ctx, job, domain.Event{JobID: job.ID, Type: domain.EventJobFinished}); err != nil {
			t.Fatal(err)
		}
	}
	os.Exit(faultExit)
}

func faultConfig(dir, temp string) config.Config {
	cfg := config.Default()
	cfg.Download.DownloadsDir, cfg.Download.TempDir = dir, temp
	cfg.Download.LibraryPathFormat = "{AlbumName}/{SongNumber}. {SongName}"
	cfg.Download.LosslessFormat = config.LosslessFormatFLAC
	cfg.Download.LyricsFiles = []string{"lrc", "ttml"}
	cfg.Download.QualityPriority = []string{"alac"}
	cfg.Download.MaxAttempts = 1
	cfg.Download.SaveAlbumCover, cfg.Download.SaveArtistCover, cfg.Download.EmbedCover = false, false, false
	cfg.Catalog.MotionArtworkEnabled = false
	return cfg
}

func TestOutputReconciliation(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"copy", "rename", "sidecar", "installed", "slot", "terminal"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			testOutputReconciliation(t, point)
		})
	}
}

func testOutputReconciliation(t *testing.T, point string) {
	if point == "copy" {
		if _, err := os.Lstat("/dev/stdin"); err != nil {
			t.Skip("requires /dev/stdin")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cfg := faultConfig(t.TempDir(), t.TempDir())
	dst := filepath.Join(cfg.Download.DownloadsDir, "Album", "1. Song.flac")
	lrc, ttml := lyricsSidecarPath(dst, "lrc"), lyricsSidecarPath(dst, "ttml")
	if point == "sidecar" {
		if err := os.MkdirAll(ttml, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hits := &callLog{}
	wire := buildTestALACFragmentedMP4(t, 44100, 16, [][][]byte{buildSineALACPackets(44100, 16, 440, 0.5, 1)})
	server := hlsServer(t, map[string]string{
		"/master.m3u8": `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-alac-stereo-44100-16",NAME="Lossless",BIT-DEPTH=16,SAMPLE-RATE=44100
#EXT-X-STREAM-INF:BANDWIDTH=900000,AUDIO="audio-alac-stereo-44100-16",CODECS="alac"
audio.m3u8
`,
		"/audio.m3u8": qualityTestMediaPlaylist, "/media.mp4": string(wire),
	}, hits)
	song := applemusic.Song{ID: "11", Name: "Song", AlbumID: "1", HasLyrics: true, TrackNumber: 1, EnhancedHLS: server.URL + "/master.m3u8"}
	album := applemusic.Collection{ID: "1", Type: applemusic.TypeAlbum, Name: "Album", TrackCount: 1, Tracks: []applemusic.Song{song}}
	opts := db.Options{DownloadsDir: cfg.Download.DownloadsDir}
	store, path := dbtest.OpenPath(t, opts)
	now := time.Now().UTC()
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	read := albumRead(album, "cn")
	read.Now = now
	if err := store.ApplyAlbumRead(ctx, read); err != nil {
		t.Fatal(err)
	}
	job := domain.Job{ID: "run", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "1", Status: domain.JobRunning, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	// For a normal I/O failure, let the whole job run to its failed
	// terminal status, including the manager's hook decision.
	if point != "sidecar" {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		crashOutput(t, ctx, cfg, point, path, dst)
		var err error
		store, err = db.OpenWith(path, opts)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
	}
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "1", SongID: "11", Slot: domain.SlotMain}
	var calls atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		var payload hooks.Payload
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || len(payload.Items) != 1 || payload.Items[0].OutputPath != dst {
			t.Errorf("hook payload: %+v %v", payload, err)
		}
		j, err := store.GetJob(ctx, payload.Job.ID)
		if err != nil || j.Status != domain.JobCompleted {
			t.Errorf("hook before completion: %+v %v", j, err)
		}
		f, err := store.GetFile(ctx, key)
		if err != nil || f.AudioState != domain.AudioDone || f.LyricsState != domain.LyricsFetched {
			t.Errorf("hook before slot committed: %+v %v", f, err)
		}
		for _, p := range []string{dst, lrc, ttml} {
			if outputFileSize(p) == 0 {
				t.Errorf("hook with missing %s", p)
			}
		}
	}))
	defer hook.Close()
	wrapperCalls := &callLog{}
	run := func(wantRuns int, status domain.JobStatus) {
		t.Helper()
		d := newTestDownloader(&Downloader{
			cfg: cfg, http: server.Client(),
			catalog: fakeDownloaderCatalog{album: album, song: song},
			wrapper: fakeDownloaderWrapper{status: readyWrapper, lyrics: faultLyrics, m3u8: song.EnhancedHLS, calls: wrapperCalls},
		})
		recoverOutput(t, ctx, store, d, job.ID, hook.URL, wantRuns, status)
	}
	if point == "sidecar" {
		run(1, domain.JobFailed)
		if calls.Load() != 0 {
			t.Fatal("success hook fired for a failed sidecar install")
		}
	}
	file, err := store.GetFile(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(dst)
	if point == "copy" {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("partial audio published: %v", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	if point == "sidecar" {
		items, err := store.ListItems(ctx, job.ID)
		if err != nil || len(items) != 1 || items[0].Status != domain.ItemFailed || !strings.Contains(items[0].Error, "write lyrics file") || file.AudioState != domain.AudioFailed || file.LastError != items[0].Error {
			t.Fatalf("failed item/slot: %+v %+v %v", items, file, err)
		}
		if err := os.Remove(ttml); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lrc, []byte("user lyrics"), 0o644); err != nil {
			t.Fatal(err)
		}
		m := jobs.NewManager(store, events.NewHub(), nil, 1, discardLogger())
		m.SetConfig(func() config.Config { return cfg })
		retry, err := m.RetryRun(ctx, job.ID)
		if err != nil || retry.Job == nil {
			t.Fatalf("retry: %+v %v", retry, err)
		}
		job = *retry.Job
	} else {
		want := domain.AudioRunning
		if point == "slot" || point == "terminal" {
			want = domain.AudioDone
		}
		if file.AudioState != want {
			t.Fatalf("interrupted slot: %+v, want %s", file, want)
		}
	}
	// Delivery is best effort. A crash between terminal commit and dispatch
	// loses that notification. A restart must not replay a terminal run.
	wantCalls := int32(1)
	if point == "terminal" {
		wantCalls = 0
	}
	for pass := range 2 {
		run(int(wantCalls)*(1-pass), domain.JobCompleted)
		if calls.Load() != wantCalls {
			t.Fatalf("pass %d: %d hooks", pass, calls.Load())
		}
		audio, err := os.ReadFile(dst)
		if err != nil || (before != nil && !bytes.Equal(before, audio)) {
			t.Fatalf("audio replaced: %v", err)
		}
		before = audio
		if pcm, _, err := flacpcm.DecodeInterleaved(bytes.NewReader(audio)); err != nil || len(pcm) != 4096*4 {
			t.Fatalf("decode: %d bytes %v", len(pcm), err)
		}
		file, err = store.GetFile(ctx, key)
		if err != nil || file.AudioState != domain.AudioDone || file.LyricsState != domain.LyricsFetched || file.FileSize != int64(len(audio)) || file.LastRunID != job.ID || file.Failures != 0 {
			t.Errorf("pass %d: file %+v %v", pass, file, err)
		}
		items, err := store.ListItems(ctx, job.ID)
		if err != nil || len(items) != 1 || !items[0].Finished() || !items[0].HasLyrics || items[0].LyricsStatus != domain.LyricsFetched || items[0].OutputPath != dst {
			t.Errorf("pass %d: items %+v %v", pass, items, err)
		}
		if got, err := os.ReadFile(ttml); err != nil || string(got) != faultLyrics {
			t.Errorf("ttml: %q %v", got, err)
		}
		got, err := os.ReadFile(lrc)
		if err != nil || (point == "sidecar" && string(got) != "user lyrics") || (point != "sidecar" && !bytes.Contains(got, []byte("line"))) {
			t.Errorf("lrc: %q %v", got, err)
		}
		parts, err := filepath.Glob(filepath.Join(filepath.Dir(dst), "*.part"))
		if err != nil || len(parts) > 0 {
			t.Errorf("leftover parts: %v %v", parts, err)
		}
	}
	wantDownloads, wantLyrics := 0, 0
	switch point {
	case "copy":
		wantDownloads, wantLyrics = 1, 1
	case "sidecar":
		wantDownloads, wantLyrics = 1, 2
	case "rename":
		wantLyrics = 1
	}
	if wrapperCalls.count("wrapper lyrics") != wantLyrics {
		t.Fatalf("unexpected lyrics requests: %v", wrapperCalls.list())
	}
	if hits.count("/media.mp4") != wantDownloads {
		t.Fatalf("unexpected media requests: %v", hits.list())
	}
}

func crashOutput(t *testing.T, ctx context.Context, cfg config.Config, point, path, dst string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOutputCrashProcess$")
	cmd.Env = append(os.Environ(), "AMDL_TEST_OUTPUT_FAULT="+point, "AMDL_TEST_OUTPUT_DB="+path, "AMDL_TEST_OUTPUT_PATH="+dst, "AMDL_TEST_OUTPUT_TEMP="+cfg.Download.TempDir)
	if point == "copy" {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		defer writer.Close()
		cmd.Stdin = reader
		if _, err := writer.Write([]byte("fLaC")); err != nil {
			t.Fatal(err)
		}
	}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != faultExit {
		t.Fatalf("child: %v %s", err, out)
	}
}

func recoverOutput(t *testing.T, ctx context.Context, store *db.Store, d *Downloader, jobID, hookURL string, want int, status domain.JobStatus) {
	t.Helper()
	hub := events.NewHub()
	m := jobs.NewManager(store, hub, d, 1, discardLogger())
	m.SetConfig(func() config.Config { return d.cfg })
	dispatcher := hooks.NewDispatcher(hooks.Config{Enabled: true, Entries: []hooks.Entry{{Name: "finished", Type: "webhook", URL: hookURL, Events: []string{"job_finished"}}}}, m.Event, discardLogger())
	m.SetHooks(dispatcher)
	if n, err := m.RecoverUnfinished(ctx); err != nil || n != want {
		t.Fatalf("recovered %d runs, want %d: %v", n, want, err)
	}
	wake, unsubscribe := hub.Subscribe(jobID)
	m.Start(ctx)
	defer func() {
		unsubscribe()
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.Shutdown(stop); err != nil {
			t.Error(err)
		}
		if err := dispatcher.Shutdown(stop); err != nil {
			t.Error(err)
		}
		if err := d.Wait(stop); err != nil {
			t.Error(err)
		}
	}()
	for {
		j, err := store.GetJob(ctx, jobID)
		if err != nil {
			t.Fatal(err)
		}
		if j.FinishedAt != nil {
			if j.Status != status {
				items, _ := store.ListItems(ctx, jobID)
				t.Fatalf("job %s: %s, items %+v", j.Status, j.Error, items)
			}
			break
		}
		select {
		case <-wake:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
