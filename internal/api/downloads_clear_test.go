package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/jobs"
)

func TestClearQueueAndClearDownloadsEndpoints(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	srv := newServer(t, Deps{Store: store})
	handler := srv.Routes()
	ctx := context.Background()
	now := time.Now().UTC()

	// Seed a completed album record, a failed album record, a completed station run,
	// a queued album record, and a failed pending add.
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "done1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "done1", Name: "Done", ArtistName: "A"}, Storefront: "us", Now: now,
		Tracks: []domain.Track{{SongID: "s1", TrackNumber: 1, Name: "T1", Availability: domain.Available}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "done1", SongID: "s1", Slot: domain.SlotMain},
		db.FileOutcome{Path: "done/s1.m4a", Codec: "alac", Now: now}); err != nil {
		t.Fatal(err)
	}

	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "fail1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "fail1", Name: "Failed", ArtistName: "B"}, Storefront: "us", Now: now,
		Tracks: []domain.Track{{SongID: "s2", TrackNumber: 1, Name: "T2", Availability: domain.Available}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkFileFailed(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "fail1", SongID: "s2", Slot: domain.SlotMain},
		db.FileFailure{Error: "failed", NonRetryable: true, Now: now}); err != nil {
		t.Fatal(err)
	}

	if err := store.CreateJob(ctx, domain.Job{
		ID: "job_done_st", Input: "https://music.apple.com/us/station/s/ra.1", Type: "station", Storefront: "us",
		Status: domain.JobCompleted, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	pFail, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: "song9", Source: domain.SourceManual, AddedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordPendingFailure(ctx, pFail.ID, "missing", true); err != nil {
		t.Fatal(err)
	}

	// Queue an album via API so it has an active queued run.
	rec := requestJSON(t, handler, http.MethodPost, "/api/v1/downloads", `{"urls":["album|us|100"]}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit queued: %d %s", rec.Code, rec.Body.String())
	}

	// Invalid scope returns 400 invalid_scope.
	bad := requestJSON(t, handler, http.MethodPost, "/api/v1/downloads/clear", `{"scope":"bogus"}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid scope = %d, want 400 (%s)", bad.Code, bad.Body.String())
	}

	// Clear completed: removes done1 + job_done_st.
	resDone := requestJSON(t, handler, http.MethodPost, "/api/v1/downloads/clear", `{"scope":"completed"}`)
	if resDone.Code != http.StatusOK {
		t.Fatalf("clear completed = %d %s", resDone.Code, resDone.Body.String())
	}
	var doneBody jobs.ClearDownloadsResult
	if err := json.Unmarshal(resDone.Body.Bytes(), &doneBody); err != nil {
		t.Fatal(err)
	}
	if doneBody.RemovedRecords != 1 || doneBody.RemovedRuns != 1 || doneBody.RemovedPending != 0 {
		t.Fatalf("clear completed body = %+v", doneBody)
	}

	// Clear failed: removes fail1 + failed pending add.
	resFail := requestJSON(t, handler, http.MethodPost, "/api/v1/downloads/clear", `{"scope":"failed"}`)
	if resFail.Code != http.StatusOK {
		t.Fatalf("clear failed = %d %s", resFail.Code, resFail.Body.String())
	}
	var failBody jobs.ClearDownloadsResult
	if err := json.Unmarshal(resFail.Body.Bytes(), &failBody); err != nil {
		t.Fatal(err)
	}
	if failBody.RemovedRecords != 1 || failBody.RemovedPending != 1 {
		t.Fatalf("clear failed body = %+v", failBody)
	}

	// Clear queue (empty body accepted): cancels and removes the queued unstarted album.
	resQ := requestJSON(t, handler, http.MethodPost, "/api/v1/downloads/clear-queue", ``)
	if resQ.Code != http.StatusOK {
		t.Fatalf("clear-queue = %d %s", resQ.Code, resQ.Body.String())
	}
	var qBody jobs.ClearQueueResult
	if err := json.Unmarshal(resQ.Body.Bytes(), &qBody); err != nil {
		t.Fatal(err)
	}
	if qBody.CancelledRuns != 1 || qBody.RemovedRecords != 1 {
		t.Fatalf("clear-queue body = %+v", qBody)
	}
}
