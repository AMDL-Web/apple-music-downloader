package ui

import (
	"bytes"
	"image"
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
			a.Art = nil // Keep async cover loads out of button pixel comparisons.
			p := NewPlayback()
			a.Player = p
			starts := 0
			p.Play = func(q []listening.Track, start listening.Start) {
				starts++
				p.Begin(q, start)
			}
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
			away := ui.Point{X: 10, Y: 400}
			tt.MoveTo(away)
			tt.Advance(300 * time.Millisecond)
			bounds := image.Rect(int(play.X)-2, int(play.Y)-2, int(play.X+play.W)+2, int(play.Y+play.H)+2)
			rest := captureForPixelCheck(t, tt, bounds)
			tt.MoveTo(play.Center())
			tt.Advance(300 * time.Millisecond)
			hover := captureForPixelCheck(t, tt, bounds)
			tt.ClickAt(play.Center())
			if !p.active() || p.Current().Cover != item.ArtworkURL || !p.State.Peek().Loading {
				t.Fatalf("click did not select %s before network delivery: %+v", item.Name, p.Current())
			}
			run(func() bool { return starts > 0 || a.Store.Notice.Error })
			if !p.active() || a.Screen != ScreenLibrary || a.Store.Search.Album.ID != "" {
				t.Fatalf("play opened a page or failed: screen=%v notice=%v", a.Screen, a.Store.Notice)
			}
			track := p.Current()
			if account := a.appleLibraryAccount(); account == "" || track.Account != account {
				t.Fatalf("direct %s playback account = %q, library = %q", kind, track.Account, account)
			}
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
			type playShots struct {
				playing     bool
				rest, hover *image.RGBA
			}
			var states []playShots
			for i, playing := range []bool{true, false} {
				p.Update(listening.Status{ID: track.ID, Playing: playing, Position: time.Minute})
				tt.MoveTo(away)
				tt.Advance(300 * time.Millisecond)
				awayShot := captureForPixelCheck(t, tt, bounds)
				tt.MoveTo(play.Center())
				tt.Advance(300 * time.Millisecond)
				states = append(states, playShots{playing, awayShot, captureForPixelCheck(t, tt, bounds)})
				tt.ClickAt(play.Center())
				run(func() bool { return starts == i+2 || command != "" || a.Store.Notice.Error })
				if command != "" || starts != i+2 || p.State.Peek().Position != 0 {
					t.Fatalf("expected a fresh start, got starts=%d command=%q", starts, command)
				}
			}
			t.Run("pixels", func(t *testing.T) {
				skipHeadlessPixelProbe(t)
				if bytes.Equal(rest.Pix, hover.Pix) {
					t.Fatal("hover did not reveal the play button")
				}
				for _, state := range states {
					if !bytes.Equal(rest.Pix, state.rest.Pix) {
						t.Errorf("playing=%t: library play control lingered after the pointer left", state.playing)
					}
					if !bytes.Equal(hover.Pix, state.hover.Pix) {
						t.Errorf("playing=%t: playback state changed the library play glyph", state.playing)
					}
				}
			})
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
	p.play([]listening.Track{{ID: "10", Title: "Old"}}, 0)
	p.Update(listening.Status{ID: "10", Playing: true, Position: time.Minute, Repeat: 2, Volume: .4})
	p.Lines.Set([]listening.Line{{}})
	item := domain.AppleLibraryItem{CatalogID: "123", Name: "New - EP", ArtworkURL: "new.jpg"}
	title, _ := appleTileMeta("albums", item)
	a.playApplePage(a.applePage("albums", item))
	if st := p.State.Peek(); !st.Loading || st.Position != 0 || st.Volume != .4 || st.Repeat != 2 ||
		p.Current().Title != title || p.Current().Cover != item.ArtworkURL || len(p.Lines.Peek()) != 0 {
		t.Fatalf("expected tile %q while waiting for the album: %+v, %+v", title, p.Current(), st)
	}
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
	if p.Current().ID != "456" || p.cancelPlayRead != nil {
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
	h, from := a.applePage("playlists", domain.AppleLibraryItem{ID: "p.mix", Name: "Mix - Single", CatalogID: "pl.mix", URL: "https://music.apple.com/us/playlist/pl.mix", VersionHash: "v1"})
	want := listening.Origin{Kind: listening.OriginPlaylist, ID: "p.mix", CatalogID: "pl.mix", Version: "v1"}
	a.playApplePage(h, from)
	if p.Current().Title != h.Name {
		t.Fatalf("playlist title was treated as an album: %q", p.Current().Title)
	}
	run(func() bool { return p.cancelPlayRead == nil })
	if p.Current().Origin != want || len(p.original) != 2 || p.original[0].Entry == p.original[1].Entry || p.Current().Title != "First" {
		t.Fatalf("playlist: %+v, notice: %v", p.original, a.Store.Notice)
	}
}

func TestLibraryPlayCanPauseResumeAndStopBeforeDelivery(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/albums/123": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.Album{Tracks: []client.AlbumTrack{{ID: "42", Name: "First"}}})
		},
	})
	run(func() bool { return a.Store.Loaded })
	p := NewPlayback()
	a.Player = p
	p.Available.Set(true)
	p.Play = p.Begin
	h := client.SearchHit{Type: "album", ID: "123", Name: "Collection - Single", ArtworkURL: "cover"}
	a.playApplePage(h, store.PageSource{})
	p.toggle()
	if p.Playing() || p.cancelPlayRead != nil || p.Current().Cover != h.ArtworkURL {
		t.Fatal("pending pause should keep the selection but cancel its start")
	}
	p.toggle()
	if p.Current().Title != "Collection" {
		t.Fatalf("resumed preview restored the raw album title: %q", p.Current().Title)
	}
	run(func() bool { return p.cancelPlayRead == nil })
	if p.Current().ID != "42" || !p.Playing() {
		t.Fatal("resume did not resolve the selected album")
	}
	a.playApplePage(h, store.PageSource{})
	p.Clear()
	if p.active() || p.resumePage != nil || p.cancelPlayRead != nil {
		t.Fatal("stop left a deferred start behind")
	}
	a.playApplePage(h, store.PageSource{})
	a.Store.Library.AppleAccount = "another"
	run(func() bool { return p.cancelPlayRead == nil })
	if p.active() {
		t.Fatal("old account's read survived switching accounts")
	}
}

func TestEmptyLibraryPlayDoesNotRevivePreviousSong(t *testing.T) {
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
	run(func() bool { return p.cancelPlayRead == nil })
	if p.active() || p.Playing() || p.State.Peek().Loading || !a.Store.Notice.Error {
		t.Fatalf("empty album left playback active or failed silently: %+v, %+v", p.Current(), a.Store.Notice)
	}
}
