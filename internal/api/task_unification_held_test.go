package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/jobs"
)

// Held ATDD tests: API type filter compat, partial album completion + clear,
// and station minimal compatibility.
func TestTaskUnificationAPICompatAndPartialClear(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	mgr := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	srv := newServer(t, Deps{Store: store, Hub: hub, Manager: mgr})
	mux := srv.Routes()
	ctx := context.Background()
	now := time.Now().UTC()

	// Seed a legacy 1.x song run (no record), a station run, and a partial album record + run.
	if err := store.CreateJob(ctx, domain.Job{
		ID: "job-legacy-song", Input: "https://music.apple.com/us/song/x/999", Type: "song",
		CanonicalKey: "song:us:999", Status: domain.JobCompleted, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateJob(ctx, domain.Job{
		ID: "job-station", Input: "https://music.apple.com/us/station/r/ra.1", Type: "station",
		CanonicalKey: "station:us:ra.1", Status: domain.JobCompleted, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{
		ID: "alb-12", WantedAll: false, SongIDs: []string{"s-1"}, Source: domain.SourceManual, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{
			ID: "alb-12", Name: "Midnights", ArtistName: "Taylor Swift", ReleaseTrackCount: 12,
		},
		Tracks: []domain.Track{
			{AlbumID: "alb-12", SongID: "s-1", Name: "Lavender Haze", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available},
			{AlbumID: "alb-12", SongID: "s-2", Name: "Maroon", TrackNumber: 2, SongNumber: 2, Wanted: false, Availability: domain.Available},
		},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateJob(ctx, domain.Job{
		ID: "job-partial-alb", Input: "https://music.apple.com/us/album/alb-12", Type: "album",
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-12", Title: "Midnights",
		Status: domain.JobRunning, TotalItems: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. GET /api/v1/downloads?type=song stays 200 and matches ONLY legacy runs.type='song'.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/downloads?type=song", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET ?type=song status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Downloads []domain.Job `json:"downloads"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode ?type=song: %v", err)
	}
	if len(listResp.Downloads) != 1 || listResp.Downloads[0].ID != "job-legacy-song" {
		t.Fatalf("?type=song returned %+v, want only job-legacy-song", listResp.Downloads)
	}

	// 2. GET /api/v1/downloads?type=station stays 200 and returns the station job.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/downloads?type=station", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET ?type=station status = %d, want 200", rec.Code)
	}
	listResp.Downloads = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Downloads) != 1 || listResp.Downloads[0].ID != "job-station" {
		t.Fatalf("?type=station returned %+v, want only job-station", listResp.Downloads)
	}

	// 3. Running partial album job snapshot carries album coverage projection so cold-start Active views know release_track_count=12.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/downloads/job-partial-alb", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /downloads/job-partial-alb status = %d, want 200", rec.Code)
	}
	var detailRaw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &detailRaw); err != nil {
		t.Fatal(err)
	}
	jobMap, _ := detailRaw["job"].(map[string]any)
	ap, ok := jobMap["album_progress"].(map[string]any)
	if !ok || ap == nil {
		t.Fatalf("GET /downloads/job-partial-alb job missing album_progress projection: %s", rec.Body.String())
	}
	if got := ap["release_track_count"]; got != float64(12) {
		t.Errorf("album_progress.release_track_count = %v, want 12", got)
	}
	if got := ap["wanted_all"]; got != false {
		t.Errorf("album_progress.wanted_all = %v, want false", got)
	}

	// 4. Finish the partial album track and clear completed downloads cleanly.
	if err := store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb-12", SongID: "s-1", Slot: domain.SlotMain,
	}, db.FileOutcome{Codec: "alac", Path: "library/TS/Midnights/01. Lavender Haze.m4a", RunID: "job-partial-alb", Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateJob(ctx, domain.Job{
		ID: "job-partial-alb", Input: "https://music.apple.com/us/album/alb-12", Type: "album",
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-12", Title: "Midnights",
		Status: domain.JobCompleted, TotalItems: 1, CreatedAt: now, UpdatedAt: now, FinishedAt: &now,
	}); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/downloads/clear", bytes.NewBufferString(`{"scope":"completed"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /downloads/clear status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
}
