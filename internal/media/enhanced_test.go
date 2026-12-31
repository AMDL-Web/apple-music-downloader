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
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/mvstream"
	"amdl/internal/wrapper"
	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	amhls "github.com/SyngUp/amcore-hiro-go/hls"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/playback"
)

func TestSelectEnhancedStreamTranslatesMissingCodecAndSelectedKeys(t *testing.T) {
	t.Parallel()
	web, _ := hiResManifests(t)
	song := applemusic.Song{ID: "song-1", EnhancedHLS: web}
	d := newTestDownloader(&Downloader{cfg: config.Default()})
	_, err := d.selectEnhancedStream(t.Context(), "jp", song, "ec3")
	var missing codecNotFoundError
	if !errors.As(err, &missing) || !missing.NonRetryable() || missing.Codec != "ec3" {
		t.Fatalf("missing codec error = %v", err)
	}
	got, err := d.selectEnhancedStream(t.Context(), "jp", song, "alac")
	if err != nil || !slices.Equal(got.Keys, []string{amhls.PrefetchKey, "skd://itunes.apple.com/P000000000/s1/e1/c23"}) ||
		!strings.HasSuffix(got.MediaURI, "/alac-48/encrypted.mp4") {
		t.Fatalf("selection = %+v, %v", got, err)
	}
}

func TestSimulationOnlySynthesizesAudioForMissingSources(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Simulate.Enabled = true
	for _, failure := range []error{wrapper.ErrNoToken, wrapper.ErrSessionExpired, context.DeadlineExceeded} {
		d := newTestDownloader(&Downloader{cfg: cfg, wrapper: fakeDownloaderWrapper{calls: &callLog{}, m3u8Err: failure}})
		got, err := d.selectEnhancedStream(t.Context(), "jp", applemusic.Song{ID: "42"}, "aac")
		if failure == wrapper.ErrNoToken {
			if err != nil || got.CodecID != "mp4a.40.2" {
				t.Fatalf("missing source: %+v, %v", got, err)
			}
		} else if !errors.Is(err, failure) || got.CodecID != "" {
			t.Fatalf("simulation masked %v: %+v, %v", failure, got, err)
		}
	}
}

func TestEnhancedPlaylistCooldownStopsSourceChanges(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "31")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	log := &callLog{}
	cfg := config.Default()
	cfg.Download.MaxAttempts = 1
	d := newTestDownloader(&Downloader{cfg: cfg, http: server.Client(), wrapper: fakeDownloaderWrapper{
		calls: log, m3u8: server.URL + "/device.m3u8",
	}})
	d.requestGate = nil // Surface the CDN response directly, without the gate's timed retry.
	song := applemusic.Song{ID: "song-1", EnhancedHLS: server.URL + "/catalog.m3u8?token=private"}
	_, probeErr := d.querySongQualities(t.Context(), "jp", song)
	song.EnhancedHLS = ""
	_, streamErr := d.selectEnhancedStream(t.Context(), "jp", song, "aac")
	for _, err := range []error{probeErr, streamErr} {
		diag := playback.Diagnose(err)
		if diag.Status != 429 || diag.RetryAfter != 31*time.Second || strings.Contains(err.Error(), "private") {
			t.Fatalf("cooldown = %+v, err=%v", diag, err)
		}
	}
	if hits.Load() != 2 || !slices.Equal(log.list(), []string{"wrapper m3u8 song-1"}) {
		t.Fatalf("unexpected retry: hits=%d calls=%v", hits.Load(), log.list())
	}
}

