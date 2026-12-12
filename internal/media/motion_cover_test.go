package media

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	amhls "github.com/SyngUp/amcore-hiro-go/hls"
)

const testMotionSquareMaster = `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=750000,BANDWIDTH=800000,CODECS="avc1.64001f",FRAME-RATE=30.000,RESOLUTION=486x486
sq_avc_486.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=2110000,BANDWIDTH=2300000,CODECS="avc1.64001f",FRAME-RATE=30.000,RESOLUTION=768x768
sq_avc_768.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=6690000,BANDWIDTH=7000000,CODECS="avc1.640020",FRAME-RATE=30.000,RESOLUTION=1080x1080
sq_avc_1080_mid.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=10110000,BANDWIDTH=10500000,CODECS="avc1.640020",FRAME-RATE=30.000,RESOLUTION=1080x1080
sq_avc_1080_hi.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=4600000,BANDWIDTH=5000000,CODECS="hvc1.2.20000000.L123.B0",FRAME-RATE=30.000,RESOLUTION=1080x1080
sq_hevc_1080.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=13560000,BANDWIDTH=14000000,CODECS="hvc1.2.20000000.H150.B0",FRAME-RATE=30.000,RESOLUTION=2160x2160
sq_hevc_2160_mid.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=22890000,BANDWIDTH=23500000,CODECS="hvc1.2.20000000.H150.B0",FRAME-RATE=30.000,RESOLUTION=2160x2160
sq_hevc_2160_hi.m3u8
`

const testMotionTallMaster = `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=1440000,BANDWIDTH=1600000,CODECS="avc1.64001f",FRAME-RATE=30.000,RESOLUTION=486x648
tall_avc_486.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=2200000,BANDWIDTH=2400000,CODECS="avc1.64001f",FRAME-RATE=30.000,RESOLUTION=664x886
tall_avc_664.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=9500000,BANDWIDTH=10000000,CODECS="avc1.640028",FRAME-RATE=30.000,RESOLUTION=1080x1440
tall_avc_1080.m3u8
#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=10910000,BANDWIDTH=11200000,CODECS="hvc1.2.20000000.H150.B0",FRAME-RATE=30.000,RESOLUTION=2048x2732
tall_hevc_2048.m3u8
`

func TestSelectMotionVariant(t *testing.T) {
	t.Parallel()
	sqVars, err := amhls.ParseVideoMaster(testMotionSquareMaster, "https://mvod.example/sq/master.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	tallVars, err := amhls.ParseVideoMaster(testMotionTallMaster, "https://mvod.example/tall/master.m3u8")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		vars    []amhls.VideoVariant
		quality string
		wantEnd string
	}{
		{"square hevc picks 2160 highest bw", sqVars, "hevc", "/sq_hevc_2160_hi.m3u8"},
		{"square h264 picks 1080 highest bw", sqVars, "h264", "/sq_avc_1080_hi.m3u8"},
		{"square balanced picks 768 avc1", sqVars, "balanced", "/sq_avc_768.m3u8"},
		{"tall hevc picks 2048x2732", tallVars, "hevc", "/tall_hevc_2048.m3u8"},
		{"tall h264 picks 1080x1440", tallVars, "h264", "/tall_avc_1080.m3u8"},
		{"tall balanced picks 664x886 avc1", tallVars, "balanced", "/tall_avc_664.m3u8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := selectMotionVariant(tt.vars, tt.quality)
			if !ok || !strings.HasSuffix(got.URI, tt.wantEnd) {
				t.Fatalf("selectMotionVariant(%q) = (%s, %v), want suffix %q", tt.quality, got.URI, ok, tt.wantEnd)
			}
		})
	}

	// HEVC falls back cleanly to highest H.264 when master advertises no HEVC streams.
	var avcOnly, hevcOnly []amhls.VideoVariant
	for _, v := range sqVars {
		if strings.HasPrefix(v.Codecs, "avc1") {
			avcOnly = append(avcOnly, v)
		} else if strings.HasPrefix(v.Codecs, "hvc1") {
			hevcOnly = append(hevcOnly, v)
		}
	}
	got, ok := selectMotionVariant(avcOnly, "hevc")
	if !ok || !strings.HasSuffix(got.URI, "/sq_avc_1080_hi.m3u8") {
		t.Fatalf("hevc fallback = (%s, %v), want sq_avc_1080_hi.m3u8", got.URI, ok)
	}

	// h264 and balanced never silently fall back to HEVC when no H.264 stream exists.
	for _, q := range []string{"h264", "balanced"} {
		if v, ok := selectMotionVariant(hevcOnly, q); ok {
			t.Fatalf("selectMotionVariant(hevcOnly, %q) = (%s, true), want false", q, v.URI)
		}
	}
}

