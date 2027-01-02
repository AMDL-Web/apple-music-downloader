package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
)

func TestAlbumProgressTracksOnlyOutstandingMainAudio(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newServer(t, Deps{})
	now := time.Now().UTC()
	if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "7", SongIDs: []string{"a", "b"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{Album: domain.Album{ID: "7", ReleaseTrackCount: 4}, Now: now, Tracks: []domain.Track{
		{SongID: "a", TrackNumber: 1, SongNumber: 1}, {SongID: "b", TrackNumber: 2, SongNumber: 2}, {SongID: "c", TrackNumber: 3, SongNumber: 3},
	}}); err != nil {
		t.Fatal(err)
	}
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "7", SongID: "a", Slot: domain.SlotMain}
	if err := s.store.MarkFileDone(ctx, key, db.FileOutcome{Path: "a.m4a", Now: now}); err != nil {
		t.Fatal(err)
	}
	j := domain.Job{ID: "run", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "7", Status: domain.JobRunning, TotalItems: 3}
	if err := s.store.CreateJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	for i, it := range []domain.JobItem{{AdamID: "a", Slot: "main"}, {AdamID: "b", Slot: "main"}, {AdamID: "b", Slot: "aac"}} {
		it.ID, it.JobID, it.Index = it.AdamID+it.Slot, j.ID, i+1
		it.OwnerKind, it.OwnerID = j.ResourceKind, j.ResourceID
		it.Status, it.Progress.Download = domain.ItemDownloading, 0.5
		if err := s.store.CreateItem(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	h := s.Routes()
	for _, path := range []string{"/api/v1/downloads", "/api/v1/downloads/run"} {
		rec := requestJSON(t, h, http.MethodGet, path, "")
		var response struct {
			Job       domain.Job
			Downloads []domain.Job
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		got := response.Job
		if len(response.Downloads) > 0 {
			got = response.Downloads[0]
		}
		p := got.AlbumProgress
		if got.TotalItems != 3 || got.Progress == nil || *got.Progress != 0.45 || p == nil || p.WantedAll || p.TracksDone != 1 || p.TracksWanted != 2 || p.ReleaseTrackCount != 4 || p.WithheldCount != 1 || p.Total() != 3 || p.InFlight != 0.45 {
			t.Fatalf("%s: %s", path, rec.Body)
		}
	}
}
