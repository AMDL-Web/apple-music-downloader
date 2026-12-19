package ui

import (
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestAppleLibraryPlaysWithoutOpeningDetails(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"albums", "playlists", "songs"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ui.TakeTurn(t)
			a, run := demoApp(t)
			p := NewPlayback()
			a.Player = p
			p.Play = p.Begin
			var command string
			p.Send = func(action string, _ float64) { command = action }
			run(func() bool { return a.Store.Loaded })
			a.Go(ScreenLibrary)
			a.AppleKind(kind)
			tt := stillTester(a.View, 1280, 800)
			defer tt.Close()
			run(func() bool { return a.Store.Library.AppleStatus == store.SearchReady })
			tt.Frame()
			item := a.Store.Library.Apple.Items[0]
			label := locales.PlayerPlayAll()
			if kind == "songs" {
				label = locales.PlayerPlay()
			}
			pointAt(t, tt, item.Name)
			if _, ok := tt.Find(label); ok {
				t.Fatal("play offered without a player backend")
			}
			p.Available.Set(true)
			tt.Frame()
			pointAt(t, tt, item.Name)
			play, ok := tt.Find(label)
			if !ok {
				t.Fatalf("no play button on %s", item.Name)
			}
			if kind != "songs" {
				cover, _ := tt.Find(item.Name)
				if play.Center().X >= cover.Center().X || play.Center().Y <= cover.Center().Y {
					t.Fatalf("play is not in the lower-left corner: %v on %v", play, cover)
				}
			}
			tt.ClickAt(play.Center())
			run(func() bool { return p.active() || a.Store.Notice.Error })
			if !p.active() || a.Screen != ScreenLibrary || a.Store.Search.Album.ID != "" {
				t.Fatalf("play opened a page or failed: screen=%v notice=%v", a.Screen, a.Store.Notice)
			}
			track := p.Current()
			switch kind {
			case "albums":
				if track.Origin.Kind != listening.OriginAlbum || track.AlbumID != item.CatalogID || len(p.original) != item.TrackCount {
					t.Fatalf("album: %+v (%d tracks)", track, len(p.original))
				}
			case "playlists":
				if track.Origin.Kind != listening.OriginPlaylist || track.Origin.ID != item.ID || len(p.original) != item.TrackCount {
					t.Fatalf("library playlist: %+v (%d tracks)", track, len(p.original))
				}
			case "songs":
				if track.ID != item.CatalogID || track.Album != item.AlbumName || len(p.original) != 1 {
					t.Fatalf("song: %+v", track)
				}
			}
			tt.Frame()
			tt.ClickAt(play.Center())
			if command != "pause" {
				t.Fatalf("click on playing item: %q", command)
			}
		})
	}
}

func TestLibraryPlayReadCannotReplaceNewerSelection(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	started, stopped := make(chan struct{}), make(chan struct{})
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/albums/123": func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-r.Context().Done()
			close(stopped)
		},
	})
	run(func() bool { return a.Store.Loaded })
	p := NewPlayback()
	a.Player = p
	p.Available.Set(true)
	p.Play = p.Begin
	a.playApplePage(client.SearchHit{Type: "album", ID: "123"}, store.PageSource{})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("album read did not start")
	}
	p.play([]listening.Track{{ID: "456"}}, 0)
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("new song did not cancel the outstanding read")
	}
	if p.Current().ID != "456" || p.pendingPlay.Peek().ID != "" {
		t.Fatal("new selection lost to the old album")
	}
}

func TestLibraryPlaylistPlayUsesAccountCopyAndSkipsUnplayable(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/playlists/p.mix/tracks": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("account") != "first" {
				http.Error(w, "wrong library account", http.StatusBadRequest)
				return
			}
			testkit.Reply(w, http.StatusOK, client.AppleLibraryTracks{Items: []domain.AppleLibraryTrack{
				{SongID: "i.local"}, {CatalogID: "42", Name: "First"}, {CatalogID: "42", Name: "Again"},
			}})
		},
	})
	run(func() bool { return a.Store.Loaded })
	p := NewPlayback()
	a.Player = p
	p.Available.Set(true)
	p.Play = p.Begin
	a.Store.Library.AppleAccount = "first"
	h, from := a.applePage("playlists", domain.AppleLibraryItem{ID: "p.mix", CatalogID: "pl.mix", URL: "https://music.apple.com/us/playlist/pl.mix", VersionHash: "v1"})
	want := listening.Origin{Kind: listening.OriginPlaylist, ID: "p.mix", CatalogID: "pl.mix", Version: "v1"}
	a.playApplePage(h, from)
	run(func() bool { return p.active() || a.Store.Notice.Error })
	if p.Current().Origin != want || len(p.original) != 2 || p.original[0].Entry == p.original[1].Entry || p.Current().Title != "First" {
		t.Fatalf("playlist: %+v, notice: %v", p.original, a.Store.Notice)
	}
}

func TestEmptyLibraryPlayKeepsCurrentSong(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/albums/123": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.Album{Tracks: []client.AlbumTrack{
				{ID: "11", State: domain.AudioUnavailable}, {ID: "i.local"},
			}})
		},
	})
	run(func() bool { return a.Store.Loaded })
	p := NewPlayback()
	a.Player = p
	p.Available.Set(true)
	p.Play = p.Begin
	p.play([]listening.Track{{ID: "456"}}, 0)
	a.playApplePage(client.SearchHit{Type: "album", ID: "123"}, store.PageSource{})
	run(func() bool { return p.pendingPlay.Peek().ID == "" })
	if p.Current().ID != "456" || !a.Store.Notice.Error {
		t.Fatalf("empty album replaced playback or failed silently: %+v, %+v", p.Current(), a.Store.Notice)
	}
}
