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

	// Explicit OpenJob must keep the job view even for a partial record, and
	// clicking "Download again" on a completed single-track run must open the
	// replacement confirmation sheet rather than queuing remaining tracks.
	oneJob := domain.Job{
		ID: "j-one-song", Type: "album", Status: domain.JobCompleted,
		Input:        "https://music.apple.com/us/album/orchard-lights/920005",
		ResourceKind: domain.ResourceAlbum, ResourceID: "920005",
		Title: "Orchard Lights", ArtistName: "Harbor", TotalItems: 1, CompletedItems: 1,
	}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{oneJob}})
	a.OpenJob(oneJob.ID)
	run(func() bool { return s.Search.Album.Status == store.SearchReady })
	s.Search.Album.Hit.Resource = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "920005", State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, WantedAll: false}
	tt.Frame()
	if s.Detail() == nil || s.Detail().ID != oneJob.ID {
		t.Errorf("OpenJob did not keep explicit job view open")
	}
	if err := tt.Click("Download Orchard Lights again"); err != nil {
		t.Fatalf("missing Download again on completed job view: %v", err)
	}
	if a.asking == nil || !a.asking.open || a.asking.again != store.MarkDone {
		t.Errorf("completed single-track job Download again did not open replacement sheet: %+v", a.asking)
	}
	a.asking = nil

	// A failed whole-album download started from the album page keeps its detail
	// panel and Retry button open even though MarkOf reads MarkPartial.
	a.OpenAlbum(demoAlbum)
	run(func() bool { return s.Search.Album.Status == store.SearchReady })
	wholeJob := domain.Job{
		ID: "j-whole-fail", Type: "album", Status: domain.JobRunning,
		Input: demoAlbum.URL, ResourceKind: domain.ResourceAlbum, ResourceID: demoAlbum.ID,
		Title: demoAlbum.Name, ArtistName: demoAlbum.ArtistName, TotalItems: 9,
	}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{wholeJob}})
	tt.Frame()
	if s.Detail() == nil || s.Detail().ID != wholeJob.ID {
		t.Fatalf("album page did not follow started whole-album job: %v", s.Detail())
	}
	wholeJob.Status = domain.JobFailed
	wholeJob.CompletedItems, wholeJob.FailedItems = 1, 8
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{wholeJob}})
	s.Search.Album.Hit.Resource = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: demoAlbum.ID, State: domain.RecordPartial, TracksDone: 1, TracksWanted: 9, WantedAll: true}
	tt.Frame()
	if s.Detail() == nil || s.Detail().ID != wholeJob.ID {
		t.Errorf("failed whole-album download lost its detail view: %v", s.Detail())
	}
	if !tt.HasText("Retry") {
		t.Errorf("failed whole-album download lost Retry button: %q", tt.Texts())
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

// Opening an album from Apple Library ignores its saved-song subset count so
// all four hero stats start as "—" and fade in on the exact same SearchReady
// transition timeline.
func TestAppleLibraryAlbumFadesAllFourHeroStatsTogether(t *testing.T) {
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = true
	a.Screen = ScreenLibrary
	s := a.Store
	a.openAppleAlbum(domain.AppleLibraryItem{
		Kind:       "albums",
		ID:         "l.1888043177",
		CatalogID:  "1888043177",
		URL:        "https://music.apple.com/cn/album/oshi-no-ko-vol-3/1888043177",
		Name:       "Oshi No Ko Vol.3",
		ArtistName: "Takuro Iga",
		TrackCount: 1,
	})
	s.Search.Album.Status = store.SearchLoading
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	tt.Advance(800 * time.Millisecond)
	tt.Frame()
	for _, txt := range tt.Texts() {
		if txt == "1" {
			t.Fatalf("Library album leaked subset track count 1 while loading: %q", tt.Texts())
		}
	}

	tracks := make([]client.AlbumTrack, 48)
	for i := range tracks {
		tracks[i] = client.AlbumTrack{ID: fmt.Sprintf("t-%d", i+1), DiscNumber: 1, TrackNumber: i + 1, Name: "Track", DurationMS: 140_000}
	}
	s.Search.Album.Status = store.SearchReady
	s.Search.Album.Album = client.Album{
		ID: "1888043177", Title: "Oshi No Ko Vol.3", ArtistName: "Takuro Iga",
		ReleaseDate: "2026-04-08", Genre: "Anime", TrackCount: 48, DiscCount: 1, Tracks: tracks,
	}
	tt.Frame()
	yearRect, ok1 := tt.Find("2026")
	genreRect, ok2 := tt.Find("Anime")
	lengthRect, ok3 := tt.Find("112")
	tracksLabel, ok4 := tt.Find("TRACKS")
	if !ok1 || !ok2 || !ok3 || !ok4 {
		t.Fatalf("missing stats after SearchReady: %v %v %v %v in %q", ok1, ok2, ok3, ok4, tt.Texts())
	}
	// Avoid matching track #48 in the lower tracklist; locate the TRACKS figure box directly under TRACKS.
	tracksRect := ui.Rect{X: tracksLabel.X, Y: yearRect.Y, W: 44, H: yearRect.H}
	early := cloneRGBAForTest(tt.Image())

	tt.Advance(80 * time.Millisecond)
	tt.Frame()
	mid := cloneRGBAForTest(tt.Image())

	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	settled := tt.Image()

	for name, r := range map[string]ui.Rect{"RELEASED": yearRect, "GENRE": genreRect, "LENGTH": lengthRect, "TRACKS": tracksRect} {
		if regionDiffPixels(early, mid, r) == 0 {
			t.Errorf("%s stat did not start fading in by 80ms", name)
		}
		if regionDiffPixels(mid, settled, r) == 0 {
			t.Errorf("%s stat snapped too early before settling", name)
		}
	}
}

// When opening an album download record that already has job items before
// SearchReady arrives, transitioning from the items tracklist to the ready
// album tracklist must not fade out and fade back in (flicker), and existing
// hero elements (title, artist, quality tag, existing stats) must stay steady
// while only newly resolved fields fade in.
func TestSearchReadyDoesNotFlickerExistingJobTracks(t *testing.T) {
	cases := []struct {
		name      string
		jobStatus domain.JobStatus
		openByJob bool
		items     []domain.JobItem
		tracks    []client.AlbumTrack
		trackFind string
		newTag    string
	}{
		{
			name:      "completed album record",
			jobStatus: domain.JobCompleted,
			items: []domain.JobItem{{
				ID: "item-1", JobID: "j-kao", Index: 1, Title: "Kao", AdamID: "t-1",
				Status: domain.ItemCompleted, DurationMS: 243_000, Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 102_100_000,
			}},
			tracks: []client.AlbumTrack{
				{ID: "t-1", DiscNumber: 1, TrackNumber: 1, Name: "Kao", DurationMS: 243_000},
			},
			trackFind: "alac 24/96 · 102.1 MB",
			newTag:    "E",
		},
		{
			name:      "running album record",
			jobStatus: domain.JobRunning,
			openByJob: true,
			items: []domain.JobItem{
				{
					ID: "item-1", JobID: "j-kao", Index: 1, Title: "Kao", AdamID: "t-1",
					Status: domain.ItemCompleted, DurationMS: 243_000, Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 102_100_000,
				},
				{
					ID: "item-2", JobID: "j-kao", Index: 2, Title: "Kao (Inst.)", AdamID: "t-2",
					Status: domain.ItemQueued, DurationMS: 243_000,
				},
			},
			tracks: []client.AlbumTrack{
				{ID: "t-1", DiscNumber: 1, TrackNumber: 1, Name: "Kao", DurationMS: 243_000},
				{ID: "t-2", DiscNumber: 1, TrackNumber: 2, Name: "Kao (Inst.)", DurationMS: 243_000},
			},
			trackFind: "alac 24/96 · 102.1 MB",
			newTag:    "E",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			a.PageMotion = true
			a.Screen = ScreenAlbum
			s := a.Store
			total := len(tc.tracks)
			h := client.SearchHit{
				Type: "album", ID: "1888043178", Name: "Kao", ArtistName: "Ave Mujica",
				URL: "https://music.apple.com/cn/album/kao/1888043178", TrackCount: total,
				Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "1888043178", State: domain.RecordComplete, TracksDone: 1, TracksWanted: total, WantedAll: true},
			}
			job := domain.Job{
				ID: "j-kao", Type: "album", Status: tc.jobStatus,
				Input: h.URL, ResourceKind: domain.ResourceAlbum, ResourceID: h.ID,
				Title: h.Name, ArtistName: h.ArtistName, TotalItems: total, CompletedItems: 1,
				Storefront: "cn",
			}
			s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{job}})
			s.Job("j-kao").Items = tc.items
			if tc.openByJob {
				a.OpenJob("j-kao")
			} else {
				a.OpenAlbum(h)
			}
			s.Search.Album.Status = store.SearchLoading

			tt := ui.NewTester(a.View, 1280, 800)
			tt.SetScale(1)
			tt.SetDark(true)
			// Settle the initial opening state while SearchLoading (showing items tracklist).
			tt.Advance(800 * time.Millisecond)
			tt.Frame()

			trackRect, ok := tt.Find(tc.trackFind)
			if !ok {
				t.Fatalf("job item subtitle %q missing before SearchReady: %q", tc.trackFind, tt.Texts())
			}
			titleRect, ok1 := tt.Find("Kao")
			artistRect, ok2 := tt.Find("Ave Mujica")
			qualityRect, ok3 := tt.Find("ALAC 24-bit · 96 kHz")
			tracksLabel, ok4 := tt.Find("TRACKS")
			sizeLabel, ok5 := tt.Find("SIZE")
			if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
				t.Fatalf("missing hero elements before SearchReady: %v %v %v %v %v in %q", ok1, ok2, ok3, ok4, ok5, tt.Texts())
			}
			// Locate the TRACKS stat figure directly under the TRACKS label (avoiding track #1 in the tracklist).
			tracksStatRect := ui.Rect{X: tracksLabel.X, Y: sizeLabel.Y + sizeLabel.H + 2, W: 44, H: 26}
			beforeSnap := cloneRGBAForTest(tt.Image())

			s.Search.Album.Status = store.SearchReady
			s.Search.Album.Album = client.Album{
				ID: h.ID, Title: h.Name, ArtistName: h.ArtistName, ReleaseDate: "2025-04-23", Genre: "Anime",
				AudioTraits: []string{"lossless"}, ContentRating: "explicit", TrackCount: total, DiscCount: 1,
				Tracks: tc.tracks,
			}
			// Sample at 60ms (middle of a swapOut/swapIn fade): existing track row and
			// unchanged hero elements must stay completely steady (0 changed pixels).
			tt.Frame()
			tt.Advance(60 * time.Millisecond)
			tt.Frame()
			midSnap := cloneRGBAForTest(tt.Image())

			steadyRegions := map[string]ui.Rect{
				"track row":   trackRect,
				"album title": titleRect,
				"artist":      artistRect,
				"quality tag": qualityRect,
				"TRACKS stat": tracksStatRect,
			}
			for label, r := range steadyRegions {
				if d := regionDiffPixels(beforeSnap, midSnap, r); d != 0 {
					t.Errorf("existing %s flickered/changed pixels (%d) across SearchReady at 60ms", label, d)
				}
			}

			// Verify newly resolved tag still arrives and fades in cleanly.
			newRect, ok := tt.Find(tc.newTag)
			if !ok {
				t.Fatalf("newly resolved tag %q missing after SearchReady: %q", tc.newTag, tt.Texts())
			}
			earlyNew := cloneRGBAForTest(midSnap)
			tt.Advance(500 * time.Millisecond)
			tt.Frame()
			if regionDiffPixels(earlyNew, tt.Image(), newRect) == 0 {
				t.Errorf("newly resolved %q tag snapped immediately instead of fading in", tc.newTag)
			}
		})
	}
}

