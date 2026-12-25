package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
)

// The record routes read what the store keeps, add through the submit path
// with its statuses, and refuse a bad scope, kind or downloads dir with the
// documented codes.
func TestLibraryRoutesServeRecords(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.DownloadsDir = filepath.Join(t.TempDir(), "not-there")
	s := newServer(t, Deps{Config: config.NewStore(cfg)})
	h := s.Routes()
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}

	rec := requestJSON(t, h, http.MethodGet, "/api/v1/library/albums?flag=unresolved", "")
	var list struct {
		Items []struct {
			ID    string             `json:"id"`
			State domain.RecordState `json:"state"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || list.Total != 1 || list.Items[0].ID != "1" || list.Items[0].State != domain.RecordNone {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/albums/1", "")
	var detail struct {
		ID      string                `json:"id"`
		Sources []domain.RecordSource `json:"sources"`
		Tracks  []any                 `json:"tracks"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &detail) != nil || detail.ID != "1" || len(detail.Sources) != 1 || detail.Tracks == nil {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body)
	}

	// A second add of a record whose run is queued answers with that run.
	rec = requestJSON(t, h, http.MethodPost, "/api/v1/library/add", `{"urls":["album|cn|2"],"codecs":["aac"]}`)
	var batch domain.BatchSubmitResponse
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &batch) != nil || batch.Accepted != 1 {
		t.Fatalf("add = %d %s", rec.Code, rec.Body)
	}
	if r := batch.Results[0]; r.Resource == nil || r.Resource.ID != "2" || r.Job == nil || r.Job.ResourceID != "2" || r.Job.Trigger != domain.TriggerManual {
		t.Fatalf("add result = %+v", r)
	}
	if a, err := s.store.GetAlbum(ctx, "2"); err != nil || a.Overrides == nil || (*a.Overrides.QualityPriority)[0] != "aac" {
		t.Fatalf("codecs are not the record's overrides: %+v, %v", a.Overrides, err)
	}
	rec = requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/2/reset", `{"what":"audio"}`)
	assertErrorCode(t, rec, http.StatusConflict, CodeRunActive)

	// By activity, the record whose run was just queued comes first, and
	// every row and the detail carry the time.
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/albums?sort=activity", "")
	var byActivity struct {
		Items []struct {
			ID          string     `json:"id"`
			ActiveJobID string     `json:"active_job_id"`
			ActivityAt  *time.Time `json:"activity_at"`
		} `json:"items"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &byActivity) != nil || len(byActivity.Items) != 2 ||
		byActivity.Items[0].ID != "2" || byActivity.Items[0].ActiveJobID == "" || byActivity.Items[1].ActivityAt == nil ||
		!byActivity.Items[0].ActivityAt.After(*byActivity.Items[1].ActivityAt) {
		t.Fatalf("by activity = %d %s", rec.Code, rec.Body)
	}
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/albums/2", "")
	var withActivity struct {
		ActivityAt *time.Time `json:"activity_at"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &withActivity) != nil || withActivity.ActivityAt == nil ||
		!withActivity.ActivityAt.Equal(*byActivity.Items[0].ActivityAt) {
		t.Fatalf("detail activity = %d %s", rec.Code, rec.Body)
	}

	for _, tc := range []struct {
		method, path, body string
		status             int
		code               ErrorCode
	}{
		{http.MethodPost, "/api/v1/library/albums/1/reset", `{"what":"everything"}`, http.StatusBadRequest, CodeInvalidScope},
		{http.MethodPost, "/api/v1/library/albums/1/reset", `{"what":"lyrics","codecs":["alac"]}`, http.StatusBadRequest, CodeInvalidScope},
		{http.MethodPost, "/api/v1/library/reset", `{"what":"audio","filter":{}}`, http.StatusBadRequest, CodeInvalidScope},
		{http.MethodDelete, "/api/v1/library/songs/1", "", http.StatusNotFound, CodeResourceNotFound},
		{http.MethodGet, "/api/v1/library/albums/9", "", http.StatusNotFound, CodeResourceNotFound},
		{http.MethodPost, "/api/v1/library/albums/9/reset", `{"what":"audio"}`, http.StatusNotFound, CodeResourceNotFound},
		{http.MethodPost, "/api/v1/library/check", "", http.StatusServiceUnavailable, CodeDownloadsDirUnavailable},
		{http.MethodGet, "/api/v1/library/albums?flag=bogus", "", http.StatusBadRequest, CodeInvalidRequest},
		{http.MethodGet, "/api/v1/library/playlists?sort=recent", "", http.StatusBadRequest, CodeInvalidRequest},
	} {
		rec := requestJSON(t, h, tc.method, tc.path, tc.body)
		assertErrorCode(t, rec, tc.status, tc.code)
	}

	rec = requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/1/pause", "")
	var paused struct {
		Paused bool `json:"paused"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &paused) != nil || !paused.Paused {
		t.Fatalf("pause = %d %s", rec.Code, rec.Body)
	}
	rec = requestJSON(t, h, http.MethodDelete, "/api/v1/library/albums/1", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/library/check", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"check\":null}\n" {
		t.Fatalf("check before any = %d %q", rec.Code, rec.Body)
	}
}

// Removing a record removes its runs, each with a job_deleted tombstone the
// feeds pass on, and leaves other records' runs alone.
func TestDeletingARecordDeletesItsRuns(t *testing.T) {
	t.Parallel()
	server := newServer(t, Deps{})
	ctx := context.Background()
	now := time.Now().UTC()
	for _, id := range []string{"7", "8"} {
		if _, err := server.store.AddAlbum(ctx, db.AlbumAdd{ID: id, WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
	}
	runs := []domain.Job{
		{ID: "run_done", Input: "album|jp|7", Type: "album", CanonicalKey: "album:7:a", Status: domain.JobCompleted, ResourceKind: domain.ResourceAlbum, ResourceID: "7"},
		{ID: "run_failed", Input: "album|jp|7", Type: "album", CanonicalKey: "album:7:b", Status: domain.JobFailed, ResourceKind: domain.ResourceAlbum, ResourceID: "7"},
		{ID: "run_other", Input: "album|jp|8", Type: "album", CanonicalKey: "album:8", Status: domain.JobCompleted, ResourceKind: domain.ResourceAlbum, ResourceID: "8"},
	}
	for _, run := range runs {
		if err := server.store.CreateJob(ctx, run); err != nil {
			t.Fatal(err)
		}
	}

	rec := requestJSON(t, server.Routes(), http.MethodDelete, "/api/v1/library/albums/7", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	for _, id := range []string{"run_done", "run_failed"} {
		if _, err := server.store.GetJob(ctx, id); err == nil {
			t.Errorf("%s outlived its record", id)
		}
		events, err := server.store.ListEventsAfterLimit(ctx, id, 0, 0)
		if err != nil || len(events) != 1 || events[0].Type != domain.EventJobDeleted {
			t.Errorf("events of %s = %v (%v), want one delete tombstone", id, events, err)
		}
	}
	if _, err := server.store.GetJob(ctx, "run_other"); err != nil {
		t.Errorf("another record's run went too: %v", err)
	}
}

// The pending adds list by state; a failed one is read again by retry, which
// answers it pending with its attempts and error cleared; delete drops it;
// both answer 404 resource_not_found for an id that is no add (or no number).
func TestPendingAddRoutes(t *testing.T) {
	t.Parallel()
	server := newServer(t, Deps{})
	h := server.Routes()
	ctx := context.Background()
	now := time.Now().UTC()
	song, err := server.store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: "1001", AlbumHint: "2002", Source: domain.SourceManual, AddedAt: now, Storefront: "jp"})
	if err != nil {
		t.Fatal(err)
	}
	artist, err := server.store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingArtist, CatalogID: "3003", Include: "albums", Source: domain.SourceManual, AddedAt: now.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.store.RecordPendingFailure(ctx, artist.ID, "catalog read failed: 503", true); err != nil {
		t.Fatal(err)
	}

	list := func(query string) []domain.PendingAdd {
		t.Helper()
		rec := requestJSON(t, h, http.MethodGet, "/api/v1/library/pending"+query, "")
		var body struct {
			Items []domain.PendingAdd `json:"items"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			t.Fatalf("GET /library/pending%s = %d %s", query, rec.Code, rec.Body)
		}
		return body.Items
	}
	ids := func(items []domain.PendingAdd) []int64 {
		var out []int64
		for _, p := range items {
			out = append(out, p.ID)
		}
		return out
	}
	if got := list(""); len(got) != 2 {
		t.Fatalf("every add = %+v, want the song and the artist", got)
	}
	if got := list("?state=pending"); len(got) != 1 || got[0].ID != song.ID || got[0].AlbumHint != "2002" || got[0].Storefront != "jp" {
		t.Fatalf("pending adds = %+v, want the song with its album hint and storefront", got)
	}
	failed := list("?state=failed")
	if len(failed) != 1 || failed[0].ID != artist.ID || failed[0].State != domain.PendingAddFailed || failed[0].Attempts != 1 || failed[0].LastError == "" {
		t.Fatalf("failed adds = %+v, want the artist with its attempt and error", failed)
	}
	assertErrorCode(t, requestJSON(t, h, http.MethodGet, "/api/v1/library/pending?state=done", ""), http.StatusBadRequest, CodeInvalidRequest)

	retryPath := fmt.Sprintf("/api/v1/library/pending/%d/retry", artist.ID)
	rec := requestJSON(t, h, http.MethodPost, retryPath, "")
	var retried domain.PendingAdd
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &retried) != nil ||
		retried.ID != artist.ID || retried.State != domain.PendingAddPending || retried.Attempts != 0 || retried.LastError != "" || retried.Include != "albums" {
		t.Fatalf("retry = %d %s, want the artist pending again", rec.Code, rec.Body)
	}
	if got := ids(list("?state=failed")); len(got) != 0 {
		t.Fatalf("failed adds after the retry = %v", got)
	}

	rec = requestJSON(t, h, http.MethodDelete, fmt.Sprintf("/api/v1/library/pending/%d", song.ID), "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("delete = %d %q, want 204 and no body", rec.Code, rec.Body)
	}
	if got := ids(list("")); len(got) != 1 || got[0] != artist.ID {
		t.Fatalf("adds after the delete = %v, want only the artist", got)
	}

	for _, tc := range []struct{ method, path string }{
		{http.MethodDelete, fmt.Sprintf("/api/v1/library/pending/%d", song.ID)},
		{http.MethodPost, fmt.Sprintf("/api/v1/library/pending/%d/retry", song.ID)},
		{http.MethodDelete, "/api/v1/library/pending/abc"},
		{http.MethodPost, "/api/v1/library/pending/abc/retry"},
	} {
		assertErrorCode(t, requestJSON(t, h, tc.method, tc.path, ""), http.StatusNotFound, CodeResourceNotFound)
	}

	// A store that fails answers store_error, not an empty list or a 404.
	if err := server.store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/library/pending"},
		{http.MethodDelete, fmt.Sprintf("/api/v1/library/pending/%d", artist.ID)},
		{http.MethodPost, retryPath},
	} {
		assertErrorCode(t, requestJSON(t, h, tc.method, tc.path, ""), http.StatusInternalServerError, CodeStoreError)
	}
}

