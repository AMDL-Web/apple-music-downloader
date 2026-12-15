//go:build !js

package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestPlaybackRequiresComponentAndOwnedLibrary(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, albums := searchApp(t)
	p := NewPlayback(false)
	a.Player = p
	var queue []listening.Track
	p.Play = func(tracks []listening.Track, index int) {
		queue = tracks
		p.Begin(tracks, listening.Start{Index: index})
	}
	var command listening.Command
	p.Send = func(action string, value float64) {
		command = listening.Command{Action: action, Value: value}
	}
	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	a.OpenAlbum(albums[0])
	page := &a.Store.Search.Album
	page.Status = store.SearchReady
	page.Album = client.Album{ID: albums[0].ID, Title: albums[0].Name, TrackCount: 2, DiscCount: 1, Tracks: []client.AlbumTrack{
		{ID: "101", TrackNumber: 1, DiscNumber: 1, Name: "First track"},
		{ID: "102", TrackNumber: 2, DiscNumber: 1, Name: "Second track"},
	}}
	a.Sync()
	for range 45 {
		tt.Frame()
	}
	r, ok := tt.Find("First track")
	if !ok {
		t.Fatalf("missing album: %v", tt.Texts())
	}
	tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	for _, state := range []struct{ installed, available bool }{{false, true}, {true, false}, {true, true}} {
		p.Installed.Set(state.installed)
		p.Available.Set(state.available)
		tt.Frame()
		if _, ok := tt.Find(locales.PlayerPlay()); ok != (state.installed && state.available) {
			t.Fatalf("play visible=%v for %+v", ok, state)
		}
		if after, ok := tt.Find("First track"); !ok || after != r {
			t.Fatalf("adding the control shifted the title: %v -> %v", r, after)
		}
	}
	if err := tt.Click(locales.PlayerPlay()); err != nil {
		t.Fatal(err)
	}
	if len(queue) != 2 || queue[0].ID != "101" || queue[1].ID != "102" {
		t.Fatalf("album queue: %v", queue)
	}
	p.Update(listening.Status{ID: "101", Playing: true, Duration: 100 * time.Second})
	tt.Frame()
	if err := tt.Click(locales.PlayerPause()); err != nil || command.Action != "pause" {
		t.Fatalf("pause: %v, %v", command, err)
	}
	seek, ok := tt.Find(locales.PlayerSeek())
	if !ok {
		t.Fatal("missing timeline")
	}
	tt.ClickAt(ui.Point{X: seek.X + seek.W/2, Y: seek.Y + seek.H/2})
	if command.Action != "seek" || command.Value < 49 || command.Value > 51 {
		t.Fatalf("seek halfway: %v", command)
	}
	if err := tt.Click(locales.PlayerQueue()); err != nil || !p.expanded.Peek() {
		t.Fatalf("open queue: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	if p.expanded.Peek() || a.Screen != ScreenAlbum {
		t.Fatal("Escape should collapse, not leave the album")
	}
	p.Clear()
	tt.Frame()
	if _, ok := tt.Find(locales.PlayerSeek()); ok {
		t.Fatal("timeline survived stop")
	}
	a.playAlbum(1)
	if len(queue) != 2 || p.Current().ID != "102" || p.State.Peek().Index != 1 {
		t.Fatalf("starting from track 2 lost the beginning: %v, %+v", queue, p.State.Peek())
	}
}
