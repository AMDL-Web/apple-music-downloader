package media

import (
	"bytes"
	"context"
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
	"amdl/internal/wrapper"
	amcore "github.com/SyngUp/amcore-hiro-go"
	amhls "github.com/SyngUp/amcore-hiro-go/hls"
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

func TestSelectEnhancedStreamAndQualityWebPlaybackAACFallback(t *testing.T) {
	t.Parallel()
	const afsKey = "skd://itunes.apple.com/afs_1436643507_31"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cbcp256.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"" + afsKey + "\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n" +
				"#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:4.0,\nseg0.m4s\n"))
		case "/cbcp64.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"" + afsKey + "\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n" +
				"#EXT-X-MAP:URI=\"init-he.mp4\"\n#EXTINF:4.0,\nseg0.m4s\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	variants := []amhls.AudioVariant{
		{Audio: "audio-stereo-192", Codecs: "mp4a.40.2", Bandwidth: 192000, SampleRate: 44100, URI: srv.URL + "/cbcp256.m3u8"},
		{Audio: "audio-HE-stereo-56", Codecs: "mp4a.40.5", Bandwidth: 56000, SampleRate: 44100, URI: srv.URL + "/cbcp64.m3u8"},
	}
	cfg := config.Default()
	d := newTestDownloader(&Downloader{
		cfg:  cfg,
		http: srv.Client(),
		wrapper: fakeDownloaderWrapper{
			status:              readyWrapper,
			m3u8Err:             amcore.ErrNoHLSPlaylist,
			webPlaybackVariants: variants,
			calls:               &callLog{},
		},
	})
	song := applemusic.Song{ID: "1436643507", Name: "Legacy AAC"}

	// 1. AAC selects WebPlayback 30:cbcp256 with real FairPlay key (no PrefetchKey).
	infoAAC, err := d.selectEnhancedStream(context.Background(), "jp", song, "aac")
	if err != nil {
		t.Fatalf("selectEnhancedStream(aac): %v", err)
	}
	if infoAAC.CodecID != "audio-stereo-192" || !slices.Equal(infoAAC.Keys, []string{afsKey}) {
		t.Fatalf("unexpected AAC info: %+v", infoAAC)
	}

	// 2. HE-AAC selects WebPlayback 34:cbcp64.
	infoHE, err := d.selectEnhancedStream(context.Background(), "jp", song, "he")
	if err != nil {
		t.Fatalf("selectEnhancedStream(he): %v", err)
	}
	if infoHE.CodecID != "audio-HE-stereo-56" || !slices.Equal(infoHE.Keys, []string{afsKey}) {
		t.Fatalf("unexpected HE info: %+v", infoHE)
	}

	// 3. ALAC reports ErrNoEnhancedHLS (non-retryable) so fallback proceeds to AAC without altering ALAC-only semantics.
	_, err = d.selectEnhancedStream(context.Background(), "jp", song, "alac")
	if !errors.Is(err, applemusic.ErrNoEnhancedHLS) {
		t.Fatalf("selectEnhancedStream(alac) err = %v, want ErrNoEnhancedHLS", err)
	}

	// 4. Quality query surfaces AAC and HE-AAC as available for legacy AAC-only tracks.
	opts, err := d.querySongQualities(context.Background(), "jp", song)
	if err != nil {
		t.Fatalf("querySongQualities: %v", err)
	}
	avail := map[string]bool{}
	for _, opt := range opts {
		avail[opt.ID] = opt.Available
	}
	if !avail["aac"] || !avail["he"] || avail["alac"] {
		t.Fatalf("unexpected quality availability: %+v", avail)
	}
}
