//go:build !js

package player

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalFileTransportRangeAndNotFound(t *testing.T) {
	t.Parallel()

	p := filepath.Join(t.TempDir(), "song.m4a")
	want := "abcdefghijklmnopqrstuvwxyz"
	if err := os.WriteFile(p, []byte(want), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := newLocalFileTransport(nil)
	u := rt.Register(p)

	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=2-7")
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("Range status = %d, want 206", resp.StatusCode)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "cdefgh" {
		t.Fatalf("Range body = %q, want cdefgh", string(got))
	}

	missReq, _ := http.NewRequest(http.MethodGet, "http://"+localFileHost+"/missing.m4a", nil)
	missResp, err := rt.RoundTrip(missReq)
	if err != nil {
		t.Fatal(err)
	}
	missResp.Body.Close()
	if missResp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing status = %d, want 404", missResp.StatusCode)
	}
}

func TestResolveTrackPriorityOrder(t *testing.T) {
	t.Parallel()

	localFile := filepath.Join(t.TempDir(), "track.m4a")
	if err := os.WriteFile(localFile, []byte("fake-m4a-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	p := New(Options{})
	defer p.Close()

	// Tier 1: playable local file wins over remote fallback and wrapper stream.
	req, src, err := p.resolveTrack(context.Background(), Track{
		SongID:           "123",
		LocalPath:        localFile,
		LocalCodec:       "alac",
		WrapperBase:      "http://127.0.0.1:1",
		FallbackAudioURL: "http://nas:18080/api/v1/library/albums/a1/tracks/123/audio",
	})
	if err != nil {
		t.Fatalf("Tier 1 resolve error: %v", err)
	}
	if src != SourceLocalFile {
		t.Fatalf("source = %q, want %q", src, SourceLocalFile)
	}
	if req.URL == "" {
		t.Fatal("expected localfile transport URL")
	}

	// Non-playable local codec (raw ec3 Atmos) skips Tier 1 and falls back to Tier 3 when wrapper is empty.
	req, src, err = p.resolveTrack(context.Background(), Track{
		SongID:           "123",
		LocalPath:        localFile,
		LocalCodec:       "ec3",
		FallbackAudioURL: "http://nas:18080/api/v1/library/albums/a1/tracks/123/audio",
	})
	if err != nil {
		t.Fatalf("Tier 3 fallback error: %v", err)
	}
	if src != SourceRemoteFile || req.URL != "http://nas:18080/api/v1/library/albums/a1/tracks/123/audio" {
		t.Fatalf("fallback got src=%q url=%q", src, req.URL)
	}
}
