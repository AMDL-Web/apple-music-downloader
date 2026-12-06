package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
)

func TestStreamTrackAudioRangeAndContainment(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	downloadsDir := filepath.Join(dir, "downloads")
	albumDir := filepath.Join(downloadsDir, "Artist", "Album")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	audioPath := filepath.Join(albumDir, "01. Song.m4a")
	payload := []byte("0123456789abcdef-audio-bytes")
	if err := os.WriteFile(audioPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	outsidePath := filepath.Join(dir, "secret.m4a")
	if err := os.WriteFile(outsidePath, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := db.OpenWith(filepath.Join(dir, "amdl.db"), db.Options{DownloadsDir: downloadsDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{
		ID:      "alb1",
		SongIDs: []string{"song1", "song_escape"},
		Source:  domain.SourceManual,
		Now:     now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum,
		OwnerID:   "alb1",
		SongID:    "song1",
		Slot:      domain.SlotMain,
	}, db.FileOutcome{
		Path:     audioPath,
		Codec:    "alac",
		FileSize: int64(len(payload)),
		Now:      now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum,
		OwnerID:   "alb1",
		SongID:    "song_escape",
		Slot:      domain.SlotMain,
	}, db.FileOutcome{
		Path:     outsidePath,
		Codec:    "alac",
		FileSize: 7,
		Now:      now,
	}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.DownloadsDir = downloadsDir
	srv := newServer(t, Deps{Config: config.NewStore(cfg), Store: store})
	routes := srv.Routes()

	// Full read.
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/library/albums/alb1/tracks/song1/audio", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET audio = %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != string(payload) {
		t.Fatalf("body = %q, want %q", rec.Body.String(), payload)
	}
	if got := rec.Header().Get("Content-Type"); got != "audio/mp4" {
		t.Fatalf("Content-Type = %q, want audio/mp4", got)
	}

	// HTTP Range request.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/library/albums/alb1/tracks/song1/audio", nil)
	req.Header.Set("Range", "bytes=0-9")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "0123456789" {
		t.Fatalf("Range GET = %d %q, want 206 0123456789", rec.Code, rec.Body.String())
	}

	// Path outside downloads_dir is rejected.
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/library/albums/alb1/tracks/song_escape/audio", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("escape GET = %d, want 404", rec.Code)
	}
}