func TestSelectEnhancedMediaDoesNotDownloadEncryptedMedia(t *testing.T) {
	t.Parallel()
	var masterHits atomic.Int32
	var mediaPlaylistHits atomic.Int32
	var encryptedMediaHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			masterHits.Add(1)
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio-alac-stereo-96000-24\",NAME=\"Lossless\",BIT-DEPTH=24,SAMPLE-RATE=96000\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=3000000,AVERAGE-BANDWIDTH=2500000,AUDIO=\"audio-alac-stereo-96000-24\",CODECS=\"alac\"\n" +
				"media.m3u8\n"))
		case "/media.m3u8":
			mediaPlaylistHits.Add(1)
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://itunes.apple.com/P000000000/s1/e1/c23\"\n" +
				"#EXT-X-MAP:URI=\"encrypted.mp4\"\n"))
		case "/encrypted.mp4":
			encryptedMediaHits.Add(1)
			_, _ = w.Write([]byte("encrypted media bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	downloader := newTestDownloader(&Downloader{
		cfg:     cfg,
		http:    server.Client(),
		wrapper: fakeDownloaderWrapper{m3u8: server.URL + "/master.m3u8"},
	})
	item := &domain.JobItem{ID: "item-1"}
	reporter := &recordingReporter{}
	selected, err := downloader.selectEnhancedMedia(
		context.Background(),
		domain.Job{ID: "job-1"},
		item,
		applemusic.Song{ID: "song-1", EnhancedHLS: server.URL + "/master.m3u8"},
		"alac",
		reporter,
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
		&trackTimings{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if masterHits.Load() != 1 || mediaPlaylistHits.Load() != 1 {
		t.Fatalf("selection playlist requests = master:%d media:%d, want master:1 media:1", masterHits.Load(), mediaPlaylistHits.Load())
	}
	if encryptedMediaHits.Load() != 0 {
		t.Fatalf("selectEnhancedMedia downloaded encrypted media %d time(s), want 0", encryptedMediaHits.Load())
	}
	if selected.rawPath != "" {
		t.Fatalf("selected.rawPath = %q, want empty before download step", selected.rawPath)
	}
	if len(selected.raw) != 0 {
		t.Fatalf("selected.raw has %d bytes before download step, want 0", len(selected.raw))
	}
	if got, want := qualityLabel(selected.info), "24-bit/96 kHz"; got != want {
		t.Fatalf("qualityLabel = %q, want %q", got, want)
	}
	if item.BitDepth != 24 || item.SampleRate != 96000 || item.Bitrate != 2500000 {
		t.Fatalf("item quality = %+v, want bit_depth=24 sample_rate=96000 bitrate=2500000", item)
	}
	if len(reporter.items) == 0 {
		t.Fatal("selectEnhancedMedia did not persist the resolved quality via UpdateItem")
	}
	last := reporter.items[len(reporter.items)-1]
	if last.BitDepth != 24 || last.SampleRate != 96000 || last.Bitrate != 2500000 {
		t.Fatalf("persisted item quality = %+v, want bit_depth=24 sample_rate=96000 bitrate=2500000", last)
	}

	selected, err = downloader.downloadSelectedEnhancedMedia(context.Background(), selected, "alac", "job-1", filepath.Join(cfg.Download.DownloadsDir, "song.m4a"), &keyPrefetch{}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {})
	if err != nil {
		t.Fatal(err)
	}
	if encryptedMediaHits.Load() != 1 {
		t.Fatalf("downloadSelectedEnhancedMedia downloaded encrypted media %d time(s), want 1", encryptedMediaHits.Load())
	}
	if selected.rawPath == "" {
		t.Fatal("downloadSelectedEnhancedMedia did not set rawPath after download step")
	}
	gotRaw, err := os.ReadFile(selected.rawPath)
	if err != nil {
		t.Fatalf("read downloaded media file: %v", err)
	}
	if string(gotRaw) != "encrypted media bytes" {
		t.Fatalf("downloaded media = %q, want encrypted media bytes", string(gotRaw))
	}
	if len(selected.raw) != 0 {
		t.Fatalf("download retained %d bytes in memory, want 0", len(selected.raw))
	}
}

func TestEnhancedKeySourceFallbackAndFresh(t *testing.T) {
	t.Parallel()
	var (
		gotURIs     []string
		invalidated []string
		logBuf      bytes.Buffer
	)
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	d := &Downloader{
		logger: logger,
		wrapper: fakeDownloaderWrapper{
			key: func(_ context.Context, _ string, keyURI string) (wrapper.SampleDecrypter, error) {
				gotURIs = append(gotURIs, keyURI)
				return identitySampleDecrypter{}, nil
			},
			invalidateKey: func(keyURI string) {
				invalidated = append(invalidated, keyURI)
			},
		},
	}
	m := realMedia{d: d}
	keyOf := m.enhancedKeySource(context.Background(), "song-1", []string{"skd://k1"})

	// Normal lookup for descIndex 1 uses keys[0] without warning or invalidation.
	if _, err := keyOf(1, false); err != nil {
		t.Fatalf("keyOf(1, false): %v", err)
	}
	if logBuf.Len() != 0 {
		t.Fatalf("unexpected warn log on valid descIndex: %s", logBuf.String())
	}

	// Out-of-range descIndex falls back to keys[0] and logs a warning.
	if _, err := keyOf(2, false); err != nil {
		t.Fatalf("keyOf(2, false): %v", err)
	}
	if !strings.Contains(logBuf.String(), "decrypted them with the first key") {
		t.Fatalf("missing fallback warning log, got: %q", logBuf.String())
	}

	// fresh=true invalidates before fetching from the wrapper.
	if _, err := keyOf(1, true); err != nil {
		t.Fatalf("keyOf(1, true): %v", err)
	}
	if len(invalidated) != 1 || invalidated[0] != "skd://k1" {
		t.Fatalf("invalidated = %v, want [skd://k1]", invalidated)
	}
	if len(gotURIs) != 3 || gotURIs[0] != "skd://k1" || gotURIs[1] != "skd://k1" || gotURIs[2] != "skd://k1" {
		t.Fatalf("Key URIs = %v, want 3x skd://k1", gotURIs)
	}

	// Empty key list returns an error rather than calling the wrapper.
	emptyKeyOf := m.enhancedKeySource(context.Background(), "song-1", nil)
	if _, err := emptyKeyOf(1, false); err == nil {
		t.Fatal("empty key list succeeded, want error")
	}
}

func TestSelectEnhancedStreamFastPathAndHiResCeilingFallback(t *testing.T) {
	t.Parallel()
	const (
		heMaster = `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-HE-stereo-64",NAME="HE-AAC"
#EXT-X-STREAM-INF:BANDWIDTH=75000,AVERAGE-BANDWIDTH=64000,CODECS="mp4a.40.5",AUDIO="audio-HE-stereo-64"
he/media.m3u8
`
		aacOnlyMaster = `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-stereo-256",NAME="AAC"
#EXT-X-STREAM-INF:BANDWIDTH=281000,AVERAGE-BANDWIDTH=256000,CODECS="mp4a.40.2",AUDIO="audio-stereo-256"
aac/media.m3u8
`
		alac48Master = `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-alac-stereo-48000-24",NAME="ALAC",BIT-DEPTH=24,SAMPLE-RATE=48000
#EXT-X-STREAM-INF:BANDWIDTH=2400000,AVERAGE-BANDWIDTH=2000000,CODECS="alac",AUDIO="audio-alac-stereo-48000-24"
alac48/media.m3u8
`
		alac96Master = alac48Master + `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-alac-stereo-96000-24",NAME="ALAC",BIT-DEPTH=24,SAMPLE-RATE=96000
#EXT-X-STREAM-INF:BANDWIDTH=4600000,AVERAGE-BANDWIDTH=3900000,CODECS="alac",AUDIO="audio-alac-stereo-96000-24"
alac96/media.m3u8
`
		alac192Master = alac96Master + `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-alac-stereo-192000-24",NAME="ALAC",BIT-DEPTH=24,SAMPLE-RATE=192000
#EXT-X-STREAM-INF:BANDWIDTH=9200000,AVERAGE-BANDWIDTH=7800000,CODECS="alac",AUDIO="audio-alac-stereo-192000-24"
alac192/media.m3u8
`
		mediaBody = `#EXTM3U
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://itunes.apple.com/P000000000/s1/e1/c23"
#EXT-X-MAP:URI="encrypted.mp4"
`
	)

	var web96Hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/he.m3u8":
			_, _ = w.Write([]byte(heMaster))
		case "/aac-only.m3u8":
			_, _ = w.Write([]byte(aacOnlyMaster))
		case "/alac48.m3u8":
			_, _ = w.Write([]byte(alac48Master))
		case "/alac96.m3u8":
			web96Hits.Add(1)
			_, _ = w.Write([]byte(alac96Master))
		case "/alac192.m3u8":
			_, _ = w.Write([]byte(alac192Master))
		default:
			if strings.HasSuffix(r.URL.Path, "/media.m3u8") {
				_, _ = w.Write([]byte(mediaBody))
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tests := []struct {
		name          string
		song          applemusic.Song
		codec         string
		maxRate       int
		deviceMaster  string
		wantCodecID   string
		wantRate      int
		wantM3U8Calls int
	}{
		{
			name:          "he uses catalog enhancedHls without device dispatch",
			song:          applemusic.Song{ID: "s-he", EnhancedHLS: srv.URL + "/he.m3u8"},
			codec:         "he",
			deviceMaster:  srv.URL + "/he.m3u8",
			wantCodecID:   "audio-HE-stereo-64",
			wantM3U8Calls: 0,
		},
		{
			name:          "he falls back to device dispatch when catalog enhancedHls omits HE-AAC",
			song:          applemusic.Song{ID: "s-he-fb", EnhancedHLS: srv.URL + "/aac-only.m3u8"},
			codec:         "he",
			deviceMaster:  srv.URL + "/he.m3u8",
			wantCodecID:   "audio-HE-stereo-64",
			wantM3U8Calls: 1,
		},
		{
			name:          "hi-res uncapped skips dispatch when catalog enhancedHls already lists 192kHz/24-bit",
			song:          applemusic.Song{ID: "s-192", EnhancedHLS: srv.URL + "/alac192.m3u8", HiResLossless: true},
			codec:         "alac",
			deviceMaster:  srv.URL + "/alac192.m3u8",
			wantCodecID:   "audio-alac-stereo-192000-24",
			wantRate:      192000,
			wantM3U8Calls: 0,
		},
		{
			name:          "hi-res capped at 96kHz skips dispatch when catalog enhancedHls already lists 96kHz/24-bit",
			song:          applemusic.Song{ID: "s-96-cap", EnhancedHLS: srv.URL + "/alac96.m3u8", HiResLossless: true},
			codec:         "alac",
			maxRate:       96000,
			deviceMaster:  srv.URL + "/alac192.m3u8",
			wantCodecID:   "audio-alac-stereo-96000-24",
			wantRate:      96000,
			wantM3U8Calls: 0,
		},
		{
			name:          "hi-res uncapped with 96kHz in web falls back to dispatch and upgrades to 192kHz",
			song:          applemusic.Song{ID: "s-96-to-192", EnhancedHLS: srv.URL + "/alac96.m3u8", HiResLossless: true},
			codec:         "alac",
			deviceMaster:  srv.URL + "/alac192.m3u8",
			wantCodecID:   "audio-alac-stereo-192000-24",
			wantRate:      192000,
			wantM3U8Calls: 1,
		},
		{
			name:          "hi-res uncapped reuses web variants when dispatch returns the identical URL",
			song:          applemusic.Song{ID: "s-96-same-url", EnhancedHLS: srv.URL + "/alac96.m3u8", HiResLossless: true},
			codec:         "alac",
			deviceMaster:  srv.URL + "/alac96.m3u8",
			wantCodecID:   "audio-alac-stereo-96000-24",
			wantRate:      96000,
			wantM3U8Calls: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Download.ALACMaxSampleRate = tt.maxRate
			calls := &callLog{}
			d := newTestDownloader(&Downloader{
				cfg:     cfg,
				http:    srv.Client(),
				wrapper: fakeDownloaderWrapper{status: readyWrapper, m3u8: tt.deviceMaster, calls: calls},
			})
			before96 := web96Hits.Load()
			info, err := d.selectEnhancedStream(context.Background(), "jp", tt.song, tt.codec)
			if err != nil {
				t.Fatalf("selectEnhancedStream: %v", err)
			}
			if got := len(calls.with("wrapper m3u8 ")); got != tt.wantM3U8Calls {
				t.Fatalf("wrapper.M3U8 calls = %d, want %d", got, tt.wantM3U8Calls)
			}
			if info.CodecID != tt.wantCodecID {
				t.Fatalf("CodecID = %q, want %q", info.CodecID, tt.wantCodecID)
			}
			if tt.wantRate > 0 && info.SampleRate != tt.wantRate {
				t.Fatalf("SampleRate = %d, want %d", info.SampleRate, tt.wantRate)
			}
			if tt.song.ID == "s-96-same-url" && web96Hits.Load()-before96 != 1 {
				t.Fatalf("same-URL fallback fetched /alac96.m3u8 %d times, want 1 (reused)", web96Hits.Load()-before96)
			}
		})
	}
}

func TestEnhancedCodecsRequireEnhancedHLS(t *testing.T) {
	t.Parallel()
	d := newTestDownloader(&Downloader{
		cfg: config.Default(),
		wrapper: fakeDownloaderWrapper{
			status:  readyWrapper,
			m3u8Err: amcore.ErrNoHLSPlaylist,
		},
	})
	song := applemusic.Song{ID: "1436643507", Name: "Classic Only"}

	for _, codec := range []string{"alac", "aac", "he"} {
		if _, err := d.selectEnhancedStream(t.Context(), "jp", song, codec); !errors.Is(err, applemusic.ErrNoEnhancedHLS) {
			t.Errorf("selectEnhancedStream(%s) err = %v, want ErrNoEnhancedHLS", codec, err)
		}
	}
	opts, err := d.querySongQualities(t.Context(), "jp", song)
	if err != nil {
		t.Fatalf("querySongQualities: %v", err)
	}
	for _, opt := range opts {
		if opt.Available {
			t.Errorf("unexpected available codec without Enhanced HLS or Classic: %+v", opt)
		}
	}
}

func makeSyntheticClassicM4PForTest(samples [][]byte, key, iv []byte) []byte {
	box := func(typ string, payload []byte) []byte {
		out := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], payload)
		return out
	}
	var mdatPayload []byte
	blk, _ := aes.NewCipher(key)
	for _, s := range samples {
		enc := bytes.Clone(s)
		nblk := (len(enc) / aes.BlockSize) * aes.BlockSize
		if nblk > 0 {
			cipher.NewCBCEncrypter(blk, iv).CryptBlocks(enc[:nblk], enc[:nblk])
		}
		mdatPayload = append(mdatPayload, enc...)
	}
	ftyp := box("ftyp", []byte("M4P \x00\x00\x00\x00M4P mp42isom"))
	hdlrP := make([]byte, 16)
	copy(hdlrP[8:12], "soun")
	hdlr := box("hdlr", hdlrP)
	sinf := box("sinf", bytes.Repeat([]byte{0xbb}, 16))
	stsdP := make([]byte, 8)
	binary.BigEndian.PutUint32(stsdP[4:8], 1)
	stsdP = append(stsdP, box("drms", append(make([]byte, 28), sinf...))...)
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
	tlou := box("tlou", []byte{
		0x00, 0x00, 0x00, 0x00,
		0x00, 0x00,
		0x00, 0x00, 0x00,
		0x00,
		0x01,
		0x01, 167, 0x00, // -16.00 LKFS
	})
	udta := box("udta", box("ludt", tlou))
	buildMoov := func(mdatDataStart int) []byte {
		stcoP := make([]byte, 12)
		binary.BigEndian.PutUint32(stcoP[4:8], 1)
		binary.BigEndian.PutUint32(stcoP[8:12], uint32(mdatDataStart))
		stco := box("stco", stcoP)
		stbl := box("stbl", bytes.Join([][]byte{stsd, stsc, stsz, stco}, nil))
		mdia := box("mdia", bytes.Join([][]byte{hdlr, box("minf", stbl)}, nil))
		return box("moov", box("trak", bytes.Join([][]byte{mdia, udta}, nil)))
	}
	probeMoov := buildMoov(0)
	moov := buildMoov(len(ftyp) + len(probeMoov) + 8)
	mdat := box("mdat", mdatPayload)
	return bytes.Join([][]byte{ftyp, moov, mdat}, nil)
}

