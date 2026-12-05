package ui

import (
	"testing"
	"time"

	"amdl/apps/desktop/internal/player"
)

func TestPlaybackOptionalDefaultOffAndSettingsToggle(t *testing.T) {
	t.Parallel()
	s := remoteSettings()
	if s.Playback {
		t.Fatal("default Settings.Playback should be false")
	}
	a, _ := newTestApp(s)
	a.Player = player.New(nil, nil, "", player.Settings{Enabled: false, Volume: 0.8})
	a.Go(ScreenQueue)
	tt := stillTester(a.View, 1280, 800)
	for range 3 {
		tt.Frame()
	}
	if tt.HasText("Not Playing") {
		t.Fatal("player bar should not render when Playback is off")
	}

	// Navigating to Settings -> Playback shows the opt-in toggle.
	a.GoSettings("playback")
	for range 4 {
		tt.Frame()
	}
	if !tt.HasText("Built-in playback") {
		t.Fatalf("Settings -> Playback missing master toggle: %q", tt.Texts())
	}

	// Enabling playback renders the bottom player bar and additional settings.
	a.Settings.Playback = true
	a.Player.ApplySettings(player.Settings{Enabled: true, Online: true, Quality: "hires", Volume: 0.8})
	for range 4 {
		tt.Frame()
	}
	if !tt.HasText("Not Playing") {
		t.Fatalf("player bar did not appear after enabling Playback: %q", tt.Texts())
	}
	if !tt.HasText("Online streaming fallback") || !tt.HasText("Sound Check") {
		t.Fatalf("Playback settings sub-options missing when enabled: %q", tt.Texts())
	}
}

func TestPlaybackBarAndNowPlayingOverlay(t *testing.T) {
	t.Parallel()
	s := remoteSettings()
	s.Playback = true
	a, _ := newTestApp(s)
	pl := player.New(nil, nil, "", player.Settings{Enabled: true, Online: true, Quality: "hires", Volume: 0.8})
	tracks := []player.Track{
		{ID: "1001", Name: "Midnight Resonance", Artist: "Aiko Tanaka", Album: "Neon Echoes", DurationMS: 215000, ArtworkBg: "1e2948"},
		{ID: "1002", Name: "Glass Horizon", Artist: "Aiko Tanaka", Album: "Neon Echoes", DurationMS: 198000, ArtworkBg: "1e2948"},
	}
	lines := []player.LyricLine{
		{AtMS: 5000, EndMS: 12000, Text: "Lights fade across the avenue", Translation: "灯火在街角渐暗"},
		{AtMS: 12000, EndMS: 20000, Text: "Signals humming through the rain", Translation: "信号在雨中低鸣"},
	}
	pl.SetFixture(tracks, 0, &player.Stream{
		Source: "local", Quality: "hires", Codec: "alac", BitDepth: 24, SampleRate: 96000,
	}, lines, true, 14*time.Second, 215*time.Second, true)
	a.Player = pl
	a.Go(ScreenQueue)

	tt := stillTester(a.View, 1280, 800)
	for range 3 {
		tt.Frame()
	}
	if !tt.HasText("Midnight Resonance") || !tt.HasText("Local · Hi-Res") {
		t.Fatalf("player bar missing active track or badge: %q", tt.Texts())
	}

	// Open fullscreen Now Playing overlay on Lyrics tab.
	a.OpenNowPlaying(npPaneLyrics)
	for range 3 {
		tt.Frame()
	}
	if !tt.HasText("Signals humming through the rain") || !tt.HasText("信号在雨中低鸣") {
		t.Fatalf("Now Playing missing synced lyrics or translation: %q", tt.Texts())
	}

	// Clicking a lyric line seeks playback to that line's timestamp.
	if err := tt.Click("Lights fade across the avenue"); err != nil {
		t.Fatalf("click lyric line: %v", err)
	}
	tt.Frame()
	if got := pl.Position(); got != 5*time.Second {
		t.Fatalf("position after lyric click = %v, want 5s", got)
	}

	// Switch to Up Next tab and verify queue track is listed and Clear Up Next works.
	if err := tt.Click("Up Next"); err != nil {
		t.Fatalf("click Up Next tab: %v", err)
	}
	for range 2 {
		tt.Frame()
	}
	if !tt.HasText("Glass Horizon") {
		t.Fatalf("Up Next pane missing queued track: %q", tt.Texts())
	}
	if err := tt.Click("Clear Up Next"); err != nil {
		t.Fatalf("click Clear Up Next: %v", err)
	}
	tt.Frame()
	if len(pl.Queue()) != 1 {
		t.Fatalf("queue length after Clear Up Next = %d, want 1", len(pl.Queue()))
	}

	// Close Now Playing cleanly.
	a.CloseNowPlaying()
	tt.Frame()
	if a.pb.nowPlaying {
		t.Fatal("Now Playing should be closed")
	}
}
