package media

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"
	"amdl/internal/config"
	"amdl/internal/wrapper"
)

func TestFetchSongToDirRejectsInvalidCodecBeforeAcquisition(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := new(Downloader)
	_, err := d.FetchSongToDir(t.Context(), cloudupload.FetchSongRequest{Storefront: "jp", Song: applemusic.Song{ID: "123"}, Dir: dir, Codec: "atmos"})
	if err == nil {
		t.Fatal("accepted unsupported codec")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) > 0 {
		t.Fatalf("%v %v", files, err)
	}
}

func TestFetchSongToDirIsolatedALAC(t *testing.T) {
	t.Parallel()
	packets := [][]byte{buildTestALACEscapePacket(flacEncoderBlockSize, 16, 0, false)}
	wire := buildTestALACFragmentedMP4(t, 44100, 16, [][][]byte{packets})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio-alac-stereo-44100-16\",NAME=\"Lossless\",BIT-DEPTH=16,SAMPLE-RATE=44100\n#EXT-X-STREAM-INF:BANDWIDTH=900000,AUDIO=\"audio-alac-stereo-44100-16\",CODECS=\"alac\"\nmedia.m3u8\n")
		case "/media.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://itunes.apple.com/P000000000/s1/e1/c23\"\n#EXT-X-MAP:URI=\"song.mp4\"\n")
		case "/song.mp4":
			http.ServeContent(w, r, "song.mp4", time.Time{}, bytes.NewReader(wire))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := config.Default()
	untouched := t.TempDir()
	cfg.Download.TempDir, cfg.Download.DownloadsDir = untouched, untouched
	cfg.Download.LosslessFormat = config.LosslessFormatFLAC
	url := srv.URL + "/master.m3u8"
	w := fakeDownloaderWrapper{m3u8: url, keys: func(context.Context, string, []string, bool) error { return nil }, key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
		return noopWrapperDecrypter{}, nil
	}}
	d := newTestDownloader(&Downloader{cfg: cfg, wrapper: w, http: srv.Client()})
	dir := t.TempDir()
	got, err := d.FetchSongToDir(t.Context(), cloudupload.FetchSongRequest{Storefront: "jp", Song: applemusic.Song{ID: "123", Name: "Track", EnhancedHLS: url, DurationInMillis: 93}, Dir: dir, Codec: "alac"})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(got.Path) != dir || got.Codec != "alac" || got.SampleRate != 44100 {
		t.Fatalf("result %+v", got)
	}
	b, err := os.ReadFile(got.Path)
	if err != nil || len(b) < 8 || string(b[4:8]) != "ftyp" {
		t.Fatalf("unexpected M4A output: %d bytes %v", len(b), err)
	}
	if files, err := os.ReadDir(untouched); err != nil || len(files) != 0 {
		t.Fatalf("wrote outside isolated directory: %v %v", files, err)
	}
}
