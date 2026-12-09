package ui

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
)

func searchMotionFixture(t *testing.T) (*App, *ui.Tester, []client.SearchHit, []client.SearchHit) {
	t.Helper()
	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.EdgeFades = false
	a.Screen = ScreenHome

	albums := make([]client.SearchHit, 6)
	for i := range albums {
		albums[i] = client.SearchHit{
			Type:        "album",
			ID:          fmt.Sprintf("alb-%d", i+1),
			Name:        fmt.Sprintf("Album Motion %d", i+1),
			ArtistName:  "MyGO!!!!!",
			ReleaseDate: "2024",
			URL:         fmt.Sprintf("https://music.apple.com/jp/album/a/%d", i+1),
			AudioTraits: []string{"lossless"},
			TrackCount:  3,
		}
	}
	songs := make([]client.SearchHit, 8)
	for i := range songs {
		songs[i] = client.SearchHit{
			Type:       "song",
			ID:         fmt.Sprintf("song-%d", i+1),
			Name:       fmt.Sprintf("Song Motion %d", i+1),
			ArtistName: "MyGO!!!!!",
			AlbumName:  "Album Motion 1",
			DurationMS: 210_000,
			URL:        fmt.Sprintf("https://music.apple.com/jp/song/s/%d", i+1),
		}
	}
	artists := []client.SearchHit{
		{Type: "artist", ID: "ar-1", Name: "Artist Motion 1", URL: "https://music.apple.com/jp/artist/1"},
		{Type: "artist", ID: "ar-2", Name: "Artist Motion 2", URL: "https://music.apple.com/jp/artist/2"},
		{Type: "artist", ID: "ar-3", Name: "Artist Motion 3", URL: "https://music.apple.com/jp/artist/3"},
	}

	s := a.Store
	s.SetOmniText("mygo")
	s.WantSearch("mygo")
	s.Search.Term = "mygo"
	s.Search.Status = store.SearchReady
	s.Search.Err = ""
	s.Search.Stale = false
	s.Search.Result = &client.SearchResult{
		Albums:  &client.HitGroup{Items: albums, NextOffset: 0},
		Songs:   &client.HitGroup{Items: songs, NextOffset: 0},
		Artists: &client.HitGroup{Items: artists, NextOffset: 0},
	}

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	return a, tt, albums, songs
}

func assertTilesOneRowNoOverlap(t *testing.T, tt *ui.Tester, names []string, stage string) {
	t.Helper()
	if len(names) == 0 {
		return
	}
	var rects []ui.Rect
	for _, name := range names {
		r, ok := tt.Find(name)
		if !ok {
			t.Fatalf("%s: missing tile %q (texts=%q)", stage, name, tt.Texts())
		}
		rects = append(rects, r)
	}
	rowY := rects[0].Y
	for i := 1; i < len(rects); i++ {
		if math.Abs(float64(rects[i].Y-rowY)) > 1.5 {
			t.Fatalf("%s: tile %q wrapped onto another row (y=%.1f vs row0=%.1f)", stage, names[i], rects[i].Y, rowY)
		}
		if rects[i-1].X+rects[i-1].W > rects[i].X+1.5 {
			t.Fatalf("%s: tiles %q and %q overlap horizontally (prev right=%.1f > next left=%.1f)",
				stage, names[i-1], names[i], rects[i-1].X+rects[i-1].W, rects[i].X)
		}
	}
}

// Regression test for Overview <-> single-group search tab transitions:
//   - switching from 5-column Overview to a 6-card snug Albums tab must keep
//     all 6 tiles on one row with zero horizontal overlap or wrap-and-fly jump,
//     and immediately unmount outgoing Songs/Artists content with zero ghosting;
//   - switching back from 6-card Albums to 5-column Overview must never let
//     enlarged covers overlap horizontally mid-transition.
func TestSearchOverviewTabSwitchNoWrapOrOverlap(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, albums, songs := searchMotionFixture(t)
	all6 := make([]string, len(albums))
	for i, h := range albums {
		all6[i] = h.Name
	}

	// Overview -> Albums (snug 6-up single row).
	if err := tt.Click("Albums"); err != nil {
		t.Fatalf("click Albums: %v", err)
	}
	if a.searchSlide.slide.dir != 1 {
		t.Fatalf("Overview -> Albums slide dir = %d, want +1", a.searchSlide.slide.dir)
	}
	for frame := range 10 {
		tt.Advance(16 * time.Millisecond)
		if tt.HasText(songs[0].Name) {
			t.Fatalf("frame %d (Overview->Albums): outgoing song %q still visible (double-exposure ghost)", frame, songs[0].Name)
		}
		assertTilesOneRowNoOverlap(t, tt, all6, fmt.Sprintf("Overview->Albums frame %d", frame))
	}

	// Albums -> Overview (back to 5-column single row).
	if err := tt.Click("Overview"); err != nil {
		t.Fatalf("click Overview: %v", err)
	}
	if a.searchSlide.slide.dir != -1 {
		t.Fatalf("Albums -> Overview slide dir = %d, want -1", a.searchSlide.slide.dir)
	}
	first5 := all6[:5]
	for frame := range 10 {
		tt.Advance(16 * time.Millisecond)
		if tt.HasText(all6[5]) {
			t.Fatalf("frame %d (Albums->Overview): 6th album %q lingered as exit ghost", frame, all6[5])
		}
		assertTilesOneRowNoOverlap(t, tt, first5, fmt.Sprintf("Albums->Overview frame %d", frame))
	}
}

// Regression test for dragging the window narrower/wider on Search Overview:
// home must read live page width synchronously on the resize frame without
// one-frame root.Size() lag or lingering Size/Position/Exit tile transitions,
// keeping the overview's album row single-line and clear of the Songs section
// on every intermediate resize step.
func TestSearchOverviewResizeStaysSingleRowWithoutOverlap(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, albums, _ := searchMotionFixture(t)
	// Keep the sidebar open across the narrow range so content width crosses
	// 5 -> 4 -> 3 album columns and 3 -> 2 -> 1 song columns.
	a.openNarrow = true
	a.sig.sidebar.Set(true)
	a.Sync()
	tt.Frame()

	checkStep := func(label string, w float32) {
		tt.Resize(w, 800)
		tt.Advance(16 * time.Millisecond)

		var visible []string
		for _, h := range albums {
			if _, ok := tt.Find(h.Name); ok {
				visible = append(visible, h.Name)
			}
		}
		if len(visible) < 3 {
			t.Fatalf("%s (w=%.0f): expected at least 3 album tiles, found %d", label, w, len(visible))
		}
		assertTilesOneRowNoOverlap(t, tt, visible, fmt.Sprintf("%s w=%.0f", label, w))

		// Album covers must remain cleanly above the Songs heading on every frame.
		firstTile, _ := tt.Find(visible[0])
		if songsHead, ok := tt.Find("See all songs"); ok {
			if firstTile.Y+firstTile.H > songsHead.Y+1 {
				t.Fatalf("%s (w=%.0f): album cover bottom %.1f overlapped Songs head %.1f",
					label, w, firstTile.Y+firstTile.H, songsHead.Y)
			}
		}
	}

	for w := float32(1260); w >= 860; w -= 20 {
		checkStep("narrowing", w)
	}
	for w := float32(880); w <= 1280; w += 20 {
		checkStep("widening", w)
	}
}
