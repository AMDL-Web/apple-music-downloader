package ui

import (
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func videoBounds(t *testing.T, tt *ui.Tester, label string) ui.Rect {
	t.Helper()
	r, ok := tt.Find(label)
	if !ok {
		t.Fatalf("missing %q in %q", label, tt.Texts())
	}
	return r
}

func checkVideoPoster(t *testing.T, art, timecode, action ui.Rect) {
	t.Helper()
	if math.Abs(float64(art.H-art.W*9/16)) > 1 ||
		timecode.X < art.X+art.W/2 || timecode.X+timecode.W > art.X+art.W ||
		timecode.Y < art.Y+art.H/2 || timecode.Y+timecode.H > art.Y+art.H ||
		action.Y < art.Y+art.H || action.X+action.W > art.X+art.W+1 {
		t.Fatalf("want 16:9 art, time in the lower right and action below: art=%+v time=%+v action=%+v", art, timecode, action)
	}
}

func TestVideoSearchGridGeometryPagingAndKeyboard(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	s := a.Store
	s.SetOmniText("clip")
	s.WantSearch("clip")
	g := &client.HitGroup{NextOffset: 7}
	for i := range 7 {
		g.Items = append(g.Items, client.SearchHit{
			Type: "music-video", ID: fmt.Sprint(100 + i), Name: fmt.Sprintf("Clip %d", i),
			URL:        fmt.Sprintf("https://music.apple.com/jp/music-video/clip/%d", 100+i),
			ArtistName: "Artist", ReleaseDate: "2021-01-01", DurationMS: 198000 + i*1000,
		})
	}
	g.Items[3].Resource = &domain.ResourceMark{Kind: domain.ResourceMusicVideo, ID: "103", State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, File: &domain.VideoFileSpec{QualityLabel: "1080p"}}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{{
		ID: "finished", Type: "music-video", Status: domain.JobCompleted, ResourceKind: domain.ResourceMusicVideo, ResourceID: "103",
	}}})
	s.Search.Result = &client.SearchResult{Term: "clip", MusicVideos: g}
	s.Search.Status = store.SearchReady
	s.FocusGroup("music-videos")
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	a.FocusField()
	tt.Frame()
	first := videoBounds(t, tt, "Clip 0")
	second := videoBounds(t, tt, "Clip 1")
	next := videoBounds(t, tt, "Clip 3")
	if first.Y != second.Y || next.X != first.X || next.Y <= first.Y+first.H || len(s.Search.ShownHits()) != 6 || tt.HasText("Clip 6") {
		t.Fatalf("incorrect 3-column paging: first=%v second=%v next=%v shown=%d", first, second, next, len(s.Search.ShownHits()))
	}
	checkVideoPoster(t, first, videoBounds(t, tt, "3:18"), videoBounds(t, tt, a.tileActionLabel(tileLabelDownload, "Clip 0")))
	checkVideoPoster(t, next, videoBounds(t, tt, "3:21"), videoBounds(t, tt, locales.TileInLibraryOpenLabel()))
	if !tt.HasText("Artist · 1080p") || !tt.HasText("Artist · 2021") {
		t.Fatalf("expected saved file and catalog bylines: %q", tt.Texts())
	}
	for range 2 {
		tt.Key(0, ui.KeyDown)
		tt.Frame()
	}
	if a.searchSel != "music-video:103" {
		t.Fatalf("down selected %q", a.searchSel)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if a.Screen != ScreenAlbum || s.DetailID != "finished" || a.asking != nil {
		t.Fatalf("return on saved video: screen=%v detail=%q asking=%v", a.Screen, s.DetailID, a.asking)
	}
}

