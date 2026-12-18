package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	amcore "github.com/SyngUp/amcore-hiro-go"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

type fakeMusicVideoCatalog struct {
	fakeDownloaderCatalog
	mv       applemusic.Song
	byID     map[string]applemusic.Song
	coverErr error
}

func (f fakeMusicVideoCatalog) MusicVideo(_ context.Context, _, id string) (applemusic.Song, error) {
	if s, ok := f.byID[id]; ok {
		return s, nil
	}
	return f.mv, nil
}

func (f fakeMusicVideoCatalog) FetchCover(_ context.Context, _ []string, _, _ string) ([]byte, error) {
	if f.coverErr != nil {
		return nil, f.coverErr
	}
	return nil, nil
}

func makeSyntheticClassicM4VForTest(videoSamples, audioSamples [][]byte, videoKey, audioKey amclassic.TrackKey) []byte {
	box := func(typ string, payload []byte) []byte {
		out := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], payload)
		return out
	}
	encryptAudio := func(samples [][]byte, k amclassic.TrackKey) []byte {
		blk, _ := aes.NewCipher(k.Key)
		var out []byte
		for _, s := range samples {
			enc := bytes.Clone(s)
			nblk := (len(enc) / aes.BlockSize) * aes.BlockSize
			if nblk > 0 {
				cipher.NewCBCEncrypter(blk, k.IV).CryptBlocks(enc[:nblk], enc[:nblk])
			}
			out = append(out, enc...)
		}
		return out
	}
	encryptVideo := func(samples [][]byte, k amclassic.TrackKey) []byte {
		blk, _ := aes.NewCipher(k.Key)
		var out []byte
		for _, s := range samples {
			enc := bytes.Clone(s)
			if len(enc) >= 48 {
				cipher.NewCBCEncrypter(blk, k.IV).CryptBlocks(enc[16:48], enc[16:48])
			}
			out = append(out, enc...)
		}
		return out
	}
	videoData := encryptVideo(videoSamples, videoKey)
	audioData := encryptAudio(audioSamples, audioKey)
	mdatPayload := append(bytes.Clone(videoData), audioData...)

	makeTrak := func(handler, encEntry, origCodec string, headerLen int, samples [][]byte, dataOffset int) []byte {
		hdlrP := make([]byte, 16)
		copy(hdlrP[8:12], handler)
		hdlr := box("hdlr", hdlrP)
		sinf := box("sinf", box("frma", []byte(origCodec)))
		stsdP := make([]byte, 8)
		binary.BigEndian.PutUint32(stsdP[4:8], 1)
		stsdP = append(stsdP, box(encEntry, append(make([]byte, headerLen), sinf...))...)
		stsd := box("stsd", stsdP)
		stscP := make([]byte, 20)
		binary.BigEndian.PutUint32(stscP[4:8], 1)
		binary.BigEndian.PutUint32(stscP[8:12], 1)
		binary.BigEndian.PutUint32(stscP[12:16], uint32(len(samples)))
		binary.BigEndian.PutUint32(stscP[16:20], 1)
		stsc := box("stsc", stscP)
		stszP := make([]byte, 12+4*len(samples))
		binary.BigEndian.PutUint32(stszP[8:12], uint32(len(samples)))
		for i, s := range samples {
			binary.BigEndian.PutUint32(stszP[12+4*i:16+4*i], uint32(len(s)))
		}
		stsz := box("stsz", stszP)
		stcoP := make([]byte, 12)
		binary.BigEndian.PutUint32(stcoP[4:8], 1)
		binary.BigEndian.PutUint32(stcoP[8:12], uint32(dataOffset))
		stco := box("stco", stcoP)
		stbl := box("stbl", bytes.Join([][]byte{stsd, stsc, stsz, stco}, nil))
		mdia := box("mdia", bytes.Join([][]byte{hdlr, box("minf", stbl)}, nil))
		return box("trak", mdia)
	}

	ftyp := box("ftyp", []byte("M4V \x00\x00\x00\x00M4V mp42isom"))
	buildMoov := func(mdatDataStart int) []byte {
		vTrak := makeTrak("vide", "drmi", "avc1", 78, videoSamples, mdatDataStart)
		aTrak := makeTrak("soun", "drms", "mp4a", 28, audioSamples, mdatDataStart+len(videoData))
		return box("moov", bytes.Join([][]byte{vTrak, aTrak}, nil))
	}
	probeMoov := buildMoov(0)
	moov := buildMoov(len(ftyp) + len(probeMoov) + 8)
	mdat := box("mdat", mdatPayload)
	return bytes.Join([][]byte{ftyp, moov, mdat}, nil)
}

func TestMusicVideoValidateAndPathFormat(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.LosslessFormat = config.LosslessFormatFLAC
	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeDownloaderCatalog{},
		wrapper: fakeDownloaderWrapper{status: readyWrapper},
	})

	res, err := d.ValidateRequest(t.Context(), "https://music.apple.com/cn/music-video/example/1558533900")
	if err != nil {
		t.Fatalf("ValidateRequest(music-video): %v", err)
	}
	if res.Type != string(applemusic.TypeVideo) || res.Storefront != "cn" || res.ID != "1558533900" {
		t.Fatalf("ValidateRequest = %+v", res)
	}

	song := applemusic.Song{ID: "1558533900", Name: "Never Gonna Give You Up", ArtistName: "Rick Astley"}
	got := outputPath(cfg, song, applemusic.TypeVideo, 1, "", "", "h264", "1080p")
	want := filepath.Join(cfg.Download.DownloadsDir, "music-videos", "Rick Astley", "Never Gonna Give You Up.m4v")
	if got != want {
		t.Fatalf("music-video outputPath = %q, want %q", got, want)
	}
}

