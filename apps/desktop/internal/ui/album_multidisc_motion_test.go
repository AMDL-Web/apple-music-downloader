package ui

import (
	"fmt"
	"math"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func multiDiscFixture() (client.SearchHit, client.Album) {
	tracks := make([]client.AlbumTrack, 0, 20)
	for i := 1; i <= 10; i++ {
		tracks = append(tracks, client.AlbumTrack{
			ID:          fmt.Sprintf("d1-t%d", i),
			DiscNumber:  1,
			TrackNumber: i,
			Name:        fmt.Sprintf("Disc One Track %d", i),
			ArtistName:  "Utada Hikaru",
			DurationMS:  240_000 + i*1000,
		})
	}
	for i := 1; i <= 10; i++ {
		tracks = append(tracks, client.AlbumTrack{
			ID:          fmt.Sprintf("d2-t%d", i),
			DiscNumber:  2,
			TrackNumber: i,
			Name:        fmt.Sprintf("Disc Two Track %d", i),
			ArtistName:  "Utada Hikaru",
			DurationMS:  250_000 + i*1000,
		})
	}
	hit := client.SearchHit{
		Type:        "album",
		ID:          "1736076981",
		Name:        "SCIENCE FICTION",
		URL:         "https://music.apple.com/jp/album/science-fiction/1736076981",
		ArtistName:  "Utada Hikaru",
		ReleaseDate: "2024-04-10",
		Genre:       "J-Pop",
		TrackCount:  len(tracks),
	}
	al := client.Album{
		ID:          hit.ID,
		URL:         hit.URL,
		Title:       hit.Name,
		ArtistName:  hit.ArtistName,
		ReleaseDate: hit.ReleaseDate,
		Genre:       hit.Genre,
		TrackCount:  len(tracks),
		DiscCount:   2,
		Tracks:      tracks,
	}
	return hit, al
}

func TestAlbumMultiDiscRevealSmoothFromSkeleton(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.EdgeFades = false
	a.Screen = ScreenHome

	hit, al := multiDiscFixture()
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	tt.Frame()

	a.OpenAlbum(hit)
	a.Store.Search.Album.Status = store.SearchLoading
	a.Store.Search.Album.Album = client.Album{}
	a.Sync()
	for range 45 {
		tt.Frame()
	}
	if tt.HasText("Disc One Track 1") {
		t.Fatalf("expected skeleton before SearchReady")
	}

	// SearchReady arrives with a 2-disc album.
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = al
	a.Sync()

	// Frame 1 (16ms, inside the 55ms skeleton dissolve delay): disc header
	// stays collapsed (p == 0) so Track 1 enters at the exact single-disc
	// optimistic row origin instead of snapping down 34 DIPs immediately.
	tt.Frame()
	if p := a.discReveal.progress(a.PageMotion); p != 0 {
		t.Fatalf("frame 1 discReveal progress = %.3f, want 0 during dissolve delay", p)
	}
	rStart, ok := tt.Find("Disc One Track 1")
	if !ok {
		t.Fatalf("missing Track 1 on arrival frame 1")
	}

	// Mid-reveal (~144ms after arrival, ~89ms into 280ms expansion): Track 1
	// should be partway through its 34 DIP glide downward.
	for range 8 {
		tt.Frame()
	}
	pMid := a.discReveal.progress(a.PageMotion)
	rMid, ok := tt.Find("Disc One Track 1")
	if !ok {
		t.Fatalf("missing Track 1 mid-reveal")
	}
	if pMid <= 0.1 || pMid >= 0.95 {
		t.Fatalf("expected mid-reveal progress in (0.1, 0.95), got %.3f", pMid)
	}

	// Settle completely (~600ms total).
	for range 30 {
		tt.Frame()
	}
	rSettled, ok := tt.Find("Disc One Track 1")
	if !ok {
		t.Fatalf("missing Track 1 after settle")
	}
	if !tt.HasText("DISC 1") {
		t.Fatalf("missing DISC 1 after settle")
	}
	if !a.discReveal.at.IsZero() {
		t.Fatalf("discReveal did not stop its frame loop after settling")
	}
	totalShift := rSettled.Y - rStart.Y
	midShift := rMid.Y - rStart.Y
	if math.Abs(float64(totalShift-34)) > 1.5 {
		t.Fatalf("total Track 1 shift = %.2f DIPs, want ~34 (start=%.1f settled=%.1f)", totalShift, rStart.Y, rSettled.Y)
	}
	if midShift <= 3 || midShift >= totalShift-3 {
		t.Fatalf("Track 1 did not glide smoothly: start=%.1f mid=%.1f settled=%.1f", rStart.Y, rMid.Y, rSettled.Y)
	}

	// Scrolling down and back to top must NOT re-trigger discReveal.
	if st := a.scrolls["album"]; st != nil {
		st.ScrollTo(0, 600)
		tt.Frame()
		st.ScrollTo(0, 0)
		tt.Frame()
	}
	if !a.discReveal.at.IsZero() || a.discReveal.progress(a.PageMotion) != 1 {
		t.Fatalf("scrolling re-triggered discReveal: at=%v progress=%.3f", a.discReveal.at, a.discReveal.progress(a.PageMotion))
	}

	// Back settles cleanly with zero lingering track texts.
	a.Back()
	for range 40 {
		tt.Frame()
		if a.Screen == ScreenHome && !a.fly.moving {
			break
		}
	}
	if a.Screen != ScreenHome || tt.HasText("Disc One Track 1") {
		t.Fatalf("Back left screen=%v or lingering track text", a.Screen)
	}
}

func TestAlbumMultiDiscRevealSmoothFromJobItems(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.EdgeFades = false
	a.Screen = ScreenQueue

	_, al := multiDiscFixture()
	items := make([]domain.JobItem, len(al.Tracks))
	for i, tr := range al.Tracks {
		items[i] = domain.JobItem{
			ID:         fmt.Sprintf("it-%d", i+1),
			JobID:      "job-md",
			AdamID:     tr.ID,
			Kind:       "song",
			Index:      i + 1,
			Title:      tr.Name,
			Artist:     tr.ArtistName,
			Album:      al.Title,
			DurationMS: tr.DurationMS,
			Status:     domain.ItemCompleted,
		}
	}
	j := domain.Job{
		ID:             "job-md",
		Type:           "album",
		Status:         domain.JobCompleted,
		Input:          al.URL,
		ResourceKind:   domain.ResourceAlbum,
		ResourceID:     al.ID,
		Title:          al.Title,
		ArtistName:     al.ArtistName,
		Storefront:     "jp",
		TotalItems:     len(items),
		CompletedItems: len(items),
	}
	a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{j}})
	a.Store.Job(j.ID).Items = items

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	tt.Frame()

	a.OpenJob(j.ID)
	a.Store.Search.Album.Status = store.SearchLoading
	a.Store.Search.Album.Album = client.Album{}
	a.Sync()
	for range 45 {
		tt.Frame()
	}

	rItems, ok := tt.Find("Disc One Track 1")
	if !ok {
		t.Fatalf("missing Track 1 in job items state")
	}

	// Catalog SearchReady arrives: DISC 1 expands smoothly instead of snapping
	// Track 1 down by 34 DIPs in one frame.
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = al
	a.Sync()

	tt.Frame() // Frame 1 (~16ms into 280ms ease-out cubic: ~5.5 DIPs of 34 DIPs)
	rF1, ok := tt.Find("Disc One Track 1")
	if !ok {
		t.Fatalf("missing Track 1 on arrival frame 1")
	}
	if dy := rF1.Y - rItems.Y; dy < 0 || dy > 8.0 {
		t.Fatalf("Track 1 snapped on items->ready frame 1: itemsY=%.1f frame1Y=%.1f (dy=%.2f DIPs, want in [0, 8])", rItems.Y, rF1.Y, dy)
	}

	for range 5 {
		tt.Frame()
	}
	rMid, ok := tt.Find("Disc One Track 1")
	if !ok {
		t.Fatalf("missing Track 1 mid-reveal")
	}

	for range 25 {
		tt.Frame()
	}
	rSettled, ok := tt.Find("Disc One Track 1")
	if !ok {
		t.Fatalf("missing Track 1 after settle")
	}
	totalShift := rSettled.Y - rItems.Y
	midShift := rMid.Y - rItems.Y
	if math.Abs(float64(totalShift-34)) > 1.5 {
		t.Fatalf("items->ready total shift = %.2f DIPs, want ~34", totalShift)
	}
	if midShift <= 3 || midShift >= totalShift-3 {
		t.Fatalf("items->ready did not glide smoothly: items=%.1f mid=%.1f settled=%.1f", rItems.Y, rMid.Y, rSettled.Y)
	}
}