// When opening an album from Library (growing surface, f.grow == true) and
// SearchReady arrives mid-flight while f.moving is still true (~230ms), the
// backdrop, all four hero stats, newly resolved quality tag, and tracklist must
// fade in smoothly rather than snapping in a single frame, and pressing Back
// mid-fade must settle cleanly with no exit ghosts.
func TestSearchReadyMidFlightFadesBackdropStatsTagsAndTracklist(t *testing.T) {
	a, _ := newTestApp(remoteSettings())
	a.Theme = "light"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.Screen = ScreenLibrary
	s := a.Store
	s.Server.Accounts = []client.Account{{ID: "a1", Region: "cn", Default: true, AppleLibrary: true}}
	s.Library.AppleStatus = store.SearchReady
	s.Library.AppleKind = "albums"
	it := domain.AppleLibraryItem{
		Kind:       "albums",
		ID:         "l.1880587441",
		CatalogID:  "1880587441",
		URL:        "https://music.apple.com/jp/album/imaginary-enoz-featuring-haruhi-ep/1880587441",
		Name:       "Imaginary ENOZ featuring HARUHI - EP",
		ArtistName: "Suzumiya Haruhi",
		TrackCount: 6,
	}
	s.Library.Apple = client.AppleLibraryPage{Items: []domain.AppleLibraryItem{it}}

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(false)
	tt.Frame()

	a.openingFrom(a.appleFrom("albums", it))
	a.openAppleAlbum(it)
	s.Search.Album.Status = store.SearchLoading

	// Two layout frames make f.ready true, then advance ~240ms into the opening
	// grow flight where the card is ~95-98% open and f.moving / f.growing() are
	// still true. FlatBackdrop only skips the CPU glow shader while keeping
	// AnimateColor active, so we toggle it off only on sampled frames.
	tt.Frame()
	tt.Frame()
	for range 5 {
		tt.Advance(40 * time.Millisecond)
	}
	a.FlatBackdrop = false
	tt.Advance(40 * time.Millisecond)
	if !a.fly.moving || !a.fly.growing() {
		t.Fatalf("expected opening grow flight still moving: moving=%v growing=%v q=%v", a.fly.moving, a.fly.growing(), a.fly.q)
	}
	beforeImg := cloneRGBAForTest(tt.Image())

	s.Search.Album.Status = store.SearchReady
	s.Search.Album.Album = client.Album{
		ID:                "1880587441",
		Title:             "Imaginary ENOZ featuring HARUHI - EP",
		ArtistName:        "Suzumiya Haruhi",
		ArtworkBgColor:    "c85a98",
		ArtworkTextColor1: "1a0d16",
		ArtworkTextColor2: "3d1e32",
		ArtworkTextColor3: "6a2d52",
		ArtworkTextColor4: "8a3c6a",
		ReleaseDate:       "2010-02-24",
		Genre:             "Anime",
		AudioTraits:       []string{"lossless"},
		TrackCount:        6,
		DiscCount:         1,
		Tracks: []client.AlbumTrack{
			{ID: "t1", DiscNumber: 1, TrackNumber: 1, Name: "Star way to heaven", DurationMS: 255_000},
			{ID: "t2", DiscNumber: 1, TrackNumber: 2, Name: "Secret of sensation", DurationMS: 209_000},
		},
	}

	// Frame 1 on SearchReady: backdrop and newly entering elements must not snap.
	tt.Advance(16 * time.Millisecond)
	frame1Img := cloneRGBAForTest(tt.Image())

	// Sample mid-transition (~96ms later) when switchIn and AnimateColor are visibly underway.
	a.FlatBackdrop = true
	for range 2 {
		tt.Advance(32 * time.Millisecond)
	}
	a.FlatBackdrop = false
	tt.Advance(32 * time.Millisecond)
	midImg := cloneRGBAForTest(tt.Image())

	// Settle completely.
	a.FlatBackdrop = true
	for range 12 {
		tt.Advance(100 * time.Millisecond)
	}
	a.FlatBackdrop = false
	tt.Frame()
	settledImg := cloneRGBAForTest(tt.Image())
	a.FlatBackdrop = true

	yearRect, ok1 := tt.Find("2010")
	genreRect, ok2 := tt.Find("Anime")
	lengthRect, ok3 := tt.Find("8")
	tracksLabel, ok4 := tt.Find("TRACKS")
	tagRect, ok5 := tt.Find("Lossless")
	trackRect, ok6 := tt.Find("Star way to heaven")
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 {
		t.Fatalf("missing resolved elements after SearchReady: %v %v %v %v %v %v in %q", ok1, ok2, ok3, ok4, ok5, ok6, tt.Texts())
	}
	tracksRect := ui.Rect{X: tracksLabel.X, Y: yearRect.Y, W: 44, H: yearRect.H}

	// Backdrop green channel in the light-disc area should ease gradually rather
	// than jumping straight to settled on frame 1.
	bBefore := int(beforeImg.RGBAAt(520, 90).G)
	bFrame1 := int(frame1Img.RGBAAt(520, 90).G)
	bMid := int(midImg.RGBAAt(520, 90).G)
	bSettled := int(settledImg.RGBAAt(520, 90).G)
	if total := bBefore - bSettled; total < 10 {
		t.Fatalf("backdrop did not visibly tint hero: before=%d settled=%d", bBefore, bSettled)
	} else if bBefore-bFrame1 > total/3 {
		t.Errorf("backdrop snapped on SearchReady frame 1 mid-flight: before=%d frame1=%d settled=%d", bBefore, bFrame1, bSettled)
	}
	if bMid <= bSettled+2 || bMid >= bBefore-2 {
		t.Errorf("backdrop not mid-fade at +96ms: before=%d mid=%d settled=%d", bBefore, bMid, bSettled)
	}

	for name, r := range map[string]ui.Rect{
		"RELEASED":  yearRect,
		"GENRE":     genreRect,
		"LENGTH":    lengthRect,
		"TRACKS":    tracksRect,
		"Lossless":  tagRect,
		"tracklist": trackRect,
	} {
		if regionDiffPixels(frame1Img, midImg, r) == 0 {
			t.Errorf("%s did not begin fading in by +96ms mid-flight", name)
		}
		if regionDiffPixels(midImg, settledImg, r) == 0 {
			t.Errorf("%s snapped immediately instead of continuing to fade after +96ms", name)
		}
	}

	// Pressing Back from the settled growing album page must settle cleanly with
	// no lingering album texts.
	a.Back()
	tt.Frame()
	for range 12 {
		tt.Advance(100 * time.Millisecond)
	}
	if a.Screen != ScreenLibrary || a.fly.moving {
		t.Fatalf("expected clean return to Library after Back: screen=%v moving=%v", a.Screen, a.fly.moving)
	}
	if tt.HasText("Star way to heaven") || tt.HasText("RELEASED") {
		t.Errorf("lingering album text after Back from growing page: %q", tt.Texts())
	}
}

