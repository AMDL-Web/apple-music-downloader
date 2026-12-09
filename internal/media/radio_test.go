package media

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/zhaarey/go-mp4tag"
)

type fakeRadioEngine struct {
	station *amcore.RadioStationInfo
	asset   *amcore.RadioAsset
}

func (f *fakeRadioEngine) RadioStation(_ context.Context, _, _, _ string) (*amcore.RadioStationInfo, error) {
	return f.station, nil
}

func (f *fakeRadioEngine) RadioPlayAsset(_ context.Context, _ string, _ map[string]any) (*amcore.RadioAsset, error) {
	return f.asset, nil
}

func (f *fakeRadioEngine) RadioKey(_ context.Context, _, _, _, _, _ string) (*fairplay.Key, error) {
	return nil, nil
}

type fakeRadioWrapper struct {
	fakeDownloaderWrapper
	engine amhelper.RadioEngine
}

func (w fakeRadioWrapper) RadioEngine() amhelper.RadioEngine { return w.engine }

func splitInitAndFirstFragment(t *testing.T, raw []byte) (initBytes, segBytes []byte) {
	t.Helper()
	f, err := mp4ff.DecodeFile(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodeFile: %v", err)
	}
	if f.Init == nil || len(f.Segments) == 0 || len(f.Segments[0].Fragments) == 0 {
		t.Fatalf("expected fragmented MP4 with init and >=1 fragment")
	}
	var initBuf bytes.Buffer
	if err := f.Init.Encode(&initBuf); err != nil {
		t.Fatalf("encode init: %v", err)
	}
	var segBuf bytes.Buffer
	if err := f.Segments[0].Fragments[0].Encode(&segBuf); err != nil {
		t.Fatalf("encode fragment: %v", err)
	}
	return initBuf.Bytes(), segBuf.Bytes()
}