func TestProcessMusicVideoSimulate(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Simulate.Enabled = true
	cfg.Simulate.MinSpeedKBps = 1_000_000
	cfg.Simulate.MaxSpeedKBps = 2_000_000
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()

	mv := applemusic.Song{
		ID:               "1558533900",
		Name:             "Never Gonna Give You Up",
		ArtistName:       "Rick Astley",
		DurationInMillis: 213000,
	}
	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
	})
	reporter := &recordingReporter{}
	job := domain.Job{
		ID:           "job-mv-sim",
		Input:        "https://music.apple.com/us/music-video/never-gonna-give-you-up/1558533900",
		CanonicalKey: "music-video:us:1558533900",
	}
	if err := d.ProcessJob(t.Context(), job, reporter); err != nil {
		t.Fatalf("ProcessJob(simulate music-video): %v", err)
	}
	if len(reporter.items) == 0 {
		t.Fatalf("expected recorded item snapshots")
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemCompleted || final.Kind != string(applemusic.TypeVideo) {
		t.Fatalf("final item = %+v, want completed music-video", final)
	}
	if !strings.HasSuffix(final.OutputPath, ".m4v") {
		t.Fatalf("OutputPath = %q, want .m4v suffix", final.OutputPath)
	}
}

func TestProcessMusicVideoDownloadsDecryptsTagsAndSkipsExisting(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x11}, 16), IV: bytes.Repeat([]byte{0x22}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x33}, 16), IV: bytes.Repeat([]byte{0x44}, 16)}
	videoPlain := bytes.Repeat([]byte("AMDL-VIDEO-DATA!"), 4)
	audioPlain := bytes.Repeat([]byte("AMDL-AUDIO-DATA!"), 4)
	rawBytes := makeSyntheticClassicM4VForTest([][]byte{videoPlain}, [][]byte{audioPlain}, videoKey, audioKey)
	sum := md5.Sum(rawBytes)
	md5Hex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mv-1080p.m4v" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv-1080p.m4v", time.Time{}, bytes.NewReader(rawBytes))
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.CheckIntegrity = true
	cfg.Download.EmbedCover = false

	mv := applemusic.Song{
		ID:               "1558533900",
		Name:             "Never Gonna Give You Up",
		ArtistName:       "Rick Astley",
		AlbumName:        "Whenever You Need Somebody",
		GenreNames:       []string{"Pop"},
		ReleaseDate:      "1987-07-27",
		DurationInMillis: 1000,
	}
	disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Title:     mv.Name,
		AccountID: "cn-1",
		Assets: []amclassic.ClassicAsset{
			{
				Flavor:        "720p",
				URL:           srv.URL + "/mv-720p.m4v",
				FileSize:      int64(len(rawBytes)),
				FileExtension: "m4v",
				Kind:          "music-video",
				Sinfs:         []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
			},
			{
				Flavor:        "1080p",
				URL:           srv.URL + "/mv-1080p.m4v",
				FileSize:      int64(len(rawBytes)),
				FileExtension: "m4v",
				Kind:          "music-video",
				MD5:           md5Hex,
				Sinfs:         []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}, {ID: 2, Sinf2: []byte{2}}},
			},
		},
		DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
			return map[string]amclassic.TrackKey{
				"video": videoKey,
				"audio": audioKey,
			}, nil
		},
	})

	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		wrapper: fakeDownloaderWrapper{
			status:          readyWrapper,
			classicDispatch: disp,
		},
		http: srv.Client(),
	})

	reporter := &recordingReporter{}
	job := domain.Job{
		ID:           "job-mv-1",
		Input:        "https://music.apple.com/cn/music-video/never-gonna-give-you-up/1558533900",
		CanonicalKey: "music-video:cn:1558533900",
	}
	if err := d.ProcessJob(t.Context(), job, reporter); err != nil {
		t.Fatalf("ProcessJob(music-video): %v", err)
	}
	if len(reporter.items) == 0 {
		t.Fatalf("expected recorded items")
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemCompleted {
		t.Fatalf("final item = %+v, want completed", final)
	}
	outPath := final.OutputPath
	if !strings.HasSuffix(outPath, ".m4v") {
		t.Fatalf("OutputPath = %q, want .m4v", outPath)
	}
	if final.Codec != "h264" {
		t.Fatalf("Codec = %q, want h264", final.Codec)
	}
	var progressEvents int
	for _, ev := range reporter.events {
		if ev.Type == domain.EventItemProgress {
			progressEvents++
		}
	}
	if progressEvents == 0 {
		t.Fatalf("expected item_progress SSE events during MV download, got 0")
	}
	outBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output file: %v", err)
	}
	if !bytes.Contains(outBytes, videoPlain) || !bytes.Contains(outBytes, audioPlain) {
		t.Fatalf("decrypted output does not contain expected video/audio plaintext payloads")
	}
	tags, err := ammp4.ReadTags(bytes.NewReader(outBytes), int64(len(outBytes)))
	if err != nil {
		t.Fatalf("ReadTags(%q): %v", outPath, err)
	}
	if tags.Title != mv.Name || tags.Artist != mv.ArtistName {
		t.Fatalf("written tags = %+v, want title=%q artist=%q", tags, mv.Name, mv.ArtistName)
	}
	if tags.MediaType != ammp4.MediaTypeMusicVideo {
		t.Fatalf("written tags.MediaType = %d, want %d (MediaTypeMusicVideo)", tags.MediaType, ammp4.MediaTypeMusicVideo)
	}
	if final.Kind != string(applemusic.TypeVideo) {
		t.Fatalf("final.Kind = %q, want %q", final.Kind, applemusic.TypeVideo)
	}

	// Second run with overwrite_existing=false keeps the file and skips.
	reporter2 := &recordingReporter{}
	job2 := job
	job2.ID = "job-mv-2"
	if err := d.ProcessJob(t.Context(), job2, reporter2); err != nil {
		t.Fatalf("second ProcessJob(music-video): %v", err)
	}
	if len(reporter2.items) == 0 || reporter2.items[len(reporter2.items)-1].Status != domain.ItemSkipped {
		t.Fatalf("second run items = %+v, want skipped", reporter2.items)
	}
	if got := reporter2.items[len(reporter2.items)-1].Codec; got != "h264" {
		t.Fatalf("adopted music video codec = %q, want h264", got)
	}
}