func TestAlbumMultiDiscCachedOpenStartsSettled(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.EdgeFades = false
	a.Screen = ScreenHome

	hit, al := multiDiscFixture()
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	tt.Frame()

	// Cached open: SearchReady is already populated before first album frame.
	a.OpenAlbum(hit)
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = al
	a.Sync()

	var firstY float32
	for frame := range 3 {
		tt.Frame()
		disc, hasDisc := tt.Find("DISC 1")
		track, hasTrack := tt.Find(al.Tracks[0].Name)
		if a.Screen != ScreenAlbum || a.Store.Search.Album.ID != al.ID || !hasDisc || !hasTrack ||
			disc.H <= 0 || track.H <= 0 || track.Y < disc.Y+disc.H {
			t.Fatalf("frame %d: cached album %q missing disc or track: screen=%v disc=%v track=%v", frame, al.ID, a.Screen, disc, track)
		}
		if frame == 0 {
			firstY = track.Y
		} else if abs32(track.Y-firstY) > 0.5 {
			t.Fatalf("frame %d: cached first track shifted from %.1f to %.1f", frame, firstY, track.Y)
		}
		if p := a.discReveal.progress(a.PageMotion); p != 1 || !a.discReveal.at.IsZero() {
			t.Fatalf("frame %d: cached open started discReveal: progress=%.3f start=%v", frame, p, a.discReveal.at)
		}
	}
}

