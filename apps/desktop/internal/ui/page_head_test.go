package ui

import (
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// The head's figures stand in four equal columns whatever the state, the
// fourth always the tracks, and the kicker is the type alone.
func TestThePageHeadKeepsItsFourColumnsInEveryState(t *testing.T) {
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	var states [][4]string
	var xs [][4]float32
	look := func(name string, want [4]string) {
		t.Helper()
		tt := stillTester(a.View, 1280, 800)
		tt.Frame()
		var x [4]float32
		for i, w := range want {
			r, ok := tt.Find(w)
			if !ok {
				t.Fatalf("%s: no figure %q in %q", name, w, tt.Texts())
			}
			x[i] = r.X
		}
		for _, text := range tt.Texts() {
			if l := strings.ToLower(text); strings.HasPrefix(l, "album") && strings.Contains(l, "tracks") {
				t.Errorf("%s: the kicker counts the tracks: %q", name, text)
			}
		}
		states, xs = append(states, want), append(xs, x)
	}

	// No download: what the album is.
	a.Go(ScreenQueue)
	a.OpenAlbum(demoAlbum)
	run(func() bool { return s.Search.Album.Status == store.SearchReady })
	look("none", [4]string{"RELEASED", "GENRE", "LENGTH", "TRACKS"})

	// Running: what is live.
	a.Back()
	live := jobOf(s, "", domain.JobRunning)
	if live == nil {
		t.Fatal("the demo has no running download")
	}
	a.OpenJob(live.ID)
	look("running", [4]string{"SIZE", "SPEED", "LEFT", "TRACKS"})

	// Completed: what it made.
	a.Back()
	var done *store.Job
	for _, j := range s.Jobs {
		if j.Status == domain.JobCompleted && j.ResourceKind == domain.ResourceAlbum && j.StartedAt != nil && j.FinishedAt != nil {
			done = j
			break
		}
	}
	if done == nil {
		t.Fatal("the demo has no completed album download")
	}
	a.OpenJob(done.ID)
	look("completed", [4]string{"SIZE", "TOTAL TIME", "REGION", "TRACKS"})

	for i := 1; i < len(xs); i++ {
		if xs[i] != xs[0] {
			t.Errorf("the columns move between states: %v at %v, %v at %v", states[0], xs[0], states[i], xs[i])
		}
	}
}

// A record that is whole with no run of it in the store (the feed lists a
// page of runs) shows the completed figures at once and fills in its size and
// time from the backend, in the same columns.
func TestAWholeRecordWithoutARunReadsItsSizeAndTime(t *testing.T) {
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	done := jobOf(s, "920005", domain.JobCompleted)
	if done == nil {
		t.Fatal("the demo has no finished download of Orchard Lights")
	}
	h := client.SearchHit{Type: "album", ID: "920005", Name: "Orchard Lights", URL: "https://music.apple.com/us/album/orchard-lights/920005"}
	h.Resource = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "920005", State: domain.RecordComplete,
		TracksDone: done.TotalItems, TracksWanted: done.TotalItems, WantedAll: true}
	s.Jobs = nil
	a.OpenAlbum(h)
	run(func() bool { return s.Search.Album.Status == store.SearchReady })
	tt := stillTester(a.View, 1280, 800)
	tt.Frame()
	for _, want := range []string{"SIZE", "TOTAL TIME", "REGION", "TRACKS"} {
		if !tt.HasText(want) {
			t.Fatalf("a whole record's head lacks %q: %q", want, tt.Texts())
		}
	}
	run(func() bool { a.Store.WatchRun(true); return s.Search.Album.Run.OK })
	tt.Frame()
	r := s.Search.Album.Run
	if r.Size <= 0 || r.Took <= 0 {
		t.Fatalf("the read gave size %d, time %v", r.Size, r.Took)
	}
	num, _, _ := strings.Cut(format.Bytes(r.Size), " ")
	if !tt.HasText(num) || !tt.HasText(format.Duration(r.Took)) {
		t.Errorf("the head does not show %s and %s: %q", num, format.Duration(r.Took), tt.Texts())
	}
}