func TestMusicVideoCodecTemplateHonorsOverwriteFalse(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x11}, 16), IV: bytes.Repeat([]byte{0x22}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x33}, 16), IV: bytes.Repeat([]byte{0x44}, 16)}
	rawBytes := makeSyntheticClassicM4VForTest(
		[][]byte{bytes.Repeat([]byte("V123456789012345"), 4)},
		[][]byte{bytes.Repeat([]byte("A123456789012345"), 4)},
		videoKey, audioKey,
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv.m4v", time.Time{}, bytes.NewReader(rawBytes))
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.OverwriteExisting = false
	cfg.Download.EmbedCover = false
	cfg.Download.MusicVideoPathFormat = "music-videos/{ArtistName}/{SongName} [{Codec}]"

	mv := applemusic.Song{ID: "1558533900", Kind: applemusic.TypeVideo, Name: "Hero", ArtistName: "Artist"}
	existingPath := filepath.Join(cfg.Download.DownloadsDir, "music-videos", "Artist", "Hero [H264].m4v")
	if err := os.MkdirAll(filepath.Dir(existingPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := []byte("DO-NOT-OVERWRITE-EXISTING-M4V")
	if err := os.WriteFile(existingPath, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}

	disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Title: mv.Name,
		Assets: []amclassic.ClassicAsset{{
			Flavor: "1080p", URL: srv.URL + "/mv.m4v", FileSize: int64(len(rawBytes)),
			FileExtension: "m4v", Kind: "music-video",
			Sinfs: []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
		}},
		DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
			return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
		},
	})

	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
		http:    srv.Client(),
	})

	reporter := &recordingReporter{}
	job := domain.Job{
		ID:           "job-mv-codec-tpl",
		Input:        "https://music.apple.com/us/music-video/hero/1558533900",
		CanonicalKey: "music-video:us:1558533900",
	}
	if err := d.ProcessJob(t.Context(), job, reporter); err != nil {
		t.Fatalf("ProcessJob: %v", err)
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemSkipped {
		t.Fatalf("final status = %q, want skipped_existing", final.Status)
	}
	gotBytes, err := os.ReadFile(existingPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, sentinel) {
		t.Fatalf("existing file was overwritten! got %d bytes instead of sentinel", len(gotBytes))
	}
}

func TestMusicVideoSameNameDifferentIDDisambiguatesSequentialAndConcurrent(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x11}, 16), IV: bytes.Repeat([]byte{0x22}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x33}, 16), IV: bytes.Repeat([]byte{0x44}, 16)}
	rawBytes := makeSyntheticClassicM4VForTest(
		[][]byte{bytes.Repeat([]byte("V-COLLIDE-PAYLOAD"), 4)},
		[][]byte{bytes.Repeat([]byte("A-COLLIDE-PAYLOAD"), 4)},
		videoKey, audioKey,
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv.m4v", time.Time{}, bytes.NewReader(rawBytes))
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.OverwriteExisting = false
	cfg.Download.EmbedCover = false

	store, err := db.OpenWith(filepath.Join(t.TempDir(), "amdl.db"), db.Options{DownloadsDir: cfg.Download.DownloadsDir})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mv1 := applemusic.Song{ID: "1558533900", Kind: applemusic.TypeVideo, Name: "Same Name", ArtistName: "Same Artist"}
	mv2 := applemusic.Song{ID: "1558533901", Kind: applemusic.TypeVideo, Name: "Same Name", ArtistName: "Same Artist"}
	mv3 := applemusic.Song{ID: "1558533902", Kind: applemusic.TypeVideo, Name: "Concurrent Name", ArtistName: "Same Artist"}
	mv4 := applemusic.Song{ID: "1558533903", Kind: applemusic.TypeVideo, Name: "Concurrent Name", ArtistName: "Same Artist"}

	disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Assets: []amclassic.ClassicAsset{{
			Flavor: "1080p", URL: srv.URL + "/mv.m4v", FileSize: int64(len(rawBytes)),
			FileExtension: "m4v", Kind: "music-video",
			Sinfs: []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
		}},
		DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
			return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
		},
	})

	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{byID: map[string]applemusic.Song{mv1.ID: mv1, mv2.ID: mv2, mv3.ID: mv3, mv4.ID: mv4}},
		wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
		http:    srv.Client(),
	})
	d.SetFilePathOwnerChecker(store)

	// Sequential: mv2 collides with on-disk cnID of mv1 -> gets [1558533901] suffix.
	rep1, rep2 := &recordingReporter{}, &recordingReporter{}
	if err := d.ProcessJob(t.Context(), domain.Job{ID: "j1", Input: "https://music.apple.com/us/music-video/x/" + mv1.ID, CanonicalKey: "music-video:us:" + mv1.ID}, rep1); err != nil {
		t.Fatalf("mv1: %v", err)
	}
	if err := d.ProcessJob(t.Context(), domain.Job{ID: "j2", Input: "https://music.apple.com/us/music-video/x/" + mv2.ID, CanonicalKey: "music-video:us:" + mv2.ID}, rep2); err != nil {
		t.Fatalf("mv2: %v", err)
	}
	p1 := rep1.items[len(rep1.items)-1].OutputPath
	p2 := rep2.items[len(rep2.items)-1].OutputPath
	if rep1.items[len(rep1.items)-1].Status != domain.ItemCompleted || rep2.items[len(rep2.items)-1].Status != domain.ItemCompleted {
		t.Fatalf("expected both sequential MVs completed: %+v vs %+v", rep1.items[len(rep1.items)-1], rep2.items[len(rep2.items)-1])
	}
	if p1 == p2 || !strings.Contains(p2, "["+mv2.ID+"]") {
		t.Fatalf("expected disambiguated paths, got p1=%q p2=%q", p1, p2)
	}

	// Concurrent under -race: mv3 & mv4 race on identical artist/title.
	rep3, rep4 := &recordingReporter{}, &recordingReporter{}
	var wg sync.WaitGroup
	var err3, err4 error
	wg.Add(2)
	go func() {
		defer wg.Done()
		err3 = d.ProcessJob(t.Context(), domain.Job{ID: "j3", Input: "https://music.apple.com/us/music-video/x/" + mv3.ID, CanonicalKey: "music-video:us:" + mv3.ID}, rep3)
	}()
	go func() {
		defer wg.Done()
		err4 = d.ProcessJob(t.Context(), domain.Job{ID: "j4", Input: "https://music.apple.com/us/music-video/x/" + mv4.ID, CanonicalKey: "music-video:us:" + mv4.ID}, rep4)
	}()
	wg.Wait()
	if err3 != nil || err4 != nil {
		t.Fatalf("concurrent MVs failed: err3=%v err4=%v", err3, err4)
	}
	p3 := rep3.items[len(rep3.items)-1].OutputPath
	p4 := rep4.items[len(rep4.items)-1].OutputPath
	if p3 == p4 {
		t.Fatalf("concurrent distinct MVs collided on same path %q", p3)
	}
}

