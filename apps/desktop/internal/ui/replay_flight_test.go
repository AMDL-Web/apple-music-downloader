package ui

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/internal/client"
)

func replayMediaFixture(t *testing.T, kind string) (*App, *ui.Tester, ui.Rect) {
	t.Helper()
	a, tt, _ := replayNavRichFixture(t, nil)
	id := a.activeReplayPeriodID()
	loaded := a.Store.Replay.Periods[id]
	p := *loaded.Data
	// The same album/artist can appear twice, including in a monthly
	// breakdown. Only the item the user actually chose may be hidden.
	list := &client.ReplayView{Name: "top-" + kind + "s"}
	for i := range 12 {
		list.Items = append(list.Items, client.ReplayEntry{Rank: i + 1, Item: client.ReplayMediaRef{ID: "12345", Type: kind + "s", Name: fmt.Sprintf("Choice %d", i), ArtworkURL: fmt.Sprintf("https://example.invalid/cover-%d.png", i)}})
	}
	p.ViewOrder = []string{list.Name}
	if kind == "artist" {
		p.TopArtists = list
	} else {
		p.TopAlbums = list
	}
	loaded.Data = &p
	a.Store.Replay.Periods[id] = loaded
	bumpSignal(a.sig.revReplay)
	tt.Advance(time.Second)
	a.scrollState("replay").ScrollTo(0, 110)
	tt.Frame()
	button, ok := tt.AccessNamed("Choice 2")
	if !ok || button.Bounds.Empty() {
		t.Fatal("missing source")
	}
	return a, tt, button.UnclippedBounds
}

func TestReplayAlbumCoverTravelsFromTheClickedTileAndBack(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, button := replayMediaFixture(t, "album")
	tt.ClickAt(button.Center())
	check := func(back bool) {
		t.Helper()
		for range 6 {
			tt.Frame()
		}
		f := &a.fly
		src := f.src[partCover]
		if !f.moving || f.out != back || f.paired[partCover] != flies || !src.Ok || f.q <= 0 || f.q >= 1 || f.cover.Empty() {
			t.Fatalf("missing album flight, closing %t, moving %t, q %.3f, source %+v, destination %v", back, f.moving, f.q, src.Box, f.cover)
		}
		if src.Box.W != src.Box.H || src.Box.X < button.X || src.Box.X+src.Box.W > button.X+button.W || src.Box.Y < button.Y || src.Box.Y+src.Box.H > button.Y+button.H || src.Art != "https://example.invalid/cover-2.png" {
			t.Fatalf("flight should follow only the chosen cover: button %v, source %v, artwork %q", button, src.Box, src.Art)
		}
		tt.Advance(time.Second)
		if f.moving {
			t.Fatal("album flight never settled")
		}
	}
	check(false)
	a.Back()
	check(true)
	if b, ok := tt.AccessNamed("Choice 2"); !ok || b.UnclippedBounds != button || !a.libraryReplayActive() {
		t.Fatalf("return moved the album: %v -> %v", button, b.UnclippedBounds)
	}
}

func TestReplayArtistAvatarTravelsFromTheClickedTileAndBack(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, button := replayMediaFixture(t, "artist")
	tt.ClickAt(button.Center())
	check := func(back bool) {
		t.Helper()
		for range 6 {
			tt.Frame()
		}
		f := &a.artistFly
		if !f.active() || f.out != back || f.q <= 0 || f.q >= 1 || f.dst.Empty() || f.src.W != f.src.H || f.src.X < button.X || f.src.X+f.src.W > button.X+button.W || f.src.Y < button.Y || f.src.Y+f.src.H > button.Y+button.H {
			t.Fatalf("avatar must follow the clicked portrait: screen %v, q %.3f, closing %t, button %v, source %v, target %v", a.Screen, f.q, back, button, f.src, f.dst)
		}
		tt.Advance(time.Second)
		if f.moving {
			t.Fatal("artist flight never settled")
		}
	}
	check(false)
	if a.Screen != ScreenHome || a.Store.Search.Artist.ID != "12345" || a.Store.Search.Artist.Storefront != "jp" {
		t.Fatal("artist route lost its catalog identity")
	}
	tt.Key(0, ui.KeyEscape)
	check(true)
	if b, ok := tt.AccessNamed("Choice 2"); !ok || b.UnclippedBounds != button || !a.libraryReplayActive() || a.Store.Search.Artist.ID != "" {
		t.Fatalf("return moved the artist: %v -> %v, screen %v", button, b.UnclippedBounds, a.Screen)
	}
}