func TestSelectEnhancedStreamQualityAndDecryptClassicAudio(t *testing.T) {
	t.Parallel()
	audioKey := amclassic.TrackKey{
		Key: bytes.Repeat([]byte{0x13}, 16),
		IV:  bytes.Repeat([]byte{0x27}, 16),
	}
	plainSamples := [][]byte{
		bytes.Repeat([]byte("AMDL-CLASSIC-1!!"), 4),
		bytes.Repeat([]byte("AMDL-CLASSIC-2!!"), 4),
	}
	m4p := makeSyntheticClassicM4PForTest(plainSamples, audioKey.Key, audioKey.IV)
	sum := md5.Sum(m4p)
	md5Hex := hex.EncodeToString(sum[:])

	disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Title:     "Classic Track",
		AccountID: "jp-1",
		Assets: []amclassic.ClassicAsset{
			{
				Flavor:        "LW",
				FileExtension: "m4p",
				URL:           "https://cdn.example/lw.m4p",
				FileSize:      int64(len(m4p) / 2),
				Metadata:      map[string]any{"bitRate": 128, "sampleRate": 44100},
				Sinfs:         []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
			},
			{
				Flavor:        "HQ",
				FileExtension: "m4p",
				URL:           "https://cdn.example/hq.m4p",
				FileSize:      int64(len(m4p)),
				MD5:           md5Hex,
				Metadata:      map[string]any{"bitRate": 256, "sampleRate": 44100},
				Sinfs:         []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
			},
		},
		DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
			return map[string]amclassic.TrackKey{"audio": audioKey}, nil
		},
	})

	cfg := config.Default()
	d := newTestDownloader(&Downloader{
		cfg: cfg,
		wrapper: fakeDownloaderWrapper{
			status:          readyWrapper,
			m3u8Err:         amcore.ErrNoHLSPlaylist,
			classicDispatch: disp,
			calls:           &callLog{},
		},
	})
	song := applemusic.Song{ID: "1436643507", Name: "Classic Track"}

	// 1. Explicit aac-classic selects HQ (256k), preserves exact FileSize and audio key.
	info, err := d.selectEnhancedStream(t.Context(), "jp", song, "aac-classic")
	if err != nil {
		t.Fatalf("selectEnhancedStream(aac-classic): %v", err)
	}
	if info.CodecID != "classic-hq" || info.Bandwidth != 256000 || info.SampleRate != 44100 || info.Classic == nil || info.Classic.fileSize != int64(len(m4p)) {
		t.Fatalf("unexpected classic info: %+v", info)
	}

	// 2. aac and alac stay strict on Classic-only tracks; Classic .m4p is selected only via explicit aac-classic.
	if _, err := d.selectEnhancedStream(t.Context(), "jp", song, "aac"); !errors.Is(err, applemusic.ErrNoEnhancedHLS) {
		t.Fatalf("aac on classic-only track err = %v, want ErrNoEnhancedHLS", err)
	}
	if _, err := d.selectEnhancedStream(t.Context(), "jp", song, "alac"); !errors.Is(err, applemusic.ErrNoEnhancedHLS) {
		t.Fatalf("alac on classic-only track err = %v, want ErrNoEnhancedHLS", err)
	}

	// 3. Quality query reports aac-classic as available with authoritative bitrate/rate.
	opts, err := d.querySongQualities(t.Context(), "jp", song)
	if err != nil {
		t.Fatalf("querySongQualities: %v", err)
	}
	var classicOpt QualityOption
	for _, opt := range opts {
		if opt.ID == "aac-classic" {
			classicOpt = opt
		}
	}
	if !classicOpt.Available || classicOpt.Bitrate != 256000 || classicOpt.SampleRate != 44100 || classicOpt.CodecID != "classic-hq" {
		t.Fatalf("unexpected aac-classic quality option: %+v", classicOpt)
	}

	// 4. realMedia.decrypt verifies MD5, decrypts Classic stream, patches M4P->M4A, and extracts ludt loudness.
	stagedPath := filepath.Join(t.TempDir(), "classic.m4a")
	rm := realMedia{d: d}

	// Corrupted bytes fail MD5 verification before writing decrypted output.
	corrupt := bytes.Clone(m4p)
	corrupt[len(corrupt)-1] ^= 0xff
	if err := rm.decrypt(t.Context(), decryptRequest{
		codec:   "aac-classic",
		songID:  song.ID,
		input:   bytes.NewReader(corrupt),
		size:    int64(len(corrupt)),
		staged:  stagedFile{path: stagedPath},
		classic: info.Classic,
	}, decryptHooks{}); err == nil || !strings.Contains(err.Error(), "verify classic media") {
		t.Fatalf("corrupt classic decrypt err = %v, want verify classic media error", err)
	}

	var gotFaststart bool
	var gotRate int
	var gotLoudness *ammp4.Loudness
	if err := rm.decrypt(t.Context(), decryptRequest{
		codec:   "aac-classic",
		songID:  song.ID,
		input:   bytes.NewReader(m4p),
		size:    int64(len(m4p)),
		staged:  stagedFile{path: stagedPath},
		classic: info.Classic,
	}, decryptHooks{
		headFaststart: func(ok bool) { gotFaststart = ok },
		sampleRate:    func(sr int) { gotRate = sr },
		loudness:      func(al *ammp4.Loudness, _ *trackLoudness) { gotLoudness = al },
	}); err != nil {
		t.Fatalf("realMedia.decrypt(classic): %v", err)
	}
	decrypted, err := os.ReadFile(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !gotFaststart || gotRate != 44100 || gotLoudness == nil || gotLoudness.LKFS != -16.0 {
		t.Fatalf("hooks: faststart=%v rate=%d loudness=%+v", gotFaststart, gotRate, gotLoudness)
	}
	if bytes.Contains(decrypted, []byte("M4P ")) || !bytes.Contains(decrypted, []byte("M4A ")) || !bytes.Contains(decrypted, plainSamples[0]) {
		t.Fatalf("decrypted classic output missing expected patches/samples")
	}
}