func TestMusicVideoRespectsGlobalDownloadLimit(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x11}, 16), IV: bytes.Repeat([]byte{0x22}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x33}, 16), IV: bytes.Repeat([]byte{0x44}, 16)}
	rawBytes := makeSyntheticClassicM4VForTest(
		[][]byte{bytes.Repeat([]byte("V-LIMIT-PAYLOAD!"), 4)},
		[][]byte{bytes.Repeat([]byte("A-LIMIT-PAYLOAD!"), 4)},
		videoKey, audioKey,
	)

	var fetchStarted atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchStarted.Store(true)
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv.m4v", time.Time{}, bytes.NewReader(rawBytes))
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.MaxParallelDownloads = 1
	cfg.Download.EmbedCover = false

	mv := applemusic.Song{ID: "1558533910", Kind: applemusic.TypeVideo, Name: "Bounded", ArtistName: "Artist"}
	disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Assets: []amclassic.ClassicAsset{{
			Flavor: "1080p", URL: srv.URL + "/mv.m4v", FileSize: int64(len(rawBytes)),
			FileExtension: "m4v", Kind: "music-video",
			Sinfs: []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
		}},
		DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
			return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
		},
	})

	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
		http:    srv.Client(),
	})

	// Hold the single global download permit.
	release, err := d.downloadLimit.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	doneCh := make(chan error, 1)
	reporter := &recordingReporter{}
	go func() {
		doneCh <- d.ProcessJob(t.Context(), domain.Job{
			ID:           "job-mv-limit",
			Input:        "https://music.apple.com/us/music-video/bounded/1558533910",
			CanonicalKey: "music-video:us:1558533910",
		}, reporter)
	}()

	time.Sleep(80 * time.Millisecond)
	if fetchStarted.Load() {
		release()
		t.Fatalf("MV download bypassed downloadLimit semaphore!")
	}
	release()
	if err := <-doneCh; err != nil {
		t.Fatalf("ProcessJob after releasing permit: %v", err)
	}
}

func TestMusicVideoFallbackOnHTTP404AndMD5Mismatch(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x11}, 16), IV: bytes.Repeat([]byte{0x22}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x33}, 16), IV: bytes.Repeat([]byte{0x44}, 16)}
	rawBytes := makeSyntheticClassicM4VForTest(
		[][]byte{bytes.Repeat([]byte("V-FALLBACK-DATA!"), 4)},
		[][]byte{bytes.Repeat([]byte("A-FALLBACK-DATA!"), 4)},
		videoKey, audioKey,
	)
	goodSum := md5.Sum(rawBytes)
	goodMD5 := hex.EncodeToString(goodSum[:])

	for _, tc := range []struct {
		name    string
		bad1080 bool
		badMD5  bool
	}{
		{name: "http_404_on_1080p_falls_back_to_720p", bad1080: true},
		{name: "md5_mismatch_on_1080p_falls_back_to_720p", badMD5: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/mv-1080p.m4v" && tc.bad1080 {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "video/mp4")
				http.ServeContent(w, r, "mv.m4v", time.Time{}, bytes.NewReader(rawBytes))
			}))
			defer srv.Close()

			cfg := config.Default()
			cfg.Download.DownloadsDir = t.TempDir()
			cfg.Download.TempDir = t.TempDir()
			cfg.Download.MaxAttempts = 1
			cfg.Download.CheckIntegrity = true
			cfg.Download.EmbedCover = false

			md51080 := goodMD5
			if tc.badMD5 {
				md51080 = "00000000000000000000000000000000"
			}
			mv := applemusic.Song{ID: "1558533920", Kind: applemusic.TypeVideo, Name: "Fallback", ArtistName: "Artist"}
			disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
				Assets: []amclassic.ClassicAsset{
					{
						Flavor: "1080p", URL: srv.URL + "/mv-1080p.m4v", FileSize: int64(len(rawBytes)),
						FileExtension: "m4v", Kind: "music-video", MD5: md51080,
						Sinfs: []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
					},
					{
						Flavor: "720p", URL: srv.URL + "/mv-720p.m4v", FileSize: int64(len(rawBytes)),
						FileExtension: "m4v", Kind: "music-video", MD5: goodMD5,
						Sinfs: []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
					},
				},
				DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
					return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
				},
			})

			d := newTestDownloader(&Downloader{
				cfg:     cfg,
				catalog: fakeMusicVideoCatalog{mv: mv},
				wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
				http:    srv.Client(),
			})
			reporter := &recordingReporter{}
			if err := d.ProcessJob(t.Context(), domain.Job{
				ID:           "job-" + tc.name,
				Input:        "https://music.apple.com/us/music-video/fallback/1558533920",
				CanonicalKey: "music-video:us:1558533920",
			}, reporter); err != nil {
				t.Fatalf("ProcessJob(%s): %v", tc.name, err)
			}
			final := reporter.items[len(reporter.items)-1]
			if final.Status != domain.ItemCompleted {
				t.Fatalf("final status = %q, want completed", final.Status)
			}
			if final.CodecFallback == nil || !final.CodecFallback.IsDowngrade {
				t.Fatalf("final CodecFallback = %+v, want IsDowngrade=true", final.CodecFallback)
			}
			roundTripped := domain.ParseCodecFallback(final.CodecFallback.MarshalColumn())
			if roundTripped == nil || !roundTripped.IsDowngrade {
				t.Fatalf("persisted CodecFallback round-trip = %+v, want IsDowngrade=true", roundTripped)
			}
			var sawFallback bool
			for _, ev := range reporter.events {
				if ev.Type == domain.EventCodecFallback {
					sawFallback = true
					if !strings.Contains(string(ev.Payload), `"is_downgrade":true`) {
						t.Fatalf("EventCodecFallback payload = %s, want is_downgrade:true", string(ev.Payload))
					}
				}
			}
			if !sawFallback {
				t.Fatalf("expected EventCodecFallback on 1080p -> 720p fallback")
			}
		})
	}
}