// valueUnder is the text under the figure named name, in its column.
func valueUnder(t *testing.T, tt *ui.Tester, name string) string {
	t.Helper()
	label, ok := tt.Find(name)
	if !ok {
		t.Fatalf("no figure %q in %q", name, tt.Texts())
	}
	for _, text := range tt.Texts() {
		if r, ok := tt.Find(text); ok && r.X == label.X && r.Y > label.Y && r.Y < label.Y+40 {
			return text
		}
	}
	t.Fatalf("nothing under %q", name)
	return ""
}

// A region's name that does not fit its column gives way to its code, in
// every window: the figure's text never runs wider than the column (Texts
// reports the whole string, so the width is measured).
func TestTheRegionFigureFitsItsColumn(t *testing.T) {
	a, _ := newTestApp(remoteSettings())
	for _, page := range []float32{957, 668, 1100, 1500} {
		var v string
		var colW, w float32
		tt := stillTester(func(c *ui.Context) {
			// A page narrower than compactContent is the compact one.
			l := pageHero(page, page < compactContent)
			f := a.regionFigure(c, l, "us")
			size := float32(22)
			if l.compact {
				size = 18
			}
			v = f.value
			w, _ = c.MeasureText(0, ui.Span{Text: v, Font: MonoFont, Size: size, Weight: 600})
			colW = (min(float32(heroBand), l.width) - 3*heroGap) / 4
			ui.Box(c).Size(10, 10)
		}, 1280, 838)
		tt.Frame()
		if w > colW || (v != "United States" && v != "US") {
			t.Errorf("a %v wide page: the region reads %q, %v wide in a column %v wide", page, v, w, colW)
		}
	}
}

// A run that ended shows its share as its tracks figure counts it, whether
// or not its tracks have arrived.
func TestAnEndedRunsPercentIsItsTracksFigure(t *testing.T) {
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	failed := jobOf(s, "920003", domain.JobFailed)
	if failed == nil {
		for _, j := range s.Jobs {
			if j.Status == domain.JobFailed && j.ResourceKind == domain.ResourceAlbum {
				failed = j
				break
			}
		}
	}
	if failed == nil {
		t.Fatal("the demo has no failed album download")
	}
	failed.Items = nil
	failed.TotalItems, failed.CompletedItems, failed.SkippedItems, failed.FailedItems = 10, 8, 0, 2
	a.OpenJob(failed.ID)
	tt := stillTester(a.View, 1189, 838)
	tt.Frame()
	if got := valueUnder(t, tt, "TRACKS"); got != "8 / 10" {
		t.Fatalf("the tracks figure reads %q", got)
	}
	if !tt.HasText("80%") {
		t.Errorf("the share is not 80%% like the tracks figure: %q", tt.Texts())
	}
}

// A record's size and time read for its page are that record's alone: the
// next album opened shows none of them, not even for a frame, before its
// own arrive.
func TestTheNextAlbumShowsNoneOfTheLastOnesFigures(t *testing.T) {
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	s.Search.Album.Run = store.PageRun{Key: "album:920005:8", Size: 572300000, Took: 318 * time.Second, Storefront: "us", OK: true}
	a.OpenAlbum(demoAlbum)
	if r := s.Search.Album.Run; r.Size != 0 || r.Took != 0 || r.Storefront != "" {
		t.Errorf("the page of %s carries the last record's figures: %+v", demoAlbum.Name, r)
	}
}

