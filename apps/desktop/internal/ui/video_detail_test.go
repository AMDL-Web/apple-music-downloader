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
	j := openFixture(a, &store.Job{
		Job: domain.Job{ID: "run", Type: "music-video", ResourceKind: ref.Kind, ResourceID: ref.ID,
			Title: "Video", ArtistName: "Artist", Status: domain.JobRunning, TotalItems: 1},
		Items: []domain.JobItem{{ID: "item", Kind: "music-video", Title: "Redundant item",
			Status: domain.ItemDownloading, DurationMS: 198000, Codec: "h264",
			Progress: domain.ItemProgress{Resolved: true, Download: 0.3}}},
		Activity: []store.Activity{{At: time.Now(), Text: "Started run"}},
	})
	tt := stillTester(detailView(a), 1048, 800)
	poster := videoBounds(t, tt, locales.AlbumArtworkLabel())
	log := videoBounds(t, tt, "Started run")
	if math.Abs(float64(poster.H-poster.W*9/16)) > 1 || poster.W < 400 {
		t.Fatalf("standalone video poster = %+v", poster)
	}
	check := func(want string) {
		t.Helper()
		a.Sync()
		tt.Frame()
		if videoBounds(t, tt, locales.AlbumArtworkLabel()) != poster || videoBounds(t, tt, "Started run") != log {
			t.Fatal("a status change moved the artwork or activity pane")
		}
		text := strings.Join(tt.Texts(), "|")
		if strings.Contains(text, "Redundant item") || !strings.Contains(text, want) || !strings.Contains(text, "3:18") {
			t.Fatalf("unexpected single-file state (want %q): %s", want, text)
		}
	}
	check(locales.QueueStatusDownloading())
	j.Items[0].Status = domain.ItemDecrypting
	check(locales.QueueStatusDecrypting())
	j.Status, j.Items[0].Status, j.Items[0].Error = domain.JobFailed, domain.ItemFailed, "write failed"
	a.Store.SeedQueue([]store.Record{{Ref: ref, VideoFile: &domain.VideoFileSpec{QualityLabel: "1080p"}}})
	check("write failed")
	if _, ok := tt.Find("1080p"); ok {
		t.Fatal("failed attempt borrowed the saved copy's quality")
	}
	videoBounds(t, tt, locales.ActionRetry())
	a.Store.SeedQueue(nil)
	j.Status, j.Items[0].Status, j.Items[0].Error = domain.JobCompleted, domain.ItemCompleted, ""
	j.Items[0].OutputPath = "/videos/Video.m4v"
	check(j.Items[0].OutputPath)
	if _, ok := tt.Find(locales.VideoQuality()); ok {
		t.Fatal("invented a resolution before the file summary arrived")
	}
	a.Store.SeedQueue([]store.Record{{Ref: ref, VideoFile: &domain.VideoFileSpec{LastJobID: j.ID, QualityLabel: "720p", Codec: "h264", FileSize: 10000000}}})
	check("720p")
	a.Store.SeedQueue([]store.Record{{Ref: ref, VideoFile: &domain.VideoFileSpec{LastJobID: "different", QualityLabel: "1080p"}}})
	check(j.Items[0].OutputPath)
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
	tt := stillTester(detailView(a), 1048, 800)
	art := videoBounds(t, tt, locales.AlbumArtworkLabel())
	if art.W != art.H {
		t.Fatalf("MV child changed the collection cover: %+v", art)
	}
	first, second := videoBounds(t, tt, j.Items[0].Title), videoBounds(t, tt, j.Items[1].Title)
	if first.Y >= second.Y {
		t.Fatalf("lost track order: %+v, %+v", first, second)
	}
}