func makeMotionMediaPlaylist(mp4Name string, initLen, seg1Len, seg2Len int) string {
	return fmt.Sprintf(`#EXTM3U
#EXT-X-VERSION:7
#EXT-X-PLAYLIST-TYPE:VOD
#EXT-X-MAP:URI="%s",BYTERANGE="%d@0"
#EXTINF:4.00000,
#EXT-X-BYTERANGE:%d@%d
%s
#EXTINF:4.00000,
#EXT-X-BYTERANGE:%d@%d
%s
#EXT-X-ENDLIST
`, mp4Name, initLen, seg1Len, initLen, mp4Name, seg2Len, initLen+seg1Len, mp4Name)
}

func newMotionTestServer(t *testing.T, payloads map[string][]byte, force200 bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		switch name {
		case "sq/master.m3u8":
			_, _ = w.Write([]byte(testMotionSquareMaster))
			return
		case "tall/master.m3u8":
			_, _ = w.Write([]byte(testMotionTallMaster))
			return
		}
		if strings.HasSuffix(name, ".m3u8") {
			mp4 := strings.TrimSuffix(filepath.Base(name), ".m3u8") + ".mp4"
			data, ok := payloads[mp4]
			if !ok {
				http.NotFound(w, r)
				return
			}
			initLen := min(16, len(data))
			rest := len(data) - initLen
			seg1 := rest / 2
			seg2 := rest - seg1
			_, _ = w.Write([]byte(makeMotionMediaPlaylist(mp4, initLen, seg1, seg2)))
			return
		}
		data, ok := payloads[filepath.Base(name)]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if rng := r.Header.Get("Range"); rng != "" && !force200 {
			spec := strings.TrimPrefix(rng, "bytes=")
			sStr, eStr, ok := strings.Cut(spec, "-")
			if ok {
				start, err1 := strconv.Atoi(sStr)
				end, err2 := strconv.Atoi(eStr)
				if err1 == nil && err2 == nil && start >= 0 && end < len(data) && start <= end {
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(data[start : end+1])
					return
				}
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSaveAlbumMotionCoversSquareTallAndQuality(t *testing.T) {
	t.Parallel()
	sqHEVC := bytes.Repeat([]byte("SQ-HEVC-2160!"), 64)
	sqH264 := bytes.Repeat([]byte("SQ-H264-1080!"), 64)
	tallHEVC := bytes.Repeat([]byte("TL-HEVC-2048!"), 64)
	srv := newMotionTestServer(t, map[string][]byte{
		"sq_hevc_2160_hi.mp4": sqHEVC,
		"sq_avc_1080_hi.mp4":  sqH264,
		"tall_hevc_2048.mp4":  tallHEVC,
	}, false)

	cfg := config.Default()
	cfg.Catalog.MotionArtworkEnabled = false // disk saving stays independent of UI lookup
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.MotionCoverFiles = []string{"square", "tall"}
	cfg.Download.MotionCoverQuality = "hevc"

	calls := &callLog{}
	d := newTestDownloader(&Downloader{
		cfg: cfg,
		catalog: fakeDownloaderCatalog{
			calls: calls,
			motionArtwork: applemusic.MotionArtwork{
				Square: srv.URL + "/sq/master.m3u8",
				Tall:   srv.URL + "/tall/master.m3u8",
			},
		},
		http:                 srv.Client(),
		standaloneCoverState: newStandaloneCoverState(),
	})

	albumDir := filepath.Join(t.TempDir(), "Album")
	if err := d.saveAlbumMotionCovers(t.Context(), "us", "alb-1", albumDir, false); err != nil {
		t.Fatalf("saveAlbumMotionCovers() error = %v", err)
	}
	gotSq, err := os.ReadFile(filepath.Join(albumDir, "cover.mp4"))
	if err != nil || !bytes.Equal(gotSq, sqHEVC) {
		t.Fatalf("cover.mp4 mismatch (err=%v, len=%d)", err, len(gotSq))
	}
	gotTall, err := os.ReadFile(filepath.Join(albumDir, "cover_tall.mp4"))
	if err != nil || !bytes.Equal(gotTall, tallHEVC) {
		t.Fatalf("cover_tall.mp4 mismatch (err=%v, len=%d)", err, len(gotTall))
	}

	// Second call without replace skips amp-api and disk writes completely.
	d.standaloneCoverState = newStandaloneCoverState()
	beforeCalls := len(calls.list())
	if err := d.saveAlbumMotionCovers(t.Context(), "us", "alb-1", albumDir, false); err != nil {
		t.Fatalf("second saveAlbumMotionCovers() error = %v", err)
	}
	if len(calls.list()) != beforeCalls {
		t.Fatalf("expected 0 amp-api calls when files already exist, got %v", calls.list()[beforeCalls:])
	}

	// Covers reset (replace=true) overwrites with newly configured quality.
	d.cfg.Download.MotionCoverFiles = []string{"square"}
	d.cfg.Download.MotionCoverQuality = "h264"
	d.standaloneCoverState = newStandaloneCoverState()
	if err := d.saveAlbumMotionCovers(t.Context(), "us", "alb-1", albumDir, true); err != nil {
		t.Fatalf("replace saveAlbumMotionCovers() error = %v", err)
	}
	gotSq, err = os.ReadFile(filepath.Join(albumDir, "cover.mp4"))
	if err != nil || !bytes.Equal(gotSq, sqH264) {
		t.Fatalf("replaced cover.mp4 did not switch to h264 (err=%v, len=%d)", err, len(gotSq))
	}
}

func TestSaveMotionCoverHandles200FullBodyFallback(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("FULL-BODY-200"), 128)
	srv := newMotionTestServer(t, map[string][]byte{
		"sq_avc_768.mp4": payload,
	}, true)

	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.MotionCoverFiles = []string{"square"}
	cfg.Download.MotionCoverQuality = "balanced"

	d := newTestDownloader(&Downloader{
		cfg: cfg,
		catalog: fakeDownloaderCatalog{
			calls:         &callLog{},
			motionArtwork: applemusic.MotionArtwork{Square: srv.URL + "/sq/master.m3u8"},
		},
		http:                 srv.Client(),
		standaloneCoverState: newStandaloneCoverState(),
	})

	dir := t.TempDir()
	if err := d.saveAlbumMotionCovers(t.Context(), "us", "alb-2", dir, false); err != nil {
		t.Fatalf("saveAlbumMotionCovers(200 fallback) error = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "cover.mp4"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("200 fallback cover.mp4 mismatch (err=%v, len=%d)", err, len(got))
	}
}

func TestSaveMotionCoverTruncatedNeverLeavesCorruptFile(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000,CODECS=\"avc1.64001f\",RESOLUTION=768x768\nmedia.m3u8\n"))
		case "/media.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-MAP:URI=\"clip.mp4\",BYTERANGE=\"10@0\"\n#EXTINF:4.0,\n#EXT-X-BYTERANGE:90@10\nclip.mp4\n#EXT-X-ENDLIST\n"))
		case "/clip.mp4":
			hits.Add(1)
			w.Header().Set("Content-Range", "bytes 0-99/100")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("short")) // declared 100 bytes, sent 5
		}
	}))
	t.Cleanup(srv.Close)

	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.MaxAttempts = 2
	cfg.Download.MotionCoverFiles = []string{"square"}

	d := newTestDownloader(&Downloader{
		cfg: cfg,
		catalog: fakeDownloaderCatalog{
			calls:         &callLog{},
			motionArtwork: applemusic.MotionArtwork{Square: srv.URL + "/master.m3u8"},
		},
		http:                 srv.Client(),
		standaloneCoverState: newStandaloneCoverState(),
	})

	dir := t.TempDir()
	err := d.saveAlbumMotionCovers(t.Context(), "us", "alb-trunc", dir, false)
	if err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("error = %v, want truncated error", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("media hits = %d, want 2 attempts", hits.Load())
	}
	if _, statErr := os.Stat(filepath.Join(dir, "cover.mp4")); !os.IsNotExist(statErr) {
		t.Fatalf("truncated download left cover.mp4 on disk (statErr=%v)", statErr)
	}
}