func TestVideoLinkPreviewAndHistoricalNavigation(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	s := a.Store
	const url = "https://music.apple.com/jp/music-video/clip/123"
	s.SetOmniText(url)
	l := s.Omni.Links[0]
	l.State = store.LinkReady
	l.Lookup = client.Lookup{Type: "music-video", ID: "123", Title: "A clip", ArtistName: "Artist", DurationMS: 198000,
		Resource: &domain.ResourceMark{Kind: domain.ResourceMusicVideo, ID: "123", State: domain.RecordComplete, TracksWanted: 1, TracksDone: 1, File: &domain.VideoFileSpec{LastJobID: "saved", QualityLabel: "720p"}}}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{{
		ID: "saved", Type: "music-video", Status: domain.JobCompleted, ResourceKind: domain.ResourceMusicVideo, ResourceID: "123",
	}}})
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	art := videoBounds(t, tt, locales.LinkOpen(l.Lookup.Title))
	duration := videoBounds(t, tt, "3:18")
	if !strings.Contains(strings.Join(tt.Texts(), "|"), "720p") {
		t.Fatalf("preview ignored lookup file: %q", tt.Texts())
	}
	if art.W != 96 || art.H != 54 || duration.X < art.X || duration.Y < art.Y || duration.X+duration.W > art.X+art.W || duration.Y+duration.H > art.Y+art.H {
		t.Fatalf("preview=%v duration=%v", art, duration)
	}
	if err := tt.Click(locales.LinkOpenInLibrary(l.Lookup.Title)); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.DetailID != "saved" || a.asking != nil {
		t.Fatalf("saved link failed to open job: %q", s.DetailID)
	}
	videoBounds(t, tt, "720p")
}

func TestVideoActiveMarkDoesNotOpenPreviousFailure(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	next := domain.Job{ID: "new", Type: "music-video", ResourceKind: domain.ResourceMusicVideo, ResourceID: "333", Status: domain.JobRunning}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/downloads/new": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.DownloadDetail{Job: next})
		},
	})
	run(func() bool { return a.Store.Loaded })
	old := next
	old.ID, old.Status = "old", domain.JobFailed
	a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{old}})
	a.actOnVideo(client.SearchHit{Type: "music-video", ID: "333", Resource: &domain.ResourceMark{
		Kind: domain.ResourceMusicVideo, ID: "333", ActiveJobID: next.ID,
	}})
	if a.Store.DetailID == old.ID {
		t.Fatal("active resource opened a cached failed attempt")
	}
	run(func() bool { return a.Store.DetailID == next.ID })
}

func TestVideoLibraryGridUsesLocalFilesAndNoAppleActions(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/library/music-videos": func(w http.ResponseWriter, r *http.Request) {
			items := make([]client.MusicVideoRecord, 30)
			for i := range items {
				items[i].MusicVideo = domain.MusicVideo{ID: fmt.Sprint(123 + i), Name: fmt.Sprintf("Clip %d", i), ArtistName: "Artist", DurationMS: 198000 + i*1000, Rollup: domain.Rollup{State: domain.RecordComplete, TracksWanted: 1, TracksDone: 1}}
			}
			items[0].File = &domain.VideoFileSpec{QualityLabel: "720p", FileSize: 10000000}
			testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{Items: items, Total: len(items)})
		},
	})
	run(func() bool { return a.Store.Loaded })
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click(locales.FieldGroupMusicVideos()); err != nil {
		t.Fatal(err)
	}
	run(func() bool { return a.Store.Library.Videos.Status == store.SearchReady })
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	first := videoBounds(t, tt, "Clip 0")
	checkVideoPoster(t, first, videoBounds(t, tt, "3:18"), videoBounds(t, tt, locales.ActionMoreActions()))
	if _, ok := tt.Find(locales.LibrarySyncNowLabel()); ok || tt.HasText("Clip 29") {
		t.Fatal("local grid mounted Apple sync controls or offscreen rows")
	}
	if !strings.Contains(strings.Join(tt.Texts(), "|"), "Artist · 720p") || !tt.HasText("Artist") {
		t.Fatalf("saved specification or missing-spec byline incorrect: %q", tt.Texts())
	}
	st := a.appleListState("", "music-videos")
	st.ScrollTo(0, st.MaxY())
	tt.Frame()
	videoBounds(t, tt, "Clip 29")
	if err := tt.Click(locales.LibraryFilterDefault()); err != nil {
		t.Fatal(err)
	}
	tt.Type("Clip")
	tt.Advance(350 * time.Millisecond)
	run(func() bool {
		v := &a.Store.Library.Videos
		return v.Query == "Clip" && v.Status == store.SearchReady
	})
	tt.Frame()
	if st.Y() != 0 {
		t.Errorf("new video query kept scroll offset %.1f", st.Y())
	}
	if err := tt.Click(locales.SearchGroupAlbums()); err != nil {
		t.Fatal(err)
	}
	run(func() bool { return a.Store.Library.AppleStatus == store.SearchReady })
	tt.Frame()
	if a.lib.filter != "" || a.Store.Library.Videos.Selected || tt.HasText("Clip 0") {
		t.Fatalf("local search or tiles leaked into account library: %q", tt.Texts())
	}
}
