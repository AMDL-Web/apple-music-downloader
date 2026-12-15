//go:build !js

package ui

import (
	"context"
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/motion"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestPlaybackDeckShowsAlbumVideoInBothLayouts(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenHome
	a.Motion = motion.New(func(fn func()) { fn() }, t.TempDir(), nil)
	defer a.Motion.Close()
	const master = "https://mvod.test/album/master.m3u8"
	video, err := ui.NewVideoPlayer(solidVideo{c: color.RGBA{R: 238, G: 24, B: 32, A: 255}})
	if err != nil {
		t.Fatal(err)
	}
	a.Motion.Seed(master, 2*pageCover, video)
	p := NewPlayback(true)
	a.Player = p
	p.Available.Set(true)
	p.Play = p.Begin
	page := &a.Store.Search.Album
	page.Status = store.SearchReady
	page.Hit = client.SearchHit{Type: "album", ID: "100"}
	page.Album = client.Album{MotionArtworkURL: master, Tracks: []client.AlbumTrack{{ID: "201", Name: "One"}}}
	a.playAlbum(0)
	p.Update(listening.Status{ID: "201", Playing: true, Duration: time.Minute})
	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Advance(time.Second)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		tt.Advance(time.Second)
		bounds, ok := tt.Find(locales.AlbumArtworkLabel())
		if !ok {
			t.Fatal("missing cover")
		}
		px := sampleFlyingCoverCenter(a, tt, bounds)
		if red := px.R > 190 && px.G < 70 && px.B < 80; red != want {
			t.Fatalf("cover at %+v = %v, want video %t", bounds, px, want)
		}
	}
	click(locales.PlayerNow())
	check(true)
	click(locales.PlayerLyrics())
	check(true)
	tt.SetReduceMotion(true)
	check(false)
	tt.SetReduceMotion(false)
	check(true)
	// A playlist's own video must not replace the next song's artwork.
	page.Hit.Type = "playlist"
	page.Album.Tracks[0].ID = "202"
	a.playAlbum(0)
	check(false)
}

func TestPlaybackMotionFollowsOnlyVisibleSong(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenHome
	a.Motion = motion.New(func(fn func()) { fn() }, t.TempDir(), nil)
	defer a.Motion.Close()
	p := NewPlayback(true)
	a.Player = p
	p.Available.Set(true)
	type request struct {
		song string
		ctx  context.Context
	}
	started := make(chan request, 5)
	p.SongMotion = func(ctx context.Context, sf, id string) string {
		started <- request{sf + "/" + id, ctx}
		<-ctx.Done()
		return ""
	}
	p.Begin([]listening.Track{{ID: "101", SongStorefront: "jp"}, {ID: "102", SongStorefront: "jp"}}, listening.Start{})
	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Advance(time.Second)
	tt.SetReduceMotion(true)
	p.expanded.Set(true)
	tt.Advance(time.Second)
	select {
	case r := <-started:
		t.Fatalf("lookup while hidden or reduced: %v", r.song)
	default:
	}
	await := func(want string) context.Context {
		t.Helper()
		select {
		case r := <-started:
			if r.song != want {
				t.Fatalf("lookup %s, want %s", r.song, want)
			}
			return r.ctx
		case <-time.After(2 * time.Second):
			t.Fatalf("no lookup for %s", want)
			return nil
		}
	}
	tt.SetReduceMotion(false)
	tt.Frame()
	first := await("jp/101")
	p.Update(listening.Status{ID: "102", Index: 1, Playing: true})
	tt.Frame()
	second := await("jp/102")
	if first.Err() == nil || second.Err() != nil {
		t.Fatal("changing songs did not replace the previous read")
	}
	p.expanded.Set(false)
	tt.Advance(time.Second)
	if second.Err() == nil {
		t.Fatal("closed player retained a catalog request")
	}
}