func TestSaveMotionCoverRejectsMismatchedContentRange(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000,CODECS=\"avc1.64001f\",RESOLUTION=768x768\nmedia.m3u8\n"))
		case "/media.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-MAP:URI=\"clip.mp4\",BYTERANGE=\"10@0\"\n#EXTINF:4.0,\n#EXT-X-BYTERANGE:10@20\nclip.mp4\n#EXT-X-ENDLIST\n"))
		case "/clip.mp4":
			// Return wrong Content-Range start (0-9 instead of 20-29) on the second piece.
			w.Header().Set("Content-Range", "bytes 0-9/100")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(bytes.Repeat([]byte("A"), 10))
		}
	}))
	t.Cleanup(srv.Close)

	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.MaxAttempts = 1
	cfg.Download.MotionCoverFiles = []string{"square"}

	d := newTestDownloader(&Downloader{
		cfg: cfg,
		catalog: fakeDownloaderCatalog{
			calls:         &callLog{},
			motionArtwork: applemusic.MotionArtwork{Square: srv.URL + "/master.m3u8"},
		},
		http:                 srv.Client(),
		standaloneCoverState: newStandaloneCoverState(),
	})

	dir := t.TempDir()
	err := d.saveAlbumMotionCovers(t.Context(), "us", "alb-range", dir, false)
	if err == nil || !strings.Contains(err.Error(), "Content-Range") {
		t.Fatalf("error = %v, want Content-Range mismatch error", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "cover.mp4")); !os.IsNotExist(statErr) {
		t.Fatalf("mismatched range download left cover.mp4 on disk (statErr=%v)", statErr)
	}
	if entries, err := os.ReadDir(cfg.Download.TempDir); err != nil || len(entries) != 0 {
		t.Fatalf("temp dir leftover entries = %v (err=%v), want 0", entries, err)
	}
}