func TestAlbumSingleDiscSkeletonRowGeometryAligned(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.EdgeFades = false
	a.Screen = ScreenHome

	tracks := []client.AlbumTrack{
		{ID: "s-1", DiscNumber: 1, TrackNumber: 1, Name: "Single Disc One", DurationMS: 210_000},
		{ID: "s-2", DiscNumber: 1, TrackNumber: 2, Name: "Single Disc Two", DurationMS: 225_000},
		{ID: "s-3", DiscNumber: 1, TrackNumber: 3, Name: "Single Disc Three", DurationMS: 198_000},
	}
	hit := client.SearchHit{
		Type: "album", ID: "single-1", Name: "Single Disc Album", ArtistName: "MyGO!!!!!",
		URL: "https://music.apple.com/jp/album/x/single-1", TrackCount: len(tracks),
	}
	al := client.Album{
		ID: hit.ID, URL: hit.URL, Title: hit.Name, ArtistName: hit.ArtistName,
		TrackCount: len(tracks), DiscCount: 1, Tracks: tracks,
	}

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	tt.Frame()

	a.OpenAlbum(hit)
	a.Store.Search.Album.Status = store.SearchLoading
	a.Store.Search.Album.Album = client.Album{}
	a.Sync()
	for range 45 {
		tt.Frame()
	}

	// Measure skeleton row 1 and row 2 bar centers in the title column (x=310..420)
	// and verify they match real track row pitch (56 DIPs).
	skelImg := cloneRGBAForTest(testImage(t, tt))
	rowCenterY := func(y0, y1 int) float64 {
		bg := skelImg.RGBAAt(1000, 365)
		var sumWY, sumW float64
		for y := y0; y < y1; y++ {
			for x := 310; x < 420; x++ {
				c := skelImg.RGBAAt(x, y)
				d := absInt(int(c.R)-int(bg.R)) + absInt(int(c.G)-int(bg.G)) + absInt(int(c.B)-int(bg.B))
				if d > 25 {
					sumWY += float64(d * y)
					sumW += float64(d)
				}
			}
		}
		if sumW == 0 {
			return -1
		}
		return sumWY / sumW
	}
	// Row 1 spans y=362..418 (bar at 385..395); row 2 spans y=418..474 (bar at 441..451).
	skelRow1Y := rowCenterY(364, 416)
	skelRow2Y := rowCenterY(420, 472)
	if skelRow1Y < 0 || skelRow2Y < 0 {
		t.Fatalf("failed to locate skeleton rows: row1=%.1f row2=%.1f", skelRow1Y, skelRow2Y)
	}
	if pitch := skelRow2Y - skelRow1Y; math.Abs(pitch-trackRowHeight) > 1.5 {
		t.Fatalf("skeleton row pitch = %.2f DIPs, want %d DIPs", pitch, trackRowHeight)
	}

	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = al
	a.Sync()
	for range 30 {
		tt.Frame()
	}
	if !a.discReveal.at.IsZero() {
		t.Fatalf("single-disc album unexpectedly started discReveal")
	}
	r1, ok1 := tt.Find("Single Disc One")
	r2, ok2 := tt.Find("Single Disc Two")
	if !ok1 || !ok2 {
		t.Fatalf("missing settled tracks: ok1=%v ok2=%v", ok1, ok2)
	}
	realRow1Y := float64(r1.Y + r1.H/2)
	realRow2Y := float64(r2.Y + r2.H/2)
	if dy := math.Abs(realRow1Y - skelRow1Y); dy > 1.0 {
		t.Fatalf("single-disc row 1 shifted from skeleton: skel=%.2f real=%.2f (dy=%.2f DIPs)", skelRow1Y, realRow1Y, dy)
	}
	if dy := math.Abs((realRow2Y - realRow1Y) - (skelRow2Y - skelRow1Y)); dy > 1.0 {
		t.Fatalf("single-disc row pitch shifted from skeleton: skel=%.2f real=%.2f", skelRow2Y-skelRow1Y, realRow2Y-realRow1Y)
	}
}
