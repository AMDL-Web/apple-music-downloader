package app

import (
	"slices"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/subtitles"

	"amdl/internal/mvstream"
	"amdl/internal/playerrpc"
)

func TestVideoSubtitleSessionWebVTTOriginCalibrationAndPreservation(t *testing.T) {
	t.Parallel()
	var s videoSubtitleSession
	s.setTracks([]playerrpc.VideoSubtitleOption{
		{ID: "cc:CC1", Language: "en", Name: "English (CC)", Kind: subtitles.KindCC},
		{ID: "vtt:ja", Language: "ja", Name: "Japanese", Kind: subtitles.KindWebVTT, URI: "https://cdn.example/subs/ja.m3u8"},
	})

	// Uncached WebVTT track returns the resolved URI for asynchronous fetch.
	if cues, uri, ready := s.selectTrack("vtt:ja"); ready || len(cues) != 0 || uri != "https://cdn.example/subs/ja.m3u8" {
		t.Fatalf("uncached selectTrack = (cues:%d uri:%q ready:%v)", len(cues), uri, ready)
	}

	// Fallback when an option encodes the URI directly in the track ID.
	if _, uri, ready := s.selectTrack("vtt:https://cdn.example/subs/en.m3u8"); ready || uri != "https://cdn.example/subs/en.m3u8" {
		t.Fatalf("direct-uri selectTrack = (uri:%q ready:%v)", uri, ready)
	}

	rawSeg := []string{
		"WEBVTT\nX-TIMESTAMP-MAP=MPEGTS:900000,LOCAL:00:00:00.000\n\n00:00:05.000 --> 00:00:08.000\nHello world\n",
	}
	cuesBeforeOrigin, apply := s.storeWebVTT("https://cdn.example/subs/ja.m3u8", rawSeg, "vtt:ja")
	if !apply || len(cuesBeforeOrigin) != 1 || cuesBeforeOrigin[0].Start != 5*time.Second {
		t.Fatalf("initial WebVTT cues = apply:%v cues:%+v", apply, cuesBeforeOrigin)
	}

	// Observing media origin (e.g. 8s presentation offset while MPEGTS map is 10s)
	// re-bases the cached WebVTT cues immediately by +2s.
	rebased, apply := s.onMediaOrigin(8*time.Second, "vtt:ja")
	if !apply || len(rebased) != 1 || rebased[0].Start != 7*time.Second || rebased[0].End != 10*time.Second {
		t.Fatalf("rebased WebVTT cues = apply:%v cues:%+v, want [7s..10s]", apply, rebased)
	}

	// Re-selecting the cached WebVTT track uses the calibrated origin without re-fetching.
	cached, uri, ready := s.selectTrack("vtt:ja")
	if !ready || uri != "" || len(cached) != 1 || cached[0].Start != 7*time.Second {
		t.Fatalf("cached re-select = (ready:%v uri:%q cues:%+v)", ready, uri, cached)
	}

	// Live CC1 captions update only when a cc: track is active.
	cc := []subtitles.Cue{{Start: time.Second, End: 3 * time.Second, Text: "CC line"}}
	if _, apply := s.onLiveCaptions(cc, "vtt:ja"); apply {
		t.Fatal("CC1 update applied while WebVTT track was active")
	}
	if got, apply := s.onLiveCaptions(cc, "cc:CC1"); !apply || len(got) != 1 || got[0].Text != "CC line" {
		t.Fatalf("CC1 active update = apply:%v cues:%+v", apply, got)
	}

	// Switching renditions preserves exact ID match and falls back across cc: tracks.
	if next, ok := s.resolvePreservedActive("vtt:ja"); !ok || next != "vtt:ja" {
		t.Fatalf("preserve exact ID = (%q, %v)", next, ok)
	}
	if next, ok := s.resolvePreservedActive("cc:CC3"); !ok || next != "cc:CC1" {
		t.Fatalf("preserve CC fallback = (%q, %v)", next, ok)
	}
	if next, ok := s.resolvePreservedActive("vtt:missing"); ok || next != "" {
		t.Fatalf("missing track should clear = (%q, %v)", next, ok)
	}
}

func TestVideoTickPolicyMatches50msSubtitlesAnd150msIdle(t *testing.T) {
	t.Parallel()
	if videoSubtitleTick != 50*time.Millisecond {
		t.Fatalf("videoSubtitleTick = %v, want 50ms", videoSubtitleTick)
	}
	var tick uint8
	for i := range 6 {
		if !videoTickShouldPoll(true, &tick) {
			t.Fatalf("active subtitles skipped poll on tick %d", i)
		}
	}
	var polls int
	for range 9 {
		if videoTickShouldPoll(false, &tick) {
			polls++
		}
	}
	if polls != 3 {
		t.Fatalf("idle subtitle polls over 9 ticks = %d, want 3 (150ms cadence)", polls)
	}
}