// Mid-flight SearchReady enrichment on a growing album page that already has
// local job items must keep existing tracks steady (no flicker) while newly
// resolved tags still fade in.
func TestSearchReadyMidFlightEnrichmentDoesNotFlickerExistingTracks(t *testing.T) {
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = true
	a.FlatBackdrop = true
	a.Screen = ScreenLibrary
	s := a.Store
	s.Server.Accounts = []client.Account{{ID: "a1", Region: "cn", Default: true, AppleLibrary: true}}
	s.Library.AppleStatus = store.SearchReady
	s.Library.AppleKind = "albums"

	tracks := []client.AlbumTrack{
		{ID: "t-1", DiscNumber: 1, TrackNumber: 1, Name: "Kao", DurationMS: 243_000},
	}
	job := domain.Job{
		ID: "j-kao", Type: "album", Status: domain.JobCompleted,
		Input:        "https://music.apple.com/cn/album/kao/1888043178",
		ResourceKind: domain.ResourceAlbum, ResourceID: "1888043178",
		Title: "Kao", ArtistName: "Ave Mujica", TotalItems: 1, CompletedItems: 1, Storefront: "cn",
	}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{job}})
	s.Job("j-kao").Items = []domain.JobItem{{
		ID: "item-1", JobID: "j-kao", Index: 1, Title: "Kao", AdamID: "t-1",
		Status: domain.ItemCompleted, DurationMS: 243_000, Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 102_100_000,
	}}
	it := domain.AppleLibraryItem{
		Kind: "albums", ID: "l.1888043178", CatalogID: "1888043178",
		URL: job.Input, Name: "Kao", ArtistName: "Ave Mujica", TrackCount: 1,
		Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "1888043178", State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, WantedAll: true},
	}
	s.Library.Apple = client.AppleLibraryPage{Items: []domain.AppleLibraryItem{it}}

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	tt.Frame()

	a.openingFrom(a.appleFrom("albums", it))
	a.openAppleAlbum(it)
	s.Search.Album.Status = store.SearchLoading
	tt.Frame()
	tt.Frame()
	for range 6 {
		tt.Advance(40 * time.Millisecond)
	}
	if !a.fly.moving || !a.fly.growing() {
		t.Fatalf("expected growing flight still active: moving=%v growing=%v", a.fly.moving, a.fly.growing())
	}

	// Deliver SearchReady mid-flight adding Explicit badge while keeping the same track row.
	s.Search.Album.Status = store.SearchReady
	s.Search.Album.Album = client.Album{
		ID: "1888043178", Title: "Kao", ArtistName: "Ave Mujica",
		ReleaseDate: "2025-04-23", Genre: "Anime", AudioTraits: []string{"lossless"},
		ContentRating: "explicit", TrackCount: 1, DiscCount: 1, Tracks: tracks,
	}
	tt.Advance(16 * time.Millisecond)
	frame1Img := cloneRGBAForTest(tt.Image())
	tagRect, ok := tt.Find("E")
	if !ok {
		t.Fatalf("explicit badge missing after mid-flight SearchReady: %q", tt.Texts())
	}

	// At ~64ms into SearchReady (middle of switchOut/switchIn), the existing track
	// row must remain visible (never blanked out), and the new E badge must still
	// be fading in before settling.
	for range 2 {
		tt.Advance(32 * time.Millisecond)
	}
	midImg := cloneRGBAForTest(tt.Image())
	trackRect, ok := tt.Find("alac 24/96 · 102.1 MB")
	if !ok {
		t.Fatalf("existing job track subtitle missing mid-transition: %q", tt.Texts())
	}

	for range 12 {
		tt.Advance(100 * time.Millisecond)
	}
	settledImg := cloneRGBAForTest(tt.Image())

	if regionDiffPixels(frame1Img, settledImg, tagRect) == 0 {
		t.Error("newly resolved E badge snapped immediately on mid-flight SearchReady")
	}
	// Verify the existing track row stayed solid at ~64ms (bright text pixels present).
	brightMid, brightSettled := 0, 0
	for y := int(trackRect.Y); y < int(trackRect.Y+trackRect.H); y++ {
		for x := int(trackRect.X); x < int(trackRect.X+trackRect.W); x++ {
			if midImg.RGBAAt(x, y).R > 110 {
				brightMid++
			}
			if settledImg.RGBAAt(x, y).R > 110 {
				brightSettled++
			}
		}
	}
	if brightSettled == 0 || brightMid < brightSettled*8/10 {
		t.Errorf("existing track row faded/flickered at ~64ms mid-flight: brightMid=%d brightSettled=%d", brightMid, brightSettled)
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
