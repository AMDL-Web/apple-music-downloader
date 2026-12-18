package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	amcore "github.com/SyngUp/amcore-hiro-go"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

type fakeMusicVideoCatalog struct {
	fakeDownloaderCatalog
	mv applemusic.Song
}

func (f fakeMusicVideoCatalog) MusicVideo(_ context.Context, _, _ string) (applemusic.Song, error) {
	return f.mv, nil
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
	if len(reporter.items) != 1 || reporter.items[0].Status != domain.ItemCompleted {
		t.Fatalf("items = %+v, want 1 completed item", reporter.items)
	}
	if !strings.HasSuffix(reporter.items[0].OutputPath, ".m4v") {
		t.Fatalf("OutputPath = %q, want .m4v suffix", reporter.items[0].OutputPath)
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