func TestProcessLiveStationCapturesFlattensAndTags(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	raw := fragmentedAAC(t, "1")
	initBytes, segBytes := splitInitAndFirstFragment(t, raw)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=281000,AVERAGE-BANDWIDTH=256000,CODECS=\"mp4a.40.2\",AUDIO=\"audio-stereo-256\"\n" +
				"media.m3u8\n"))
		case "/media.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-VERSION:7\n" +
				"#EXT-X-TARGETDURATION:2\n" +
				"#EXT-X-MEDIA-SEQUENCE:1\n" +
				"#EXT-X-MAP:URI=\"init.mp4\"\n" +
				"#EXTINF:1.0,\n" +
				"seg1.m4s\n" +
				"#EXT-X-ENDLIST\n"))
		case "/init.mp4":
			_, _ = w.Write(initBytes)
		case "/seg1.m4s":
			_, _ = w.Write(segBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.RadioDurationSeconds = 1
	cfg.Download.CheckIntegrity = true
	cfg.Download.EmbedCover = false
	cfg.Download.SavePlaylistCover = false

	engine := &fakeRadioEngine{
		station: &amcore.RadioStationInfo{
			StationID:  "ra.978194965",
			Name:       "Apple Music 1",
			IsLive:     true,
			PlayParams: map[string]any{"id": "ra.978194965", "kind": "radioStation"},
		},
		asset: &amcore.RadioAsset{
			HLSURL: srv.URL + "/master.m3u8",
		},
	}

	d := newTestDownloader(&Downloader{
		cfg:  cfg,
		http: srv.Client(),
		wrapper: fakeRadioWrapper{
			fakeDownloaderWrapper: fakeDownloaderWrapper{status: readyWrapper},
			engine:                engine,
		},
	})

	reporter := &recordingReporter{}
	job := domain.Job{ID: "job-radio-1", Storefront: "us", Input: "https://music.apple.com/us/station/apple-music-1/ra.978194965"}
	parsed := applemusic.ParsedURL{Type: applemusic.TypeStation, Storefront: "us", ID: "ra.978194965"}
	info := applemusic.StationInfo{ID: "ra.978194965", Name: "Apple Music 1", Format: "stream", IsLive: true}

	if err := d.processLiveStation(context.Background(), job, parsed, info, reporter); err != nil {
		t.Fatalf("processLiveStation: %v", err)
	}
	if len(reporter.items) == 0 {
		t.Fatal("no job items recorded")
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemCompleted || final.Codec != "aac" || final.FileSize <= 0 {
		t.Fatalf("unexpected final item: %+v", final)
	}
	outPath := final.OutputPath
	if !strings.Contains(outPath, filepath.Join("stations", "Apple Music 1")) {
		t.Fatalf("OutputPath = %q, want under stations/Apple Music 1", outPath)
	}
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("stat output file %q: %v", outPath, err)
	}
	if err := ammp4.VerifyMP4FileLayout(context.Background(), outPath); err != nil {
		t.Fatalf("VerifyMP4FileLayout: %v", err)
	}
	rawRadio, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read radio output: %v", err)
	}
	radioBoxes, err := readTopLevelMP4Boxes(bytes.NewReader(rawRadio), int64(len(rawRadio)))
	if err != nil {
		t.Fatalf("readTopLevelMP4Boxes: %v", err)
	}
	if len(radioBoxes) < 3 || radioBoxes[0].typ != "ftyp" || radioBoxes[1].typ != "moov" {
		t.Fatalf("live radio output is not faststart: boxes=%+v", radioBoxes)
	}
	mp4f, err := mp4tag.Open(outPath)
	if err != nil {
		t.Fatalf("mp4tag.Open: %v", err)
	}
	tags, err := mp4f.Read()
	_ = mp4f.Close()
	if err != nil {
		t.Fatalf("mp4tag.Read: %v", err)
	}
	if tags.Album != "Apple Music 1" || tags.Artist != applemusic.StationCuratorName || !strings.HasPrefix(tags.Title, "Apple Music 1 (") {
		t.Fatalf("unexpected tags: title=%q album=%q artist=%q", tags.Title, tags.Album, tags.Artist)
	}
}

func TestProcessLiveStationSimulateAndMissingEngine(t *testing.T) {
	t.Parallel()
	parsed := applemusic.ParsedURL{Type: applemusic.TypeStation, Storefront: "us", ID: "ra.978194965"}
	info := applemusic.StationInfo{ID: "ra.978194965", Name: "Apple Music 1", Format: "stream", IsLive: true}

	t.Run("simulate mode completes without engine", func(t *testing.T) {
		cfg := simulateConfig(t)
		cfg.Download.RadioDurationSeconds = 5
		d := newTestDownloader(&Downloader{cfg: cfg})
		reporter := &recordingReporter{}
		if err := d.processLiveStation(context.Background(), domain.Job{ID: "job-sim"}, parsed, info, reporter); err != nil {
			t.Fatalf("processLiveStation simulate: %v", err)
		}
		final := reporter.items[len(reporter.items)-1]
		if final.Status != domain.ItemCompleted || final.OutputPath == "" {
			t.Fatalf("unexpected simulated live item: %+v", final)
		}
	})

	t.Run("missing native engine fails cleanly", func(t *testing.T) {
		cfg := config.Default()
		cfg.Download.DownloadsDir = t.TempDir()
		cfg.Download.TempDir = t.TempDir()
		d := newTestDownloader(&Downloader{cfg: cfg})
		reporter := &recordingReporter{}
		err := d.processLiveStation(context.Background(), domain.Job{ID: "job-no-eng"}, parsed, info, reporter)
		if err == nil || !strings.Contains(err.Error(), "native Apple Music engine") {
			t.Fatalf("err = %v, want missing native engine error", err)
		}
		final := reporter.items[len(reporter.items)-1]
		if final.Status != domain.ItemFailed {
			t.Fatalf("status = %s, want failed", final.Status)
		}
	})
}