// When an album's release track count is not yet known (0 on the opening hit),
// TRACKS renders "—" (or "done / —" for a partial download) instead of "0" or
// falling back to the partial count, and updates once SearchReady arrives.
func TestUnknownTrackCountShowsDashUntilSearchReady(t *testing.T) {
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = false
	s := a.Store
	h := client.SearchHit{
		Type:       "album",
		ID:         "1888043177",
		Name:       "Oshi No Ko Vol.3",
		ArtistName: "Takuro Iga",
		URL:        "https://music.apple.com/cn/album/oshi-no-ko-vol-3/1888043177",
	}
	a.OpenAlbum(h)
	s.Search.Album.Status = store.SearchLoading
	tt := stillTester(a.View, 1280, 800)
	tt.Frame()
	dashes := 0
	for _, txt := range tt.Texts() {
		if txt == "0" {
			t.Fatalf("unknown album TRACKS rendered 0 instead of —: %q", tt.Texts())
		}
		if txt == "—" {
			dashes++
		}
	}
	if dashes != 4 {
		t.Fatalf("expected 4 '—' figures (RELEASED/GENRE/LENGTH/TRACKS), got %d in %q", dashes, tt.Texts())
	}

	// Partial record without ReleaseTrackCount should show "1 / —", not "1".
	h.Resource = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: h.ID, State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1}
	a.OpenAlbum(h)
	s.Search.Album.Status = store.SearchLoading
	tt.Frame()
	if got := valueUnder(t, tt, "TRACKS"); got != "1 / —" {
		t.Fatalf("partial unknown album TRACKS before SearchReady = %q, want 1 / —", got)
	}

	tracks := make([]client.AlbumTrack, 48)
	for i := range tracks {
		tracks[i] = client.AlbumTrack{ID: fmt.Sprintf("t-%d", i+1), TrackNumber: i + 1, DiscNumber: 1, Name: "Track", DurationMS: 120_000}
	}
	s.Search.Album.Status = store.SearchReady
	s.Search.Album.Album = client.Album{
		ID: h.ID, Title: h.Name, ArtistName: h.ArtistName, ReleaseDate: "2026-04-08", Genre: "Anime",
		TrackCount: 48, DiscCount: 1, Tracks: tracks,
	}
	tt.Frame()
	if got := valueUnder(t, tt, "TRACKS"); got != "1 / 48" {
		t.Fatalf("partial album TRACKS after SearchReady = %q, want 1 / 48", got)
	}
}

// On SearchReady at rest, newly arriving quality tags, heroStat values, and the
// tracklist fade in smoothly rather than snapping at full opacity on frame 1.
func TestSearchReadyFadesInNewTagsStatsAndTracklist(t *testing.T) {
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = true
	a.Screen = ScreenAlbum
	s := a.Store
	h := client.SearchHit{
		Type: "album", ID: "1888043177", Name: "Oshi No Ko Vol.3", ArtistName: "Takuro Iga",
		URL: "https://music.apple.com/cn/album/oshi-no-ko-vol-3/1888043177", TrackCount: 48,
	}
	a.OpenAlbum(h)
	s.Search.Album.Status = store.SearchLoading
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	// Wait for initial opening flight to settle while SearchLoading (skeleton).
	tt.Advance(800 * time.Millisecond)
	tt.Frame()
	if tt.HasText("Track Title") || tt.HasText("Apple Music did not answer") {
		t.Fatalf("unexpected non-skeleton state before SearchReady: %q", tt.Texts())
	}

	tracks := make([]client.AlbumTrack, 8)
	for i := range tracks {
		tracks[i] = client.AlbumTrack{ID: fmt.Sprintf("t-%d", i+1), TrackNumber: i + 1, DiscNumber: 1, Name: "Track Title", DurationMS: 180_000}
	}
	s.Search.Album.Status = store.SearchReady
	s.Search.Album.Album = client.Album{
		ID: h.ID, Title: h.Name, ArtistName: h.ArtistName, ReleaseDate: "2026-04-08", Genre: "Anime",
		AudioTraits: []string{"lossless"}, TrackCount: 48, DiscCount: 1, Tracks: tracks,
	}
	// Frame 1 on SearchReady: switchIn has a 55ms delay so newly entering
	// elements (Lossless tag, 2026, Anime, 24 min, Track Title) are laid out
	// but still hidden while skeleton/dashes fade out via switchOut.
	tt.Frame()
	tagsRect, ok := tt.Find("Lossless")
	if !ok {
		t.Fatal("Lossless tag missing from layout after SearchReady")
	}
	yearRect, ok := tt.Find("2026")
	if !ok {
		t.Fatal("2026 stat missing from layout after SearchReady")
	}
	trackRect, ok := tt.Find("Track Title")
	if !ok {
		t.Fatal("Track Title missing from layout after SearchReady")
	}
	earlySnap := cloneRGBAForTest(tt.Image())

	// Also verify TRACKS ("48" both before and after SearchReady) did NOT fade out/in.
	tracksRect, ok := tt.Find("48")
	if !ok {
		t.Fatal("48 TRACKS stat missing after SearchReady")
	}

	// After transition completes, all three new regions have visibly faded in,
	// while the unchanged TRACKS region stayed constant.
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	settledImg := tt.Image()

	if regionDiffPixels(earlySnap, settledImg, tagsRect) == 0 {
		t.Error("Lossless tag snapped immediately on SearchReady instead of fading in")
	}
	if regionDiffPixels(earlySnap, settledImg, yearRect) == 0 {
		t.Error("Released year stat snapped immediately on SearchReady instead of fading in")
	}
	if regionDiffPixels(earlySnap, settledImg, trackRect) == 0 {
		t.Error("Tracklist snapped immediately on SearchReady instead of fading in")
	}
	if d := regionDiffPixels(earlySnap, settledImg, tracksRect); d != 0 {
		t.Errorf("unchanged TRACKS stat changed pixels (%d) across SearchReady", d)
	}
}