func TestMusicVideoRestartRecoveryPreservesCompletedItem(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()

	mv := applemusic.Song{ID: "1558533930", Kind: applemusic.TypeVideo, Name: "Recovered", ArtistName: "Artist"}
	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		// classicDispatch intentionally nil: if recovery tries to re-run, it will fail!
		wrapper: fakeDownloaderWrapper{status: readyWrapper},
	})

	reporter := &recordingReporter{
		existing: []domain.JobItem{{
			ID:         "item-prev",
			JobID:      "job-mv-recover",
			AdamID:     mv.ID,
			Kind:       string(applemusic.TypeVideo),
			Index:      1,
			Title:      mv.Name,
			Status:     domain.ItemCompleted,
			OutputPath: filepath.Join(cfg.Download.DownloadsDir, "music-videos", "Artist", "Recovered.m4v"),
		}},
	}
	if err := d.ProcessJob(t.Context(), domain.Job{
		ID:           "job-mv-recover",
		Input:        "https://music.apple.com/us/music-video/recovered/1558533930",
		CanonicalKey: "music-video:us:1558533930",
	}, reporter); err != nil {
		t.Fatalf("ProcessJob(restart recovery): %v", err)
	}
	for _, item := range reporter.items {
		if item.Status != domain.ItemCompleted {
			t.Fatalf("recovery mutated item to %q, want preserved ItemCompleted", item.Status)
		}
	}
	if len(reporter.added) != 0 {
		t.Fatalf("recovery created %d duplicate items, want 0", len(reporter.added))
	}
}

func TestMusicVideoProgressBoundedDispatchSyncAndCoverErrorEvent(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x11}, 16), IV: bytes.Repeat([]byte{0x22}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x33}, 16), IV: bytes.Repeat([]byte{0x44}, 16)}
	// Build 1000 video samples to verify progressGate coalesces decrypt events.
	videoSamples := make([][]byte, 1000)
	for i := range videoSamples {
		videoSamples[i] = bytes.Repeat([]byte{byte(i)}, 64)
	}
	rawBytes := makeSyntheticClassicM4VForTest(videoSamples, [][]byte{bytes.Repeat([]byte("A"), 64)}, videoKey, audioKey)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv.m4v", time.Time{}, bytes.NewReader(rawBytes))
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.ProgressEventIntervalMS = 0
	cfg.Download.MaxAttempts = 1
	cfg.Download.EmbedCover = true

	// Catalog returns minimal metadata (only ID), dispatch enriches Title/Artist/Artwork.
	mv := applemusic.Song{ID: "1558533940", Kind: applemusic.TypeVideo, Name: "1558533940"}
	disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Title: "Dispatch Enriched Title",
		Assets: []amclassic.ClassicAsset{{
			Flavor: "1080p", URL: srv.URL + "/mv.m4v", FileSize: int64(len(rawBytes)),
			FileExtension: "m4v", Kind: "music-video",
			ArtworkURL: "https://example.invalid/cover.jpg",
			Metadata:   map[string]any{"artistName": "Dispatch Artist", "playlistName": "Dispatch Album"},
			Sinfs:      []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
		}},
		DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
			return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
		},
	})

	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv, coverErr: errors.New("cdn cover 503")},
		wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
		http:    srv.Client(),
	})

	reporter := &jobCapturingReporter{recordingReporter: &recordingReporter{}}
	if err := d.ProcessJob(t.Context(), domain.Job{
		ID:           "job-mv-bounded",
		Input:        "https://music.apple.com/us/music-video/x/1558533940",
		CanonicalKey: "music-video:us:1558533940",
	}, reporter); err != nil {
		t.Fatalf("ProcessJob: %v", err)
	}

	var progressEvents, coverFailEvents int
	for _, ev := range reporter.events {
		switch ev.Type {
		case domain.EventItemProgress:
			progressEvents++
		case domain.EventStandaloneCoverFailed:
			coverFailEvents++
		}
	}
	if progressEvents > 250 {
		t.Fatalf("progress events = %d for 1000 samples (expected bounded whole-percent gate <= 250)", progressEvents)
	}
	if coverFailEvents == 0 {
		t.Fatalf("expected EventStandaloneCoverFailed when embedded cover fetch failed")
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Title != "Dispatch Enriched Title" || final.Artist != "Dispatch Artist" {
		t.Fatalf("expected dispatch metadata synced to item, got title=%q artist=%q", final.Title, final.Artist)
	}
	if reporter.lastJob.Title != "Dispatch Enriched Title" || reporter.lastJob.ArtistName != "Dispatch Artist" {
		t.Fatalf("expected dispatch metadata synced to job, got title=%q artist=%q", reporter.lastJob.Title, reporter.lastJob.ArtistName)
	}
}