func TestLibraryDownloadValidationErrors(t *testing.T) {
	t.Parallel()
	server := newServer(t, Deps{})
	h := server.Routes()
	if _, err := server.store.AddAlbum(context.Background(), db.AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceManual, Now: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, body string
		status     int
		code       ErrorCode
	}{
		{"/api/v1/library/albums/1/download", `{"codec":"mp3"}`, http.StatusBadRequest, CodeInvalidRequest},
		{"/api/v1/library/albums/1/download", `{"codec":`, http.StatusBadRequest, CodeInvalidJSON},
		{"/api/v1/library/albums/9/download", "", http.StatusNotFound, CodeResourceNotFound},
	} {
		assertErrorCode(t, requestJSON(t, h, http.MethodPost, tc.path, tc.body), tc.status, tc.code)
	}
}

func TestLibraryRepairALACGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	// Disabled remote repair -> 409 feature_unavailable.
	sOff := newServer(t, Deps{})
	assertErrorCode(t, requestJSON(t, sOff.Routes(), http.MethodPost, "/api/v1/library/albums/1/repair-alac", ""), http.StatusConflict, CodeFeatureUnavailable)

	// Enabled remote repair with valid public HTTPS endpoint.
	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.CheckIntegrity = true
	cfg.Download.ALACRepairRemoteEnabled = true
	cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
	s := newServer(t, Deps{Config: config.NewStore(cfg)})
	h := s.Routes()

	// Missing album -> 404 resource_not_found.
	assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/999/repair-alac", ""), http.StatusNotFound, CodeResourceNotFound)

	// Active run on album -> 409 run_active.
	rec := requestJSON(t, h, http.MethodPost, "/api/v1/library/add", `{"urls":["album|jp|42"]}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("add = %d %s", rec.Code, rec.Body)
	}
	assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/42/repair-alac", ""), http.StatusConflict, CodeRunActive)

	// Patched-only file (PatchedPackets>0, DamagedEscapeFrames==0) must be skipped
	// without clearing its DB damage record.
	if _, err := s.store.AddAlbum(ctx, db.AlbumAdd{ID: "7", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album:      domain.Album{ID: "7", Name: "PatchedOnly", ArtistName: "Artist"},
		Tracks:     []domain.Track{{SongID: "s7", Name: "Track", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
		Storefront: "jp",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "7", SongID: "s7", Slot: "main"}
	if err := s.store.MarkFileDone(ctx, key, db.FileOutcome{
		Path: filepath.Join(cfg.Download.DownloadsDir, "track.m4a"), Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: 123,
		ALACDamage: &domain.ALACDamage{PatchedPackets: 1},
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	rec = requestJSON(t, h, http.MethodPost, "/api/v1/library/albums/7/repair-alac", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("repair patched-only = %d %s", rec.Code, rec.Body)
	}
	var out repairRecordALACResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Repaired != 0 || out.Failed != 0 || len(out.Items) != 0 {
		t.Fatalf("patched-only response = %+v, want 0 items", out)
	}
	fAfter, err := s.store.GetFile(ctx, key)
	if err != nil || !fAfter.ALACDamage.HasDamage() || fAfter.ALACDamage.PatchedPackets != 1 {
		t.Fatalf("patched-only DB damage should remain intact, got %+v err=%v", fAfter.ALACDamage, err)
	}
}
