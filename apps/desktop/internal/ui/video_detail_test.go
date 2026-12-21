package ui

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestMixedVideoQueueKeepsDragPitchAndFileColumn(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	a.Store.ApplySnapshot(client.DownloadList{})
	now := time.Now()
	rows := []store.Record{
		{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "album"}, Name: "Audio release", By: "Artist", ActivityAt: now,
			Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 9, TracksWanted: 9}},
		{Ref: domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: "video"}, Name: "Music film", By: "Artist", ActivityAt: now.Add(-time.Minute),
			Rollup:     domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
			DurationMS: 198000, VideoFile: &domain.VideoFileSpec{QualityLabel: "720p", Codec: "h264", FileSize: 10000000}},
	}
	a.Store.SeedQueue(rows)
	tt := stillTester(a.View, 1280, 900)
	album := videoBounds(t, tt, rows[0].Name)
	video := videoBounds(t, tt, rows[1].Name)
	if video.X != album.X || video.Y-album.Y != queueRow || video.H != album.H {
		t.Fatalf("mixed rows broke drag geometry: album=%+v video=%+v", album, video)
	}
	text := strings.Join(tt.Texts(), "|")
	if !strings.Contains(text, "MV · 3:18") || !strings.Contains(text, "720p · H.264") || strings.Contains(text, "1/1") {
		t.Fatalf("queue did not use the saved file: %s", text)
	}
}

func TestVideoDetailKeepsPosterAndActivityWhenRunChanges(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Settings.HideSidebar = true
	ref := domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: "mv"}
	now := time.Now()
	j := openFixture(a, &store.Job{
		Job: domain.Job{ID: "run", Type: "music-video", ResourceKind: ref.Kind, ResourceID: ref.ID,
			Title: "Video", ArtistName: "Artist", Status: domain.JobRunning, TotalItems: 1},
		Items: []domain.JobItem{{ID: "item", Kind: "music-video", Title: "Redundant item",
			Status: domain.ItemDownloading, DurationMS: 198000, Codec: "h264",
			Progress: domain.ItemProgress{Resolved: true, Download: 0.3}}},
		Activity: []store.Activity{
			{At: now, Text: "Started run"},
			{At: now.Add(-time.Second), Text: "Resolved link"},
			{At: now.Add(-2 * time.Second), Text: "Added to queue"},
		},
	})
	tt := stillTester(a.View, 1048, 800)
	defer tt.Close()

	poster := videoBounds(t, tt, locales.AlbumArtworkLabel())
	if poster.X != 0 || poster.Y != 0 || poster.W < 1000 || poster.H < 250 {
		t.Fatalf("standalone video theater = %+v, want full-bleed from (0,0)", poster)
	}
	check := func(want ...string) {
		t.Helper()
		a.Sync()
		tt.Frame()
		if got := videoBounds(t, tt, locales.AlbumArtworkLabel()); math.Abs(float64(got.X-poster.X)) > 0.5 ||
			math.Abs(float64(got.Y-poster.Y)) > 0.5 ||
			math.Abs(float64(got.W-poster.W)) > 0.5 ||
			math.Abs(float64(got.H-poster.H)) > 0.5 {
			t.Fatalf("status change moved theater poster: got=%+v want=%+v", got, poster)
		}
		if _, ok := tt.Find("Started run"); !ok {
			t.Fatal("activity entry missing after status change")
		}
		text := strings.Join(tt.Texts(), "|")
		if strings.Contains(text, "Redundant item") || !strings.Contains(text, "3:18") {
			t.Fatalf("unexpected single-file header: %s", text)
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Fatalf("missing %q in single-file state: %s", w, text)
			}
		}
	}

	// Running state shows 5-stage mastering pipeline and active download stage.
	check(locales.QueueStatusDownloading(), locales.VideoStageResolve(), locales.VideoStageDownload(), locales.VideoStageDecrypt(), locales.VideoStagePackage(), locales.VideoStageSave())
	// Compact log defaults to 2 visible entries and expands/collapses on click.
	if _, ok := tt.Find("Added to queue"); ok {
		t.Fatal("expected 3rd activity entry collapsed by default")
	}
	if err := tt.Click(locales.VideoLogShowAll(3)); err != nil {
		t.Fatalf("expand activity log: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Added to queue"); !ok {
		t.Fatal("expected all activity entries visible after expand")
	}
	if err := tt.Click(locales.VideoLogCollapse()); err != nil {
		t.Fatalf("collapse activity log: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Added to queue"); ok {
		t.Fatal("expected 3rd activity entry hidden after collapse")
	}

	j.Items[0].Status = domain.ItemDecrypting
	check(locales.QueueStatusDecrypting())

	j.Status, j.Items[0].Status, j.Items[0].Error = domain.JobFailed, domain.ItemFailed, "write failed"
	a.Store.SeedQueue([]store.Record{{Ref: ref, VideoFile: &domain.VideoFileSpec{QualityLabel: "1080p"}}})
	check("write failed", "Added to queue") // auto-expanded on failure
	if _, ok := tt.Find("1080p"); ok {
		t.Fatal("failed attempt borrowed the saved copy's quality")
	}
	videoBounds(t, tt, locales.ActionRetry())

	a.Store.SeedQueue(nil)
	j.Status, j.Items[0].Status, j.Items[0].Error = domain.JobCompleted, domain.ItemCompleted, ""
	j.Items[0].OutputPath = "/videos/Video.m4v"
	check("Video.m4v", "/videos")
	if _, ok := tt.Find(locales.VideoQuality()); ok {
		t.Fatal("invented a resolution before the file summary arrived")
	}
	a.Store.SeedQueue([]store.Record{{Ref: ref, VideoFile: &domain.VideoFileSpec{LastJobID: j.ID, QualityLabel: "720p", Codec: "h264", FileSize: 10000000}}})
	check("720p", "H.264")
	a.Store.SeedQueue([]store.Record{{Ref: ref, VideoFile: &domain.VideoFileSpec{LastJobID: "different", QualityLabel: "1080p"}}})
	check("Video.m4v", "/videos")
	if _, ok := tt.Find("1080p"); ok {
		t.Fatal("historic run borrowed a later copy's quality")
	}
	if _, ok := tt.Find(locales.ActionRetry()); ok {
		t.Fatal("retry still mounted after completion")
	}
}

func TestVideoInCollectionKeepsTrackTableAndSquareCover(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Settings.HideSidebar = true
	j := detailFixture(time.Now())
	j.Items[0].Kind = "music-video"
	j.Items[0].ArtworkURL = j.ArtworkURL
	openFixture(a, j)
	tt := stillTester(a.View, 1048, 800)
	art := videoBounds(t, tt, locales.AlbumArtworkLabel())
	if art.W != art.H {
		t.Fatalf("MV child changed the collection cover: %+v", art)
	}
	first, second := videoBounds(t, tt, j.Items[0].Title), videoBounds(t, tt, j.Items[1].Title)
	if first.Y >= second.Y {
		t.Fatalf("lost track order: %+v, %+v", first, second)
	}
}