type jobCapturingReporter struct {
	*recordingReporter
	lastJob domain.Job
}

func (r *jobCapturingReporter) SetJob(ctx context.Context, job *domain.Job) error {
	r.lastJob = *job
	return r.recordingReporter.SetJob(ctx, job)
}

func TestEmbeddedMusicVideoInAlbumDownloadsThroughUnifiedPipeline(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x11}, 16), IV: bytes.Repeat([]byte{0x22}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x33}, 16), IV: bytes.Repeat([]byte{0x44}, 16)}
	rawBytes := makeSyntheticClassicM4VForTest(
		[][]byte{bytes.Repeat([]byte("V-EMBEDDED-ALBUM"), 4)},
		[][]byte{bytes.Repeat([]byte("A-EMBEDDED-ALBUM"), 4)},
		videoKey, audioKey,
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv.m4v", time.Time{}, bytes.NewReader(rawBytes))
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.EmbedCover = false

	album := applemusic.Collection{
		ID:     "alb-mixed",
		Type:   applemusic.TypeAlbum,
		Name:   "Mixed Release",
		Artist: "Band",
		Tracks: []applemusic.Song{{
			ID: "mv-embedded-1", Kind: applemusic.TypeVideo,
			Name: "Bonus Video", ArtistName: "Band", AlbumName: "Mixed Release", AlbumArtist: "Band",
			DiscNumber: 1, TrackNumber: 1, TrackCount: 1, DiscCount: 1,
		}},
	}
	disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Assets: []amclassic.ClassicAsset{{
			Flavor: "1080p", URL: srv.URL + "/mv.m4v", FileSize: int64(len(rawBytes)),
			FileExtension: "m4v", Kind: "music-video",
			Sinfs: []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
		}},
		DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
			return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
		},
	})

	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeDownloaderCatalog{album: album},
		wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
		http:    srv.Client(),
	})

	reporter := &recordingReporter{}
	if err := d.ProcessJob(t.Context(), domain.Job{
		ID:           "job-mixed-alb",
		Input:        "https://music.apple.com/cn/album/mixed-release/alb-mixed",
		CanonicalKey: "album:cn:alb-mixed",
	}, reporter); err != nil {
		t.Fatalf("ProcessJob(album with embedded MV): %v", err)
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemCompleted || final.Kind != string(applemusic.TypeVideo) {
		t.Fatalf("embedded MV item = %+v, want completed music-video", final)
	}
	if !strings.HasSuffix(final.OutputPath, ".m4v") {
		t.Fatalf("embedded MV OutputPath = %q, want .m4v inside album directory", final.OutputPath)
	}
	outBytes, err := os.ReadFile(final.OutputPath)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := ammp4.ReadTags(bytes.NewReader(outBytes), int64(len(outBytes)))
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if tags.MediaType != ammp4.MediaTypeMusicVideo {
		t.Fatalf("embedded MV stik = %d, want %d", tags.MediaType, ammp4.MediaTypeMusicVideo)
	}
}

func TestEnrichMusicVideoFromAssetPreservesCatalogFields(t *testing.T) {
	t.Parallel()
	asset := amclassic.ClassicAsset{
		ArtworkURL: "https://is1-ssl.mzstatic.com/dispatch.jpg",
		Metadata: map[string]any{
			"itemName":     "Dispatch Title",
			"artistName":   "Dispatch Artist",
			"playlistName": "Dispatch Album",
			"genre":        "J-Pop",
			"releaseDate":  "2022-05-12",
			"duration":     275000,
		},
	}
	base := applemusic.Song{ID: "1800448689", Name: "Catalog Title", ArtistName: ""}
	got := enrichMusicVideoFromAsset(base, "Fallback Title", asset)
	if got.Name != "Catalog Title" || got.ArtistName != "Dispatch Artist" || got.AlbumName != "Dispatch Album" ||
		got.PrimaryGenre != "J-Pop" || got.ReleaseDate != "2022-05-12" || got.DurationInMillis != 275000 ||
		got.ArtworkURL != "https://is1-ssl.mzstatic.com/dispatch.jpg" {
		t.Fatalf("enrichMusicVideoFromAsset = %+v", got)
	}
}

