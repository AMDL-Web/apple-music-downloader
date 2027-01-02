package demo

import (
	"context"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

// Public ATDD acceptance tests for unified task types in the demo backend.
// Single-song submissions must create/extend an album record (WantedAll=false)
// and run an album-typed job targeting only the requested song(s).
func TestDemoSingleSongRunsAsPartialAlbumTaskAndExpandsCleanly(t *testing.T) {
	t.Parallel()
	b, c, clk := newDemo(t)
	ctx := context.Background()

	// albums[3] ("Salt & Static", id 920004, 9 tracks) is not seeded at startup.
	alb := albums[3]
	track2ID := songID(alb, 1) // "Harbor Lights"
	track5ID := songID(alb, 4) // "Steady Hands"

	// 1. Submit one song via bare /song/<id> URL.
	bareSongURL := "https://music.apple.com/us/song/harbor-lights/" + track2ID
	resp, err := c.Submit(ctx, []string{bareSongURL}, nil)
	if err != nil {
		t.Fatalf("submit bare song url: %v", err)
	}
	if len(resp.Results) != 1 || resp.Results[0].Status != domain.SubmitAccepted || resp.Results[0].Job == nil {
		t.Fatalf("submit bare song result = %+v, want accepted with job", resp.Results)
	}
	job1 := resp.Results[0].Job
	if job1.Type != string(domain.ResourceAlbum) {
		t.Errorf("job.Type = %q, want %q", job1.Type, domain.ResourceAlbum)
	}
	if job1.ResourceKind != domain.ResourceAlbum || job1.ResourceID != alb.id {
		t.Errorf("job resource = (%q, %q), want (%q, %q)", job1.ResourceKind, job1.ResourceID, domain.ResourceAlbum, alb.id)
	}
	if job1.Title != alb.title {
		t.Errorf("job.Title = %q, want album title %q", job1.Title, alb.title)
	}
	if job1.TotalItems != 1 {
		t.Errorf("job.TotalItems = %d, want 1", job1.TotalItems)
	}
	if resp.Results[0].Resource == nil || resp.Results[0].Resource.Kind != domain.ResourceAlbum || resp.Results[0].Resource.ID != alb.id {
		t.Errorf("submit result resource = %+v, want album %s", resp.Results[0].Resource, alb.id)
	}

	detail1, err := c.Download(ctx, job1.ID)
	if err != nil {
		t.Fatalf("get detail1: %v", err)
	}
	if len(detail1.Items) != 1 || detail1.Items[0].AdamID != track2ID {
		t.Fatalf("detail1 items = %+v, want single item %s", detail1.Items, track2ID)
	}

	readAlbum := func(id string) client.AlbumRecord {
		t.Helper()
		list, err := c.LibraryAlbums(ctx, client.RecordQuery{Limit: 100})
		if err != nil {
			t.Fatalf("list album records: %v", err)
		}
		for _, item := range list.Items {
			if item.ID == id {
				return item
			}
		}
		t.Fatalf("album record %s not found in library albums (%d items)", id, len(list.Items))
		return client.AlbumRecord{}
	}

	// Complete the single-track run.
	run(b, clk, 10*time.Minute)

	rec1 := readAlbum(alb.id)
	if rec1.WantedAll {
		t.Errorf("album record WantedAll = true after single song, want false")
	}
	if rec1.TracksWanted != 1 || rec1.TracksDone != 1 {
		t.Errorf("album record rollup = done %d / wanted %d, want 1/1", rec1.TracksDone, rec1.TracksWanted)
	}
	if rec1.ReleaseTrackCount != len(alb.tracks) {
		t.Errorf("album record ReleaseTrackCount = %d, want %d", rec1.ReleaseTrackCount, len(alb.tracks))
	}

	// 2. Submit a second song from the same album via ?i= link.
	secondURL := alb.url() + "?i=" + track5ID
	resp2, err := c.Submit(ctx, []string{secondURL}, nil)
	if err != nil {
		t.Fatalf("submit 2nd song: %v", err)
	}
	if len(resp2.Results) != 1 || resp2.Results[0].Status != domain.SubmitAccepted || resp2.Results[0].Job == nil {
		t.Fatalf("submit 2nd song result = %+v, want accepted with job", resp2.Results)
	}
	job2 := resp2.Results[0].Job
	if job2.Type != string(domain.ResourceAlbum) || job2.Title != alb.title || job2.TotalItems != 1 {
		t.Errorf("2nd song job = {type:%q title:%q total:%d}, want album %q total 1", job2.Type, job2.Title, job2.TotalItems, alb.title)
	}
	run(b, clk, 10*time.Minute)

	rec2 := readAlbum(alb.id)
	if rec2.WantedAll {
		t.Errorf("album record WantedAll = true after 2nd song, want false")
	}
	if rec2.TracksWanted != 2 || rec2.TracksDone != 2 {
		t.Errorf("album record rollup = done %d / wanted %d, want 2/2", rec2.TracksDone, rec2.TracksWanted)
	}

	// 3. Submit the whole album: should widen WantedAll=true and only download remaining tracks.
	resp3, err := c.Submit(ctx, []string{alb.url()}, nil)
	if err != nil {
		t.Fatalf("submit whole album: %v", err)
	}
	if len(resp3.Results) != 1 || resp3.Results[0].Status != domain.SubmitAccepted || resp3.Results[0].Job == nil {
		t.Fatalf("submit whole album result = %+v, want accepted with job", resp3.Results)
	}
	job3 := resp3.Results[0].Job
	wantRemaining := len(alb.tracks) - 2
	if job3.TotalItems != wantRemaining {
		t.Errorf("whole-album expansion TotalItems = %d, want %d remaining tracks", job3.TotalItems, wantRemaining)
	}
	run(b, clk, 30*time.Minute)

	rec3 := readAlbum(alb.id)
	if !rec3.WantedAll || rec3.TracksWanted != len(alb.tracks) || rec3.TracksDone != len(alb.tracks) {
		t.Errorf("final album record = {wantedAll:%v done:%d wanted:%d}, want true %d/%d",
			rec3.WantedAll, rec3.TracksDone, rec3.TracksWanted, len(alb.tracks), len(alb.tracks))
	}
}
