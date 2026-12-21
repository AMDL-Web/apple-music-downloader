package media

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/subtitles"

	"amdl/internal/config"
	"amdl/internal/mvstream"
)

func TestWriteMVSubtitleSidecarsAndTrackConversion(t *testing.T) {
	t.Parallel()
	tracks := []subtitles.Track{
		{
			Language: "en",
			Name:     "English (CC)",
			Kind:     subtitles.KindCLCP,
			Cues: []subtitles.Cue{
				{Start: 1200 * time.Millisecond, End: 3500 * time.Millisecond, Text: "♪ This ain't for the best ♪"},
			},
		},
		{
			Language: "ja",
			Name:     "Japanese",
			Kind:     subtitles.KindWebVTT,
			Cues: []subtitles.Cue{
				{Start: 1200 * time.Millisecond, End: 3500 * time.Millisecond, Text: "テスト字幕"},
			},
		},
	}

	inputs := toMP4SubtitleInputs(tracks)
	if len(inputs) != 2 || inputs[0].Language != "en" || len(inputs[0].Cues) != 1 || inputs[1].Language != "ja" {
		t.Fatalf("toMP4SubtitleInputs = %+v", inputs)
	}

	dir := t.TempDir()
	videoPath := filepath.Join(dir, "Delicate.mp4")

	// Empty format list writes nothing.
	if err := writeMVSubtitleSidecars(videoPath, tracks, nil); err != nil {
		t.Fatalf("writeMVSubtitleSidecars(empty): %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Delicate.srt")); !os.IsNotExist(err) {
		t.Fatal("expected no sidecar when formats is empty")
	}

	// Both srt and vtt write primary + language-suffixed secondary sidecars
	// with 0644 permissions via unified stageFileAtomic.
	if err := writeMVSubtitleSidecars(videoPath, tracks, []string{"srt", "vtt"}); err != nil {
		t.Fatalf("writeMVSubtitleSidecars(srt,vtt): %v", err)
	}
	srtPath := filepath.Join(dir, "Delicate.srt")
	vttPath := filepath.Join(dir, "Delicate.vtt")
	jaSRTPath := filepath.Join(dir, "Delicate.ja.srt")

	srtRaw, err := os.ReadFile(srtPath)
	if err != nil || !strings.Contains(string(srtRaw), "00:00:01,200 --> 00:00:03,500") || !strings.Contains(string(srtRaw), "This ain't for the best") {
		t.Fatalf("Delicate.srt = (%q, %v)", string(srtRaw), err)
	}
	vttRaw, err := os.ReadFile(vttPath)
	if err != nil || !strings.HasPrefix(string(vttRaw), "WEBVTT") || !strings.Contains(string(vttRaw), "00:00:01.200 --> 00:00:03.500") {
		t.Fatalf("Delicate.vtt = (%q, %v)", string(vttRaw), err)
	}
	jaSRT, err := os.ReadFile(jaSRTPath)
	if err != nil || !strings.Contains(string(jaSRT), "テスト字幕") {
		t.Fatalf("Delicate.ja.srt = (%q, %v)", string(jaSRT), err)
	}

	if runtime.GOOS != "windows" {
		for _, p := range []string{srtPath, vttPath, jaSRTPath} {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatalf("stat %s: %v", p, err)
			}
			if got := fi.Mode().Perm(); got != 0o644 {
				t.Fatalf("%s mode = %04o, want 0644", filepath.Base(p), got)
			}
		}
	}
}

func TestFetchHLSWebVTTTrackUsesUnifiedHTTPRouting(t *testing.T) {
	t.Parallel()

	var segHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/subs.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				"#EXTINF:5.0,",
				"seg0.webvtt",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/seg0.webvtt":
			segHits.Add(1)
			fmt.Fprint(w, "WEBVTT\n\n00:00:01.000 --> 00:00:02.500\nHello routed VTT\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Dedicated foreground HTTPClient attached via mvstream.WithHTTPClient is
	// honored for both playlist and segment fetches.
	var fgTransportHits atomic.Int32
	fgClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			fgTransportHits.Add(1)
			return srv.Client().Transport.RoundTrip(req)
		}),
	}

	d := newTestDownloader(&Downloader{
		cfg:  config.Default(),
		http: srv.Client(),
	})
	cues, err := d.fetchHLSWebVTTTrack(mvstream.WithHTTPClient(t.Context(), fgClient), srv.URL+"/subs.m3u8", nil)
	if err != nil {
		t.Fatalf("fetchHLSWebVTTTrack: %v", err)
	}
	if len(cues) != 1 || cues[0].Text != "Hello routed VTT" {
		t.Fatalf("cues = %+v", cues)
	}
	if segHits.Load() != 1 || fgTransportHits.Load() != 2 {
		t.Fatalf("segHits=%d fgTransportHits=%d, want 1 and 2 (playlist + segment via unified client)", segHits.Load(), fgTransportHits.Load())
	}
}

func TestFetchHLSWebVTTNonRangeSegmentShortReadRetries(t *testing.T) {
	t.Parallel()

	const validVTT = "WEBVTT\n\n00:00:01.000 --> 00:00:02.500\nRetried subtitle\n"
	var segAttempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/subs.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				"#EXTINF:5.0,",
				"seg0.webvtt",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/seg0.webvtt":
			if segAttempts.Add(1) == 1 {
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(validVTT)+64))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("WEBVTT\n"))
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
					}
				}
				return
			}
			fmt.Fprint(w, validVTT)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d := newTestDownloader(&Downloader{
		cfg:  config.Default(),
		http: srv.Client(),
	})
	cues, err := d.fetchHLSWebVTTTrack(t.Context(), srv.URL+"/subs.m3u8", nil)
	if err != nil {
		t.Fatalf("fetchHLSWebVTTTrack short-read retry failed: %v", err)
	}
	if segAttempts.Load() != 2 {
		t.Fatalf("segAttempts = %d, want 2", segAttempts.Load())
	}
	if len(cues) != 1 || cues[0].Text != "Retried subtitle" {
		t.Fatalf("cues = %+v, want Retried subtitle", cues)
	}
}
