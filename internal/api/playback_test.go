package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/playback"
)

func TestPlaybackNilReturnsFeatureUnavailable(t *testing.T) {
	t.Parallel()
	srv := newLookupServer(t, &fakeCatalog{t: t}, nil)
	for _, path := range []string{
		"/api/v1/playback/songs/12345/resolve",
		"/api/v1/playback/songs/12345/audio",
		"/api/v1/playback/songs/12345/lyrics",
	} {
		rec := requestJSON(t, srv, http.MethodGet, path, "")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status = %d, want 503: %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestPlaybackResolveAudioAndLyricsRoutes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dlDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := db.OpenWith(filepath.Join(dir, "amdl.db"), db.Options{DownloadsDir: dlDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	audioPath := filepath.Join(dlDir, "Artist", "Album", "01 Track.m4a")
	if err := os.MkdirAll(filepath.Dir(audioPath), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("0123456789abcdefghij")
	if err := os.WriteFile(audioPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(audioPath), "01 Track.lrc"), []byte("[00:02.00]Hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	ctx := context.Background()
	if _, err := st.AddAlbum(ctx, db.AlbumAdd{ID: "100", SongIDs: []string{"555"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "100", SongID: "555", Slot: domain.SlotMain,
	}, db.FileOutcome{
		Path: audioPath, Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: int64(len(payload)), Now: now,
	}); err != nil {
		t.Fatal(err)
	}

	pbSvc := playback.New(playback.Deps{Store: st})
	t.Cleanup(func() { _ = pbSvc.Close() })

	srv := newServer(t, Deps{Store: st, Playback: pbSvc}).Routes()

	// Invalid song id -> 400
	if rec := requestJSON(t, srv, http.MethodGet, "/api/v1/playback/songs/not-digits/resolve", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid id status = %d, want 400", rec.Code)
	}

	// Missing song with online=false -> 404
	if rec := requestJSON(t, srv, http.MethodGet, "/api/v1/playback/songs/999/resolve?online=false", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing song status = %d, want 404", rec.Code)
	}

	// Local downloaded song -> 200
	rec := requestJSON(t, srv, http.MethodGet, "/api/v1/playback/songs/555/resolve?online=false", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resolved playback.Stream
	if err := json.Unmarshal(rec.Body.Bytes(), &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved.Source != "local" || resolved.Quality != "hires" {
		t.Fatalf("resolved = %+v", resolved)
	}

	// Audio range streaming -> 206
	audioReq := httptest.NewRequest(http.MethodGet, resolved.AudioPath, nil)
	audioReq.Header.Set("Range", "bytes=4-9")
	audioRec := httptest.NewRecorder()
	srv.ServeHTTP(audioRec, audioReq)
	if audioRec.Code != http.StatusPartialContent || audioRec.Body.String() != "456789" {
		t.Fatalf("audio range status=%d body=%q", audioRec.Code, audioRec.Body.String())
	}

	// Lyrics sidecar -> 200 synced
	lyrRec := requestJSON(t, srv, http.MethodGet, "/api/v1/playback/songs/555/lyrics", "")
	if lyrRec.Code != http.StatusOK {
		t.Fatalf("lyrics status = %d, body=%s", lyrRec.Code, lyrRec.Body.String())
	}
	var lyr playback.LyricsResponse
	if err := json.Unmarshal(lyrRec.Body.Bytes(), &lyr); err != nil {
		t.Fatal(err)
	}
	if !lyr.Synced || len(lyr.Lines) != 1 || lyr.Lines[0].Text != "Hello world" {
		t.Fatalf("lyrics = %+v", lyr)
	}
}