type ssrfStubLiveProvider struct {
	vid ampapi.WebPlaybackVideo
	hc  *http.Client
}

func (s ssrfStubLiveProvider) HasReadyAccount() bool { return true }
func (s ssrfStubLiveProvider) WebPlaybackMusicVideo(context.Context, string) (ampapi.WebPlaybackVideo, error) {
	return s.vid, nil
}
func (s ssrfStubLiveProvider) AcquireDRMLicense(context.Context, string, string, string, []byte) ([]byte, error) {
	return nil, errors.New("unexpected license call")
}
func (s ssrfStubLiveProvider) HTTPClient() *http.Client { return s.hc }

func TestRemoteWrapperSSRFBlockedAcrossM3U8ClassicAndMV(t *testing.T) {
	t.Parallel()

	var internalHits atomic.Int32
	internalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		internalHits.Add(1)
		_, _ = w.Write([]byte("#EXTM3U\n"))
	}))
	defer internalSrv.Close()

	t.Run("M3U8 rejects loopback private and file URLs on production Downloader", func(t *testing.T) {
		t.Parallel()
		for _, badURL := range []string{
			internalSrv.URL + "/device.m3u8",
			"file:///etc/passwd",
			"http://169.254.169.254/latest/meta-data/",
			"https://evil.example/device.m3u8",
		} {
			d := NewDownloaderFrom(config.NewStore(config.Default()), nil, nil, fakeDownloaderWrapper{
				status: readyWrapper,
				m3u8:   badURL,
			}, nil)
			if _, err := d.selectEnhancedStream(t.Context(), "jp", applemusic.Song{ID: "song-ssrf"}, "alac"); !errors.Is(err, ErrUnsafeMediaURL) || !isNonRetryableError(err) {
				t.Errorf("selectEnhancedStream(%q) err = %v, want non-retryable ErrUnsafeMediaURL", badURL, err)
			}
		}
		if internalHits.Load() != 0 {
			t.Fatalf("internal loopback server was dialed %d time(s), want 0", internalHits.Load())
		}
	})

	t.Run("Classic rejects loopback and file asset URLs on production Downloader", func(t *testing.T) {
		t.Parallel()
		for _, badURL := range []string{
			internalSrv.URL + "/hq.m4p",
			"file:///etc/passwd",
			"http://10.0.0.1/secret.m4p",
			"https://evil.example/hq.m4p",
		} {
			disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
				Title: "Evil Classic",
				Assets: []amclassic.ClassicAsset{{
					Flavor:        "HQ",
					FileExtension: "m4p",
					URL:           badURL,
					Metadata:      map[string]any{"bitRate": 256, "sampleRate": 44100},
					Sinfs:         []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
				}},
				DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
					return map[string]amclassic.TrackKey{"audio": {Key: make([]byte, 16), IV: make([]byte, 16)}}, nil
				},
			})
			d := NewDownloaderFrom(config.NewStore(config.Default()), nil, nil, fakeDownloaderWrapper{
				status:          readyWrapper,
				classicDispatch: disp,
			}, nil)
			if _, err := d.selectEnhancedStream(t.Context(), "jp", applemusic.Song{ID: "classic-ssrf"}, "aac-classic"); !errors.Is(err, ErrUnsafeMediaURL) || !isNonRetryableError(err) {
				t.Errorf("selectClassicAudioStream(%q) err = %v, want non-retryable ErrUnsafeMediaURL", badURL, err)
			}
		}
		validDisp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
			Title: "Valid Classic",
			Assets: []amclassic.ClassicAsset{{
				Flavor:        "HQ",
				FileExtension: "m4p",
				URL:           "https://aod.itunes.apple.com/itunes-assets/hq.m4p",
				Metadata:      map[string]any{"bitRate": 256, "sampleRate": 44100},
				Sinfs:         []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
			}},
			DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
				return map[string]amclassic.TrackKey{"audio": {Key: make([]byte, 16), IV: make([]byte, 16)}}, nil
			},
		})
		dValid := NewDownloaderFrom(config.NewStore(config.Default()), nil, nil, fakeDownloaderWrapper{
			status:          readyWrapper,
			classicDispatch: validDisp,
		}, nil)
		if got, err := dValid.selectEnhancedStream(t.Context(), "jp", applemusic.Song{ID: "classic-ok"}, "aac-classic"); err != nil || got.MediaURI != "https://aod.itunes.apple.com/itunes-assets/hq.m4p" {
			t.Fatalf("valid Classic Apple CDN asset failed: (%+v, %v)", got, err)
		}
		if internalHits.Load() != 0 {
			t.Fatalf("internal loopback server was dialed %d time(s), want 0", internalHits.Load())
		}
	})

	t.Run("MV loadMVMaster rejects loopback file and private WebPlayback URLs before dialing", func(t *testing.T) {
		t.Parallel()
		for _, vid := range []ampapi.WebPlaybackVideo{
			{HLSPlaylistURL: internalSrv.URL + "/master.m3u8"},
			{HLSPlaylistURL: "file:///etc/passwd"},
			{HLSPlaylistURL: "http://169.254.169.254/latest/meta-data/"},
			{HLSPlaylistURL: "https://evil.example/master.m3u8"},
			{HLSPlaylistURL: "https://mvod.itunes.apple.com/master.m3u8", KeyServerURL: internalSrv.URL + "/lic"},
			{HLSPlaylistURL: "https://mvod.itunes.apple.com/master.m3u8", KeyCertURL: "file:///etc/passwd"},
		} {
			d := NewDownloaderFrom(config.NewStore(config.Default()), nil, nil, nil, nil)
			d.drmLive = ssrfStubLiveProvider{vid: vid}
			if _, err := d.loadMVMaster(t.Context(), "15000001", &mvstream.Catalog{}); !errors.Is(err, ErrUnsafeMediaURL) {
				t.Errorf("loadMVMaster(%+v) err = %v, want ErrUnsafeMediaURL", vid, err)
			}
		}
		if internalHits.Load() != 0 {
			t.Fatalf("internal loopback server was dialed %d time(s), want 0", internalHits.Load())
		}
	})

	t.Run("MV mvRenditions rejects poisoned media playlist segment URIs", func(t *testing.T) {
		t.Parallel()
		pl := amhls.EncryptedMediaPlaylist{
			InitURI: "file:///etc/passwd",
			Segments: []amhls.Segment{
				{URI: "https://mvod.itunes.apple.com/seg0.m4s"},
			},
		}
		if err := validateEncryptedPlaylistURLs(pl, newHTTPClient()); !errors.Is(err, ErrUnsafeMediaURL) {
			t.Fatalf("validateEncryptedPlaylistURLs(file init) err = %v, want ErrUnsafeMediaURL", err)
		}
		plLoopback := amhls.EncryptedMediaPlaylist{
			InitURI: "https://mvod.itunes.apple.com/init.mp4",
			Segments: []amhls.Segment{
				{URI: internalSrv.URL + "/seg0.m4s"},
			},
		}
		if err := validateEncryptedPlaylistURLs(plLoopback, newHTTPClient()); !errors.Is(err, ErrUnsafeMediaURL) {
			t.Fatalf("validateEncryptedPlaylistURLs(loopback seg) err = %v, want ErrUnsafeMediaURL", err)
		}
		plValid := amhls.EncryptedMediaPlaylist{
			InitURI: "https://mvod.itunes.apple.com/init.mp4",
			Segments: []amhls.Segment{
				{URI: "https://mvod.itunes.apple.com/seg0.m4s"},
			},
		}
		if err := validateEncryptedPlaylistURLs(plValid, newHTTPClient()); err != nil {
			t.Fatalf("validateEncryptedPlaylistURLs(valid Apple CDN) err = %v, want nil", err)
		}
	})

	t.Run("fetchAudioPlaylistText rejects loopback and file URLs before dialing", func(t *testing.T) {
		t.Parallel()
		d := NewDownloaderFrom(config.NewStore(config.Default()), nil, nil, nil, nil)
		for _, badURL := range []string{internalSrv.URL + "/pl.m3u8", "file:///etc/passwd"} {
			if _, err := d.fetchAudioPlaylistText(t.Context(), badURL); !errors.Is(err, ErrUnsafeMediaURL) || !isNonRetryableError(err) {
				t.Errorf("fetchAudioPlaylistText(%q) err = %v, want non-retryable ErrUnsafeMediaURL", badURL, err)
			}
		}
		if internalHits.Load() != 0 {
			t.Fatalf("internal loopback server was dialed %d time(s), want 0", internalHits.Load())
		}
	})
}