func TestSplitVideoTargetAndMergeVideoStreams(t *testing.T) {
	t.Parallel()
	if q, id := splitVideoTarget("local"); q != "local" || id != "local" {
		t.Fatalf("splitVideoTarget(local) = (%q, %q)", q, id)
	}
	if q, id := splitVideoTarget("hls:1080-hdr"); q != "" || id != "hls:1080-hdr" {
		t.Fatalf("splitVideoTarget(hls) = (%q, %q)", q, id)
	}
	if q, id := splitVideoTarget("classic:1080p"); q != "" || id != "classic:1080p" {
		t.Fatalf("splitVideoTarget(classic) = (%q, %q)", q, id)
	}
	if q, id := splitVideoTarget("2160p"); q != "2160p" || id != "" {
		t.Fatalf("splitVideoTarget(2160p) = (%q, %q)", q, id)
	}

	existing := []mvstream.StreamOption{
		{ID: "local", Protocol: "local"},
		{ID: "classic:1080p", Protocol: "classic"},
	}
	incoming := []mvstream.StreamOption{
		{ID: "hls:2160", Protocol: "hls"},
		{ID: "hls:1080", Protocol: "hls"},
	}
	merged := mergeVideoStreams(existing, incoming)
	if len(merged) != 4 || merged[0].ID != "local" || merged[1].ID != "hls:2160" || merged[3].ID != "classic:1080p" {
		t.Fatalf("unexpected merged streams: %+v", merged)
	}

	ids := func(opts []mvstream.StreamOption) []string {
		out := make([]string, len(opts))
		for i, o := range opts {
			out[i] = o.ID
		}
		return out
	}

	// Shorter refreshed HLS list must replace stale HLS entries while retaining classic.
	shorter := mergeVideoStreams(
		[]mvstream.StreamOption{
			{ID: "hls:old", Protocol: "hls"},
			{ID: "classic:1080p", Protocol: "classic"},
		},
		[]mvstream.StreamOption{
			{ID: "hls:new", Protocol: "hls"},
		},
	)
	if got, want := ids(shorter), []string{"hls:new", "classic:1080p"}; !slices.Equal(got, want) {
		t.Fatalf("shorter HLS refresh = %v, want %v", got, want)
	}

	// Equal-length HLS refresh must drop expired HLS entries instead of appending them.
	equalLen := mergeVideoStreams(
		[]mvstream.StreamOption{
			{ID: "hls:old-2160", Protocol: "hls"},
			{ID: "hls:old-1080", Protocol: "hls"},
		},
		[]mvstream.StreamOption{
			{ID: "hls:new-2160", Protocol: "hls"},
			{ID: "hls:new-1080", Protocol: "hls"},
		},
	)
	if got, want := ids(equalLen), []string{"hls:new-2160", "hls:new-1080"}; !slices.Equal(got, want) {
		t.Fatalf("equal-length HLS refresh = %v, want %v", got, want)
	}

	// Refreshing HLS with local + classic present keeps local first, replaces old HLS, keeps classic.
	full := mergeVideoStreams(
		[]mvstream.StreamOption{
			{ID: "local", Protocol: "local"},
			{ID: "hls:old-2160", Protocol: "hls"},
			{ID: "hls:old-1080", Protocol: "hls"},
			{ID: "classic:1080p", Protocol: "classic"},
		},
		[]mvstream.StreamOption{
			{ID: "hls:new-1080", Protocol: "hls"},
		},
	)
	if got, want := ids(full), []string{"local", "hls:new-1080", "classic:1080p"}; !slices.Equal(got, want) {
		t.Fatalf("local+hls+classic refresh = %v, want %v", got, want)
	}

	// Non-HLS incoming (e.g. switching to local) preserves existing HLS and classic entries.
	localSwitch := mergeVideoStreams(
		[]mvstream.StreamOption{
			{ID: "local", Protocol: "local"},
			{ID: "hls:cur-1080", Protocol: "hls"},
			{ID: "classic:1080p", Protocol: "classic"},
		},
		[]mvstream.StreamOption{
			{ID: "local", Protocol: "local"},
		},
	)
	if got, want := ids(localSwitch), []string{"local", "hls:cur-1080", "classic:1080p"}; !slices.Equal(got, want) {
		t.Fatalf("local switch preserve = %v, want %v", got, want)
	}
}
