package media

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/subtitles"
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

	// Both srt and vtt write primary + language-suffixed secondary sidecars.
	if err := writeMVSubtitleSidecars(videoPath, tracks, []string{"srt", "vtt"}); err != nil {
		t.Fatalf("writeMVSubtitleSidecars(srt,vtt): %v", err)
	}
	srtRaw, err := os.ReadFile(filepath.Join(dir, "Delicate.srt"))
	if err != nil || !strings.Contains(string(srtRaw), "00:00:01,200 --> 00:00:03,500") || !strings.Contains(string(srtRaw), "This ain't for the best") {
		t.Fatalf("Delicate.srt = (%q, %v)", string(srtRaw), err)
	}
	vttRaw, err := os.ReadFile(filepath.Join(dir, "Delicate.vtt"))
	if err != nil || !strings.HasPrefix(string(vttRaw), "WEBVTT") || !strings.Contains(string(vttRaw), "00:00:01.200 --> 00:00:03.500") {
		t.Fatalf("Delicate.vtt = (%q, %v)", string(vttRaw), err)
	}
	jaSRT, err := os.ReadFile(filepath.Join(dir, "Delicate.ja.srt"))
	if err != nil || !strings.Contains(string(jaSRT), "テスト字幕") {
		t.Fatalf("Delicate.ja.srt = (%q, %v)", string(jaSRT), err)
	}
}
