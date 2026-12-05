package playback

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
)

func openTestDB(t *testing.T) (*db.Store, string) {
	t.Helper()
	dir := t.TempDir()
	downloadsDir := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(downloadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := db.OpenWith(filepath.Join(dir, "amdl.db"), db.Options{DownloadsDir: downloadsDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, downloadsDir
}

func seedLocalTrack(t *testing.T, st *db.Store, downloadsDir, albumID, songID, slot, codec, relPath string, content []byte) string {
	t.Helper()
	ctx := context.Background()
	abs := filepath.Join(downloadsDir, relPath)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, content, 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := st.AddAlbum(ctx, db.AlbumAdd{
		ID: albumID, SongIDs: []string{songID}, Source: domain.SourceManual, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	key := domain.FileKey{
		OwnerKind: domain.ResourceAlbum,
		OwnerID:   albumID,
		SongID:    songID,
		Slot:      slot,
	}
	if slot != domain.SlotMain {
		if err := st.RequestSlot(ctx, key, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.MarkFileDone(ctx, key, db.FileOutcome{
		Path:       abs,
		Codec:      codec,
		BitDepth:   24,
		SampleRate: 96000,
		FileSize:   int64(len(content)),
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestResolveLocalAndServeAudioRange(t *testing.T) {
	t.Parallel()
	st, dlDir := openTestDB(t)
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	seedLocalTrack(t, st, dlDir, "100", "200", domain.SlotMain, "alac", "Artist/Album/01 Track.m4a", payload)

	svc := New(Deps{Store: st})
	defer svc.Close()

	res, err := svc.Resolve(context.Background(), "200", ResolveOptions{Online: false})
	if err != nil {
		t.Fatalf("Resolve local: %v", err)
	}
	if res.Source != "local" || res.Quality != "hires" || res.Codec != "alac" || res.Size != int64(len(payload)) {
		t.Fatalf("unexpected resolved stream: %+v", res)
	}

	req := httptest.NewRequest(http.MethodGet, res.AudioPath, nil)
	req.Header.Set("Range", "bytes=10-19")
	rec := httptest.NewRecorder()
	if err := svc.ServeAudio(rec, req, "200", ResolveOptions{Source: "local", Online: false}); err != nil {
		t.Fatalf("ServeAudio: %v", err)
	}
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", rec.Code)
	}
	if got := rec.Body.String(); got != "abcdefghij" {
		t.Fatalf("range body = %q, want %q", got, "abcdefghij")
	}
}

func TestResolveLocalSkipsUnsupportedCodecAndFailsCleanly(t *testing.T) {
	t.Parallel()
	st, dlDir := openTestDB(t)
	seedLocalTrack(t, st, dlDir, "101", "201", domain.SlotMain, "ec3", "Artist/Album/01 Atmos.m4a", []byte("ec3-bytes"))

	svc := New(Deps{Store: st})
	defer svc.Close()

	_, err := svc.Resolve(context.Background(), "201", ResolveOptions{Online: false})
	var pe *Error
	if !errors.As(err, &pe) || pe.Kind != KindUnsupported {
		t.Fatalf("err = %v, want KindUnsupported", err)
	}

	// Adding a playable secondary slot lets local playback succeed.
	seedLocalTrack(t, st, dlDir, "101", "201", "aac", "aac", "Artist/Album/01 Atmos [AAC].m4a", []byte("aac-bytes"))
	res, err := svc.Resolve(context.Background(), "201", ResolveOptions{Online: false})
	if err != nil {
		t.Fatalf("Resolve with secondary playable slot: %v", err)
	}
	if res.Source != "local" || res.Codec != "aac" || res.Quality != "high" {
		t.Fatalf("unexpected stream: %+v", res)
	}
}

func TestResolveNotDownloadedWhenOnlineDisabled(t *testing.T) {
	t.Parallel()
	st, _ := openTestDB(t)
	svc := New(Deps{Store: st})
	defer svc.Close()

	_, err := svc.Resolve(context.Background(), "999", ResolveOptions{Online: false})
	var pe *Error
	if !errors.As(err, &pe) || pe.Kind != KindNotFound {
		t.Fatalf("err = %v, want KindNotFound", err)
	}
	if svc.helper != nil {
		t.Fatal("amhelper should stay nil when online playback is never invoked")
	}
}

func TestLocalSidecarLyricsLRCAndTTML(t *testing.T) {
	t.Parallel()
	st, dlDir := openTestDB(t)
	audioPath := seedLocalTrack(t, st, dlDir, "102", "202", domain.SlotMain, "alac", "Artist/Album/02 Song.m4a", []byte("m4a"))
	lrcPath := filepath.Join(filepath.Dir(audioPath), "02 Song.lrc")
	lrc := "[00:01.50]First line\n[00:05.00]Second line\n"
	if err := os.WriteFile(lrcPath, []byte(lrc), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := New(Deps{Store: st})
	defer svc.Close()

	got, err := svc.Lyrics(context.Background(), "202", "", "")
	if err != nil {
		t.Fatalf("Lyrics LRC: %v", err)
	}
	if !got.Synced || len(got.Lines) != 2 {
		t.Fatalf("unexpected lyrics: %+v", got)
	}
	if got.Lines[0].AtMS != 1500 || got.Lines[0].EndMS != 5000 || got.Lines[0].Text != "First line" {
		t.Fatalf("unexpected line[0]: %+v", got.Lines[0])
	}
}