func TestReplayArtistKeepsItsOriginThroughAlbumDrillIn(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, b := replayMediaFixture(t, "artist")
	tt.ClickAt(b.Center())
	tt.Advance(time.Second)
	a.OpenAlbum(client.SearchHit{Type: "album", ID: "98765", Name: "Record"})
	tt.Advance(time.Second)
	if a.Screen != ScreenAlbum || a.navScreen() != ScreenLibrary {
		t.Fatalf("album lost its Replay route: %v via %v", a.Screen, a.navScreen())
	}
	a.Back()
	tt.Advance(time.Second)
	if a.Screen != ScreenHome || a.Store.Search.Artist.ID != "12345" || !a.artistFly.fromReplay() {
		t.Fatal("album lost the original artist")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(110 * time.Millisecond)
	if !a.artistFly.active() || !a.artistFly.out {
		t.Fatal("missing flight back to the original shelf")
	}
	tt.Advance(time.Second)
	item, ok := tt.AccessNamed("Choice 2")
	if !ok || item.UnclippedBounds != b || !item.Focused || !a.libraryReplayActive() || len(a.navStack) != 0 {
		t.Fatalf("lost the originating artist on keyboard return: %v -> %v, focus %v, screen %v, stack %d", b, item.UnclippedBounds, item.Focused, a.Screen, len(a.navStack))
	}
}

func TestReplayPlaylistTitleMovesTheCoverButKeepsItsOwnFocus(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := replayNavRichFixture(t, nil)
	id := a.activeReplayPeriodID()
	loaded := a.Store.Replay.Periods[id]
	p := *loaded.Data
	p.Playlist = &client.ReplayPlaylistRef{ID: "pl.rp-12345", Title: "My Replay", ArtworkURL: "https://example.invalid/playlist.png"}
	loaded.Data = &p
	a.Store.Replay.Periods[id] = loaded
	bumpSignal(a.sig.revReplay)
	tt.Advance(time.Second)
	st := a.scrollState("replay")
	st.ScrollTo(0, st.MaxY())
	tt.Frame()
	var cover, title ui.Rect
	for _, node := range tt.AccessAll() {
		if node.Name == p.Playlist.Title && node.Focusable {
			if node.Bounds.W == node.Bounds.H {
				cover = node.Bounds
			} else {
				title = node.Bounds
			}
		}
	}
	if cover.Empty() || title.Empty() {
		t.Fatalf("missing playlist cover or title: %v / %v", cover, title)
	}
	tt.ClickAt(title.Center())
	tt.Advance(120 * time.Millisecond)
	if a.fly.paired[partCover] != flies || a.fly.src[partCover].Box != cover {
		t.Fatalf("title should lift the cover %v, got %v", cover, a.fly.src[partCover].Box)
	}
	tt.Advance(time.Second)
	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)
	for _, node := range tt.AccessAll() {
		if node.Focused && node.Bounds == title {
			return
		}
	}
	t.Fatal("keyboard return did not restore the playlist title")
}

// A partially scrolled cover is still clickable. The growing surface must
// start and finish at the viewport, not the hidden edge of its texture.
func TestReplayCroppedCoverStartsWithinTheShelf(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := replayMediaFixture(t, "album")
	sc := a.replay.shelfScrolls["replay-top-albums-strip"]
	if sc == nil || sc.MaxX() < 60 {
		t.Fatal("expected a scrollable album shelf")
	}
	sc.ScrollTo(60, 0)
	tt.Frame()
	item, ok := tt.AccessNamed("Choice 0")
	if !ok || item.Bounds.X-item.UnclippedBounds.X < 45 {
		t.Fatalf("expected partially clipped button, got %v / %v", item.Bounds, item.UnclippedBounds)
	}
	tt.ClickAt(item.Bounds.Center())
	for range 3 {
		tt.Frame()
	}
	f := &a.fly
	src := f.src[partCover].Box
	if !f.growing() || src.X >= item.Bounds.X || f.growFrom.X != item.Bounds.X || f.growFrom.X+f.growFrom.W != src.X+src.W {
		t.Fatalf("left edge popped out of strip: button %v, source %v, growing from %v", item.Bounds, src, f.growFrom)
	}
	if f.clipCover(src, 0, src.W/f.cover.W) == nil || f.clipCover(src, 1, 1) != nil {
		t.Fatal("shelf mask did not release on the way to the detail")
	}
}

func TestReplayArtistReverseAndInterruptionKeepNavigation(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, b := replayMediaFixture(t, "artist")
	tt.ClickAt(b.Center())
	tt.Advance(180 * time.Millisecond)
	if !a.artistFly.active() || a.navScreen() != ScreenLibrary {
		t.Fatalf("portrait left Replay navigation during lift: %v", a.navScreen())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(60 * time.Millisecond)
	if !a.artistFly.active() || !a.artistFly.out {
		t.Fatal("Escape did not reverse the live portrait")
	}
	q := a.artistFly.q
	tt.ClickAt(a.artistFly.src.Center())
	if a.artistFly.out || !a.artistFly.active() || a.Screen != ScreenHome || a.artistFly.q == 0 || abs32(a.artistFly.q-q) > .2 {
		t.Fatalf("reopening reset the portrait: %.3f -> %.3f on %v", q, a.artistFly.q, a.Screen)
	}
	tt.Advance(time.Second)
	if len(a.navStack) != 1 || a.backTo() != ScreenLibrary {
		t.Fatalf("interruption corrupted return route: %+v", a.navStack)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(60 * time.Millisecond)
	a.Go(ScreenQueue)
	tt.Frame()
	a.Go(ScreenHome)
	tt.Advance(time.Second)
	if a.Screen != ScreenHome || a.Store.Search.Artist.ID != "" || a.artistFly.fromReplay() || a.artistFly.moving || len(a.replay.viewports) > 0 {
		t.Fatalf("artist leaked to home: screen %v, target %q, q=%.3f, rows=%d", a.Screen, a.artistFly.from, a.artistFly.q, len(a.replay.viewports))
	}
}

func TestReplayReducedMotionSkipsMediaTravel(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, kind := range []string{"artist", "album"} {
		t.Run(kind, func(t *testing.T) {
			a, tt, b := replayMediaFixture(t, kind)
			tt.SetReduceMotion(true)
			tt.Frame()
			tt.ClickAt(b.Center())
			if a.libraryReplayActive() {
				t.Fatal("reduced motion suppressed navigation")
			}
			for range 14 {
				tt.Frame()
				if a.fly.paired[partCover] == flies || a.fly.growing() || a.artistFly.active() {
					t.Fatalf("%s travelled under Reduce Motion", kind)
				}
			}
			tt.Key(0, ui.KeyEscape)
			tt.Advance(time.Second)
			if !a.libraryReplayActive() {
				t.Fatalf("reduced-motion return went to %v (replay=%v)", a.Screen, a.lib.replay)
			}
		})
	}
}
