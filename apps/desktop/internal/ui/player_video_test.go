//go:build !js

package ui

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

type wideVideoFrame struct{ image.Image }

func (v wideVideoFrame) Next() (ui.VideoFrame, error) {
	return ui.VideoFrame{Image: v.Image, Duration: time.Minute}, nil
}
func (wideVideoFrame) Rewind() error { return nil }

func TestFloatingVideoCloseKeepsContrastUnderPointer(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := NewPlayback(false)
	white := image.NewGray(image.Rect(0, 0, 48, 20))
	draw.Draw(white, white.Bounds(), image.White, image.Point{}, draw.Src)
	vp, err := ui.NewVideoPlayer(wideVideoFrame{white})
	if err != nil {
		t.Fatal(err)
	}
	defer vp.Close()
	p.Video.Set(vp)
	closed := false
	p.ToggleVideoWindow = func() { closed = true }
	tt := ui.NewTester(p.FloatingVideo, 420, 175)
	defer tt.Close()
	tt.Frame()
	tt.MoveTo(ui.Point{X: 175, Y: 70})
	tt.Advance(time.Second)
	box := videoBounds(t, tt, locales.ActionClose())
	tt.MoveTo(box.Center())
	tt.Advance(time.Second)
	img := tt.Image()
	bright, dark := 0, 0
	for x := int(box.X); x < int(box.X+box.W); x++ {
		for y := int(box.Y); y < int(box.Y+box.H); y++ {
			if img.RGBAAt(x, y).R > 170 {
				bright++
			}
			if img.RGBAAt(x, y).R < 100 {
				dark++
			}
		}
	}
	if bright < 8 || dark < 250 {
		t.Fatalf("close lost contrast over bright video on hover: %d bright, %d dark", bright, dark)
	}
	tt.ClickAt(box.Center())
	if !closed {
		t.Fatal("hovered close did not respond")
	}
}

func TestVideoReturnsToWideMiniPlayer(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := searchApp(t)
	a.PageMotion = true
	p := NewPlayback(false)
	a.Player = p
	frame := image.NewRGBA(image.Rect(0, 0, 48, 20))
	draw.Draw(frame, frame.Bounds(), image.NewUniform(color.RGBA{0, 255, 0, 255}), image.Point{}, draw.Src)
	vp, err := ui.NewVideoPlayer(wideVideoFrame{frame})
	if err != nil {
		t.Fatal(err)
	}
	defer vp.Close()
	p.Begin([]listening.Track{{ID: "42", IsVideo: true, Title: "Wide MV"}}, listening.Start{})
	p.Video.Set(vp)
	p.Update(listening.Status{ID: "42"})
	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	advance := func(n int) {
		for range n {
			tt.Frame()
		}
	}
	advance(32)
	mini := videoBounds(t, tt, locales.PlayerNow())
	p.VideoFloating.Set(true)
	advance(2)
	if tt.Image().RGBAAt(int(mini.Center().X), int(mini.Center().Y)).G > 40 {
		t.Error("sidebar still paints floating video")
	}
	p.VideoFloating.Set(false)
	advance(2)
	if math.Abs(float64(mini.H-mini.W*20/48)) > 1 {
		t.Errorf("48:20 mini video padded to %+v", mini)
	}
	if err := tt.Click(locales.PlayerNow()); err != nil {
		t.Fatal(err)
	}
	advance(32)
	p.VideoFloating.Set(true)
	advance(2)
	if tt.Image().RGBAAt(640, 400).G > 40 {
		t.Error("cinema still paints floating video")
	}
	p.VideoFloating.Set(false)
	advance(2)
	if err := tt.Click(locales.PlayerCollapse()); err != nil {
		t.Fatal(err)
	}
	advance(8)
	img := tt.Image()
	var left, right int
	for x := range img.Bounds().Dx() {
		for y := range img.Bounds().Dy() {
			r, g, b, _ := img.At(x, y).RGBA()
			if g > 60000 && r < 5000 && b < 5000 {
				if right == 0 {
					left = x
				}
				right = x + 1
				break
			}
		}
	}
	if right-left <= int(mini.W) || right-left >= 1279 {
		t.Fatalf("video should be in flight to the mini player, horizontal span %d..%d", left, right)
	}
	advance(24)
	if got := videoBounds(t, tt, locales.PlayerNow()); got != mini || p.present.Peek() {
		t.Fatalf("mini player did not reclaim the video: %+v -> %+v", mini, got)
	}
}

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
		p.VideoQuality.Set("local")
		p.VideoQualities.Set([]string{"local"})
	}
	p.LoadVideoChoices = func() { p.VideoQualities.Set([]string{"local", "1080p", "720p"}) }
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
	if err := tt.Click(locales.PlayerVideoQuality()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(locales.PlayerLocal()); err != nil || switchedQuality != "local" {
		t.Fatalf("switch back to download: selection %q, error %v", switchedQuality, err)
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

func TestStandaloneVideoDetailHeroHasBottomLeftPlayButton(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Settings.HideSidebar = true
	p := NewPlayback(false)
	p.Available.Set(true)
	a.Player = p

	var played []listening.Track
	p.Play = func(tracks []listening.Track, start listening.Start) {
		played = tracks
		p.Begin(tracks, start)
	}
	p.Send = func(string, float64) {}

	ref := domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: "1800448689"}
	openFixture(a, &store.Job{
		Job: domain.Job{
			ID: "job_mv_hero", Type: "music-video", ResourceKind: ref.Kind, ResourceID: ref.ID,
			Title: "夜に駆ける", ArtistName: "YOASOBI", Storefront: "jp",
			Status: domain.JobCompleted, TotalItems: 1,
		},
		Items: []domain.JobItem{{
			ID: "item_mv_1", AdamID: "1800448689", Kind: "music-video",
			Title: "夜に駆ける", Artist: "YOASOBI", Status: domain.ItemCompleted,
			DurationMS: 275734, Codec: "h264", OutputPath: "/videos/Yoru.m4v",
		}},
		Activity: []store.Activity{{At: time.Now(), Text: "Completed"}},
	})
	a.Store.SeedQueue([]store.Record{{
		Ref:       ref,
		VideoFile: &domain.VideoFileSpec{LastJobID: "job_mv_hero", QualityLabel: "1080p", Codec: "h264", FileSize: 194385455},
	}})

	tt := stillTester(detailView(a), 1048, 800)
	defer tt.Close()

	poster := videoBounds(t, tt, locales.AlbumArtworkLabel())
	playBtn := videoBounds(t, tt, locales.PlayerPlay())
	if _, ok := tt.Find(locales.PlayerPlayAll()); ok {
		t.Fatalf("standalone MV detail should not show redundant Play all button in title bar")
	}
	if playBtn.X < poster.X || playBtn.X > poster.X+poster.W/3 ||
		playBtn.Y < poster.Y+poster.H/2 || playBtn.Y+playBtn.H > poster.Y+poster.H {
		t.Fatalf("expected play button anchored at bottom-left of 16:9 poster: poster=%+v play=%+v", poster, playBtn)
	}

	if err := tt.Click(locales.PlayerPlay()); err != nil {
		t.Fatalf("click hero play button: %v", err)
	}
	tt.Frame()
	if len(played) != 1 || !played[0].IsVideo || played[0].ID != "1800448689" {
		t.Fatalf("played = %+v, want single MV 1800448689", played)
	}
	if !p.expanded.Peek() {
		t.Fatalf("expected hero play button to open video cinema stage")
	}
}