// When a tag row already exists (e.g. Explicit badge before SearchReady),
// newly added tags (Lossless, Dolby Atmos) fade in individually.
func TestExistingTagRowFadesInNewlyAddedTags(t *testing.T) {
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = true
	a.Screen = ScreenAlbum
	s := a.Store
	h := client.SearchHit{
		Type: "album", ID: "1888043177", Name: "Oshi No Ko Vol.3", ArtistName: "Takuro Iga",
		URL: "https://music.apple.com/cn/album/oshi-no-ko-vol-3/1888043177", ContentRating: "explicit", TrackCount: 8,
	}
	a.OpenAlbum(h)
	s.Search.Album.Status = store.SearchLoading
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	tt.Advance(800 * time.Millisecond)
	tt.Frame()

	s.Search.Album.Status = store.SearchReady
	s.Search.Album.Album = client.Album{
		ID: h.ID, Title: h.Name, ArtistName: h.ArtistName, ReleaseDate: "2026-04-08", Genre: "Anime",
		AudioTraits: []string{"lossless", "atmos"}, ContentRating: "explicit", TrackCount: 8, DiscCount: 1,
		Tracks: []client.AlbumTrack{{ID: "t-1", DiscNumber: 1, TrackNumber: 1, Name: "Track 1", DurationMS: 120_000}},
	}
	tt.Frame()
	atmosRect, ok := tt.Find("Dolby Atmos")
	if !ok {
		t.Fatal("Dolby Atmos tag missing from layout after SearchReady")
	}
	early := cloneRGBAForTest(tt.Image())
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	settled := tt.Image()
	if regionDiffPixels(early, settled, atmosRect) == 0 {
		t.Error("Dolby Atmos tag snapped immediately inside existing tag row")
	}
}

// Pressing Back from a settled album page must not leave extra exit ghosts
// stacked underneath when restFadeTransition turns off during flight.
func TestBackFromRestingAlbumCreatesNoExitGhosts(t *testing.T) {
	a, run := demoApp(t)
	a.PageMotion = true
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenQueue)
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.Frame()
	a.OpenAlbum(demoAlbum)
	run(func() bool { tt.Frame(); return s.Search.Album.Status == store.SearchReady })
	tt.Advance(800 * time.Millisecond)
	tt.Frame()

	a.Back()
	tt.Frame()
	if !a.fly.moving {
		t.Fatal("expected flight to be moving on first Back frame")
	}
	// Advance across the entire flightBack duration; must settle cleanly with no lingering album texts.
	tt.Advance(900 * time.Millisecond)
	tt.Frame()
	if a.Screen != ScreenQueue {
		t.Fatalf("screen after Back = %v, want Queue", a.Screen)
	}
	if tt.HasText("RELEASED") {
		t.Errorf("lingering album stat after Back settled: %q", tt.Texts())
	}
}