func makeClearSyntheticM4VForTest(videoCodec string, width, height uint16, audioSampleRate uint16, payload []byte) []byte {
	box := func(typ string, p []byte) []byte {
		out := make([]byte, 8+len(p))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], p)
		return out
	}
	vEntry := make([]byte, 78)
	binary.BigEndian.PutUint16(vEntry[24:26], width)
	binary.BigEndian.PutUint16(vEntry[26:28], height)
	vStsdP := make([]byte, 8)
	binary.BigEndian.PutUint32(vStsdP[4:8], 1)
	vStsdP = append(vStsdP, box(videoCodec, vEntry)...)
	vHdlrP := make([]byte, 16)
	copy(vHdlrP[8:12], "vide")
	vTrak := box("trak", box("mdia", bytes.Join([][]byte{
		box("hdlr", vHdlrP),
		box("minf", box("stbl", box("stsd", vStsdP))),
	}, nil)))

	aEntry := make([]byte, 28)
	binary.BigEndian.PutUint16(aEntry[16:18], 2)
	binary.BigEndian.PutUint16(aEntry[18:20], 16)
	binary.BigEndian.PutUint16(aEntry[24:26], audioSampleRate)
	aStsdP := make([]byte, 8)
	binary.BigEndian.PutUint32(aStsdP[4:8], 1)
	aStsdP = append(aStsdP, box("mp4a", aEntry)...)
	aHdlrP := make([]byte, 16)
	copy(aHdlrP[8:12], "soun")
	aTrak := box("trak", box("mdia", bytes.Join([][]byte{
		box("hdlr", aHdlrP),
		box("minf", box("stbl", box("stsd", aStsdP))),
	}, nil)))

	ftyp := box("ftyp", []byte("M4V \x00\x00\x00\x00M4V mp42isom"))
	moov := box("moov", bytes.Join([][]byte{vTrak, aTrak}, nil))
	mdat := box("mdat", payload)
	return bytes.Join([][]byte{ftyp, moov, mdat}, nil)
}

func TestMusicVideoReclaimAdoptedDoesNotRetryOrOverwrite(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x11}, 16), IV: bytes.Repeat([]byte{0x22}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x33}, 16), IV: bytes.Repeat([]byte{0x44}, 16)}
	rawBytes := makeSyntheticClassicM4VForTest(
		[][]byte{bytes.Repeat([]byte("NEW-VIDEO-DATA!!"), 8)},
		[][]byte{bytes.Repeat([]byte("NEW-AUDIO-DATA!!"), 8)},
		videoKey, audioKey,
	)
	// Strip the video sample entry's sinf box so pre-decrypt ProbeVideoInfo
	// sees "drmi" -> placeholder "m4v", forcing DecryptMP4Stream ("avc1" ->
	// "h264") to exercise reclaimVideoOutput inside retryValue(MaxAttempts=3).
	rawBytes = bytes.Replace(rawBytes, []byte("sinf"), []byte("free"), 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv.m4v", time.Time{}, bytes.NewReader(rawBytes))
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.OverwriteExisting = false
	cfg.Download.MaxAttempts = 3
	cfg.Download.EmbedCover = false
	cfg.Download.MusicVideoPathFormat = "music-videos/{ArtistName}/{SongName} [{Codec}]"

	existingPath := filepath.Join(cfg.Download.DownloadsDir, "music-videos", "Artist", "Reclaim [H264].m4v")
	if err := os.MkdirAll(filepath.Dir(existingPath), 0o755); err != nil {
		t.Fatal(err)
	}
	existingBytes := makeClearSyntheticM4VForTest("avc1", 1280, 720, 48000, bytes.Repeat([]byte("KEEP-ME"), 64))
	if err := os.WriteFile(existingPath, existingBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	var deriveCalls atomic.Int32
	mv := applemusic.Song{ID: "1558533950", Kind: applemusic.TypeVideo, Name: "Reclaim", ArtistName: "Artist"}
	disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Assets: []amclassic.ClassicAsset{{
			Flavor: "1080p", URL: srv.URL + "/mv.m4v", FileSize: int64(len(rawBytes)),
			FileExtension: "m4v", Kind: "music-video",
			Sinfs: []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
		}},
		DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
			deriveCalls.Add(1)
			return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
		},
	})

	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
		http:    srv.Client(),
	})

	reporter := &recordingReporter{}
	if err := d.ProcessJob(t.Context(), domain.Job{
		ID:           "job-mv-reclaim",
		Input:        "https://music.apple.com/us/music-video/reclaim/1558533950",
		CanonicalKey: "music-video:us:1558533950",
	}, reporter); err != nil {
		t.Fatalf("ProcessJob: %v", err)
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemSkipped {
		t.Fatalf("final status = %q, want skipped_existing", final.Status)
	}
	decryptStarts := 0
	for _, it := range reporter.items {
		if it.Status == domain.ItemDecrypting {
			decryptStarts++
		}
	}
	if decryptStarts != 1 {
		t.Fatalf("decrypt stage entries = %d, want 1 (reclaim adoption must happen once and not retry)", decryptStarts)
	}
	if deriveCalls.Load() != 1 {
		t.Fatalf("derive attempts = %d, want 1", deriveCalls.Load())
	}
	after, err := os.ReadFile(existingPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, existingBytes) {
		t.Fatalf("existing file was overwritten (%d bytes -> %d bytes)", len(existingBytes), len(after))
	}
}