func TestSaveMotionCoverSimulateWritesNothing(t *testing.T) {
	t.Parallel()
	var mvodHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mvodHits.Add(1)
		http.Error(w, "should not be called in simulate mode", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	cfg := config.Default()
	cfg.Simulate.Enabled = true
	cfg.Download.MotionCoverFiles = []string{"square", "tall"}

	d := newTestDownloader(&Downloader{
		cfg: cfg,
		catalog: fakeDownloaderCatalog{
			calls: &callLog{},
			motionArtwork: applemusic.MotionArtwork{
				Square: srv.URL + "/sq/master.m3u8",
				Tall:   srv.URL + "/tall/master.m3u8",
			},
		},
		http:                 srv.Client(),
		standaloneCoverState: newStandaloneCoverState(),
	})

	dir := t.TempDir()
	if err := d.saveAlbumMotionCovers(t.Context(), "us", "alb-sim", dir, false); err != nil {
		t.Fatalf("simulate saveAlbumMotionCovers() error = %v", err)
	}
	if mvodHits.Load() != 0 {
		t.Fatalf("simulate mode hit mvod %d times, want 0", mvodHits.Load())
	}
	if _, err := os.Stat(filepath.Join(dir, "cover.mp4")); !os.IsNotExist(err) {
		t.Fatalf("simulate mode wrote cover.mp4")
	}
}

func TestSaveRecordCoversPlaylistAndAlbumMotionCovers(t *testing.T) {
	t.Parallel()
	sqBytes := bytes.Repeat([]byte("MOTION-DATA!"), 32)
	srv := newMotionTestServer(t, map[string][]byte{
		"sq_hevc_2160_hi.mp4": sqBytes,
	}, false)

	downloadsDir := t.TempDir()
	cfg := config.Default()
	cfg.Catalog.MotionArtworkEnabled = false
	cfg.Download.DownloadsDir = downloadsDir
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.SaveAlbumCover = false
	cfg.Download.SaveArtistCover = false
	cfg.Download.SavePlaylistCover = false
	cfg.Download.MotionCoverFiles = []string{"square"}
	cfg.Download.MotionCoverQuality = "hevc"

	// 1. Playlist record with SavePlaylistCover=false still saves cover.mp4.
	plCalls := &callLog{}
	d := newTestDownloader(&Downloader{
		cfg: cfg,
		catalog: fakeDownloaderCatalog{
			calls:         plCalls,
			motionArtwork: applemusic.MotionArtwork{Square: srv.URL + "/sq/master.m3u8"},
		},
		http:                 srv.Client(),
		standaloneCoverState: newStandaloneCoverState(),
	})
	rec := &coverRecordReporter{}
	rep := &recordingReporter{}
	plResolved := resolvedCollection{
		ID:     "pl.curated",
		Name:   "Today's Hits",
		Tracks: []applemusic.Song{{ID: "s1", Name: "Song 1"}},
	}
	err := d.saveRecordCovers(t.Context(), domain.Job{ID: "j1", ResourceKind: domain.ResourcePlaylist, ResourceID: "pl.curated"},
		applemusic.ParsedURL{Type: applemusic.TypePlaylist, Storefront: "us", ID: "pl.curated"},
		plResolved, rec, rep, false)
	if err != nil {
		t.Fatalf("saveRecordCovers(playlist) error = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(downloadsDir, "playlists", "Today's Hits", "cover.mp4"))
	if err != nil || !bytes.Equal(got, sqBytes) {
		t.Fatalf("playlist cover.mp4 mismatch (err=%v, len=%d)", err, len(got))
	}
	if rec.cover != domain.CoverOff {
		t.Fatalf("static cover_state = %q, want off", rec.cover)
	}

	// 2. Motion cover failure emits standalone_cover_failed (phase=motion_cover)
	// without failing the run or tainting static cover_state.
	dFail := newTestDownloader(&Downloader{
		cfg: cfg,
		catalog: fakeDownloaderCatalog{
			calls:            &callLog{},
			motionArtworkErr: errors.New("amp-api unavailable"),
		},
		http:                 srv.Client(),
		standaloneCoverState: newStandaloneCoverState(),
	})
	dFail.cfg.Download.MaxAttempts = 1
	recFail := &coverRecordReporter{}
	repFail := &recordingReporter{}
	alb := applemusic.Collection{ID: "alb-9", Name: "Album", Artist: "Artist", Tracks: []applemusic.Song{{ID: "s1", AlbumID: "alb-9"}}}
	err = dFail.saveRecordCovers(t.Context(), domain.Job{ID: "j2", ResourceKind: domain.ResourceAlbum, ResourceID: "alb-9"},
		applemusic.ParsedURL{Type: applemusic.TypeAlbum, Storefront: "us", ID: "alb-9"},
		albumCollection(alb), recFail, repFail, false)
	if err != nil {
		t.Fatalf("saveRecordCovers(album motion err) returned error %v, want nil", err)
	}
	if recFail.cover != domain.CoverOff {
		t.Fatalf("static cover_state = %q, want off even when motion cover failed", recFail.cover)
	}
	var sawMotionErr bool
	for _, ev := range repFail.events {
		if ev.Type == domain.EventStandaloneCoverFailed && ev.Phase == "motion_cover" {
			sawMotionErr = true
		}
	}
	if !sawMotionErr {
		t.Fatalf("expected standalone_cover_failed event with phase=motion_cover, got %+v", repFail.events)
	}
}