// Opening a partial single-track album with TrackCount 0 initially binds the
// completed single-track job; once SearchReady resolves the full album,
// followAlbumJob closes the auto-bound job so the page shows MarkPartial ("1 / 48")
// and "Download the rest", while OpenJob keeps the explicit job detail view.
// Also verifies WithheldCount is not subtracted twice from len(Album.Tracks).
func TestPartialAlbumReevaluatesAutoBoundJobAndWithheldTracksOnSearchReady(t *testing.T) {
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })

	// 1. Single-song partial album (TrackCount 0 at open) re-evaluates on SearchReady.
	done := jobOf(s, "920005", domain.JobCompleted)
	if done == nil {
		t.Fatal("demo has no completed download of 920005")
	}
	h := client.SearchHit{
		Type: "album", ID: "920005", Name: "Orchard Lights",
		URL:      "https://music.apple.com/us/album/orchard-lights/920005",
		Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "920005", State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
	}
	a.OpenAlbum(h)
	run(func() bool { return s.Search.Album.Status == store.SearchReady })
	tt := stillTester(a.View, 1280, 800)
	tt.Frame()
	if s.Detail() != nil {
		t.Errorf("auto-bound single-track job stayed open after SearchReady revealed partial album")
	}
	if !tt.HasText("Download the rest") {
		t.Errorf("expected Download the rest after SearchReady on partial album, got %q", tt.Texts())
	}

	// Explicit OpenJob must keep the job view even for a partial record.
	a.OpenJob(done.ID)
	tt.Frame()
	if s.Detail() == nil || s.Detail().ID != done.ID {
		t.Errorf("OpenJob did not keep explicit job view open")
	}

	// 2. WithheldCount must not be subtracted twice when total comes from len(Album.Tracks).
	h2 := client.SearchHit{
		Type: "album", ID: "withheld-50", Name: "Withheld Album",
		URL: "https://music.apple.com/us/album/withheld/withheld-50",
		Resource: &domain.ResourceMark{
			Kind: domain.ResourceAlbum, ID: "withheld-50", State: domain.RecordComplete,
			TracksDone: 46, TracksWanted: 46, WithheldCount: 2,
		},
	}
	a.OpenAlbum(h2)
	avail := make([]client.AlbumTrack, 48)
	for i := range avail {
		avail[i] = client.AlbumTrack{ID: fmt.Sprintf("w-%d", i+1), DiscNumber: 1, TrackNumber: i + 1, Name: "Track", DurationMS: 100_000}
	}
	s.Search.Album.Status = store.SearchReady
	s.Search.Album.Album = client.Album{ID: h2.ID, Title: h2.Name, TrackCount: 48, DiscCount: 1, Tracks: avail}
	tt.Frame()
	if got := valueUnder(t, tt, "TRACKS"); got != "46 / 48" {
		t.Errorf("TRACKS with 2 withheld of 50 (48 available, 46 done) = %q, want 46 / 48", got)
	}
	if !tt.HasText("Download the rest") {
		t.Errorf("expected Download the rest when 46 of 48 available tracks are done, got %q", tt.Texts())
	}
}

func cloneRGBAForTest(src *image.RGBA) *image.RGBA {
	dst := image.NewRGBA(src.Rect)
	copy(dst.Pix, src.Pix)
	return dst
}

func regionDiffPixels(a, b *image.RGBA, r ui.Rect) int {
	x0, y0 := max(int(r.X)-2, a.Rect.Min.X), max(int(r.Y)-2, a.Rect.Min.Y)
	x1, y1 := min(int(r.X+r.W)+2, a.Rect.Max.X), min(int(r.Y+r.H)+2, a.Rect.Max.Y)
	diffs := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			ca, cb := a.RGBAAt(x, y), b.RGBAAt(x, y)
			if ca != cb {
				diffs++
			}
		}
	}
	return diffs
}
