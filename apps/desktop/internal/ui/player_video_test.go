//go:build !js

package ui

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestMusicVideoPlaybackWithoutAudioAddonAndCinemaStage(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, albums := searchApp(t)
	// Installed=false verifies MVs play via MyGo ui/video without the audio add-on.
	p := NewPlayback(false)
	p.Available.Set(true)
	a.Player = p

	var played []listening.Track
	p.Play = func(tracks []listening.Track, start listening.Start) {
		played = tracks
		p.Begin(tracks, start)
		p.VideoQuality.Set("1080p")
		p.VideoQualities.Set([]string{"1080p", "720p"})
	}
	var switchedQuality string
	p.SwitchVideoQuality = func(q string) {
		switchedQuality = q
		p.VideoQuality.Set(q)
	}
	var creditsCalls atomic.Int32
	p.SongCredits = func(_ context.Context, tr listening.Track) listening.Track {
		creditsCalls.Add(1)
		return tr
	}
	var fsToggled int
	p.ToggleFullscreen = func() {
		fsToggled++
		p.Fullscreen.Set(!p.Fullscreen.Peek())
	}
	p.Send = func(string, float64) {}

	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	a.OpenAlbum(albums[0])
	page := &a.Store.Search.Album
	page.Status = store.SearchReady
	page.Album = client.Album{
		ID: albums[0].ID, Title: albums[0].Name, TrackCount: 2, DiscCount: 1,
		Tracks: []client.AlbumTrack{
			{ID: "101", TrackNumber: 1, DiscNumber: 1, Name: "Audio Song", DurationMS: 180000},
			{ID: "1800447875", TrackNumber: 2, DiscNumber: 1, Name: "Shukufuku MV", Kind: "music-video", DurationMS: 198464},
		},
	}
	a.Sync()
	for range 30 {
		tt.Frame()
	}

	// Trigger MV playback through albumQueue -> expands to cinema video stage.
	a.playAlbum(1)
	for range 25 {
		tt.Frame()
		tt.Advance(20 * time.Millisecond)
	}

	if len(played) != 2 || !played[1].IsVideo || played[1].ID != "1800447875" {
		t.Fatalf("played queue = %+v, want MV track at index 1", played)
	}
	if !p.expanded.Peek() {
		t.Fatalf("expected MV playback to expand to video stage")
	}
	if got := creditsCalls.Load(); got != 0 {
		t.Fatalf("SongCredits called %d times for music video, want 0", got)
	}
	if _, ok := tt.Find(locales.PlayerVideoQuality()); !ok {
		t.Fatalf("expected video quality selector button in cinema stage; texts=%v", tt.Texts())
	}

	// Open quality menu and select 720p.
	if err := tt.Click(locales.PlayerVideoQuality()); err != nil {
		t.Fatalf("failed to click video quality selector: %v", err)
	}
	tt.Frame()
	if err := tt.Click("720p"); err != nil {
		t.Fatalf("failed to click 720p quality option: %v; texts=%v", err, tt.Texts())
	}
	tt.Frame()
	if switchedQuality != "720p" {
		t.Fatalf("switchedQuality = %q, want 720p", switchedQuality)
	}

	// Click fullscreen button and verify state toggles.
	if err := tt.Click(locales.PlayerFullscreen()); err != nil {
		t.Fatalf("failed to click fullscreen button: %v; texts=%v", err, tt.Texts())
	}
	tt.Frame()
	if fsToggled != 1 || !p.Fullscreen.Peek() {
		t.Fatalf("fullscreen toggle = (%d, %v), want (1, true)", fsToggled, p.Fullscreen.Peek())
	}

	// Collapse to sidebar mini player and confirm title remains visible.
	p.expanded.Set(false)
	for range 30 {
		tt.Frame()
		tt.Advance(25 * time.Millisecond)
	}
	if _, ok := tt.Find("Shukufuku MV"); !ok {
		t.Fatalf("expected collapsed sidebar mini player showing MV title")
	}
}