func TestMusicVideoCodecInDirectorySegmentReusesExisting(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x11}, 16), IV: bytes.Repeat([]byte{0x22}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x33}, 16), IV: bytes.Repeat([]byte{0x44}, 16)}
	rawBytes := makeSyntheticClassicM4VForTest(
		[][]byte{bytes.Repeat([]byte("V-DIR-CODEC-TEST"), 4)},
		[][]byte{bytes.Repeat([]byte("A-DIR-CODEC-TEST"), 4)},
		videoKey, audioKey,
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv.m4v", time.Time{}, bytes.NewReader(rawBytes))
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.OverwriteExisting = false
	cfg.Download.EmbedCover = false
	cfg.Download.MusicVideoPathFormat = "music-videos/{Codec}/{SongName}"

	existingPath := filepath.Join(cfg.Download.DownloadsDir, "music-videos", "H264", "Hero.m4v")
	if err := os.MkdirAll(filepath.Dir(existingPath), 0o755); err != nil {
		t.Fatal(err)
	}
	existingBytes := makeClearSyntheticM4VForTest("avc1", 1280, 720, 48000, bytes.Repeat([]byte("EXISTING-DIR"), 32))
	if err := os.WriteFile(existingPath, existingBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	mv := applemusic.Song{ID: "1558533960", Kind: applemusic.TypeVideo, Name: "Hero", ArtistName: "YOASOBI"}
	disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Assets: []amclassic.ClassicAsset{{
			Flavor: "1080p", URL: srv.URL + "/mv.m4v", FileSize: int64(len(rawBytes)),
			FileExtension: "m4v", Kind: "music-video",
			Sinfs: []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
		}},
		DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
			return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
		},
	})

	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
		http:    srv.Client(),
	})
	reporter := &recordingReporter{}
	if err := d.ProcessJob(t.Context(), domain.Job{
		ID:           "job-mv-dir-codec",
		Input:        "https://music.apple.com/us/music-video/hero/1558533960",
		CanonicalKey: "music-video:us:1558533960",
	}, reporter); err != nil {
		t.Fatalf("ProcessJob: %v", err)
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemSkipped || final.OutputPath != existingPath {
		t.Fatalf("final item = %+v, want skipped_existing at %q", final, existingPath)
	}
	for _, it := range reporter.items {
		if it.Status == domain.ItemDecrypting {
			t.Fatalf("expected pre-decrypt probe to adopt existing directory-{Codec} file before decrypt stage")
		}
	}
	after, err := os.ReadFile(existingPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, existingBytes) {
		t.Fatalf("existing directory-{Codec} file was modified")
	}
	if _, err := os.Stat(filepath.Join(cfg.Download.DownloadsDir, "music-videos", "M4V", "Hero.m4v")); !os.IsNotExist(err) {
		t.Fatalf("unexpected fallback M4V/Hero.m4v created")
	}
}

func TestAdoptExistingMusicVideoOverwritesCandidateMetadata(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outPath := filepath.Join(dir, "Hero.m4v")
	fileBytes := makeClearSyntheticM4VForTest("avc1", 1280, 720, 48000, bytes.Repeat([]byte("720P"), 128))
	if err := os.WriteFile(outPath, fileBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.DownloadsDir = dir
	cfg.Download.TempDir = t.TempDir()
	d := newTestDownloader(&Downloader{cfg: cfg, catalog: fakeDownloaderCatalog{}, wrapper: fakeDownloaderWrapper{status: readyWrapper}})
	reporter := &recordingReporter{}
	run := &trackRun{
		d:        d,
		reporter: reporter,
		media:    d.backend(),
		job:      domain.Job{ID: "job-adopt-mv"},
		song:     applemusic.Song{ID: "1558533970", Kind: applemusic.TypeVideo, Name: "Hero"},
		quality:  "1080p",
		item: domain.JobItem{
			ID:       "item-adopt-mv",
			JobID:    "job-adopt-mv",
			AdamID:   "1558533970",
			Kind:     string(applemusic.TypeVideo),
			Codec:    "m4v",
			BitDepth: 24,
			Bitrate:  3456789,
		},
	}

	run.adoptExisting(t.Context(), outPath, int64(len(fileBytes)))

	if run.item.Codec != "h264" {
		t.Fatalf("adopted Codec = %q, want h264", run.item.Codec)
	}
	if run.quality != "720p" {
		t.Fatalf("adopted quality = %q, want 720p (not candidate 1080p)", run.quality)
	}
	if run.item.SampleRate != 48000 {
		t.Fatalf("adopted SampleRate = %d, want 48000", run.item.SampleRate)
	}
	if run.item.Bitrate != 0 {
		t.Fatalf("adopted Bitrate = %d, want 0 (not stale candidate 3456789)", run.item.Bitrate)
	}
	if run.item.BitDepth != 0 {
		t.Fatalf("adopted BitDepth = %d, want 0", run.item.BitDepth)
	}
}

func TestMVPathRegistryClaimPreventsExternalCheckTOCTOU(t *testing.T) {
	t.Parallel()

	reg := newMVPathRegistry()
	base := filepath.Join(t.TempDir(), "Artist", "Hero.m4v")
	inCheck := make(chan struct{})
	releaseCheck := make(chan struct{})

	var wg sync.WaitGroup
	wg.Add(2)
	var pathA, pathB string
	var keyA, keyB string
	var errA, errB error

	go func() {
		defer wg.Done()
		pathA, keyA, errA = reg.claim(t.Context(), base, "mv-A", func(_ context.Context, candidate string) (bool, error) {
			if candidate == base {
				close(inCheck)
				<-releaseCheck
			}
			return false, nil
		})
	}()
	go func() {
		defer wg.Done()
		<-inCheck
		pathB, keyB, errB = reg.claim(t.Context(), base, "mv-B", func(_ context.Context, _ string) (bool, error) {
			return false, nil
		})
		close(releaseCheck)
	}()

	wg.Wait()
	defer reg.release(keyA)
	defer reg.release(keyB)
	if errA != nil || errB != nil {
		t.Fatalf("claim errors: errA=%v errB=%v", errA, errB)
	}
	if pathA == pathB {
		t.Fatalf("concurrent claims collided on identical path %q", pathA)
	}
	if pathA != base || !strings.Contains(pathB, "[mv-B]") {
		t.Fatalf("unexpected claimed paths: pathA=%q pathB=%q", pathA, pathB)
	}
}

func TestMVPathRegistryClaimReturnsErrorWhenAllCandidatesOccupied(t *testing.T) {
	t.Parallel()

	reg := newMVPathRegistry()
	var checks int
	chosen, key, err := reg.claim(t.Context(), "occupied.m4v", "7", func(context.Context, string) (bool, error) {
		checks++
		return true, nil
	})
	if !errors.Is(err, db.ErrPathTaken) {
		t.Fatalf("claim(all occupied) = (%q, %q, %v), want db.ErrPathTaken", chosen, key, err)
	}
	if chosen != "" || key != "" || checks != 64 {
		t.Fatalf("claim(all occupied) returned chosen=%q key=%q after %d checks", chosen, key, checks)
	}
}
