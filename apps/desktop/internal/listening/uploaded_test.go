package listening

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/internal/playerrpc"
)

type uploadStubPlayer struct {
	playerrpc.Service
	res playerrpc.ResolveResult
}

func (p uploadStubPlayer) Resolve(context.Context, playerrpc.ResolveRequest) (playerrpc.ResolveResult, error) {
	return p.res, nil
}

func TestRemoteResolveDirectUploadStreamsUnencrypted(t *testing.T) {
	t.Parallel()
	payload := append([]byte("fLaC\x80\x00\x00\x22"), bytes.Repeat([]byte{0x42}, 64)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/x-m4a")
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", "bytes 0-71/72")
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	rb := &remoteBinding{
		player:     uploadStubPlayer{res: playerrpc.ResolveResult{Direct: true, MediaURL: srv.URL + "/audio", Codec: "aac", Quality: "high", BitRate: 256000}},
		directHTTP: srv.Client(),
	}
	st, err := rb.resolve(t.Context(), playbackTarget{storefront: "jp"}, playback.Request{ID: "i.up1", Kind: playback.KindUpload, Quality: "hires"}, false)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if st.Type != "flac" || st.Codec != "flac" || st.Open == nil {
		t.Fatalf("stream = %+v, want flac with Open", st)
	}
	resp, err := st.Open(t.Context(), http.Header{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !bytes.Equal(got, payload) {
		t.Fatalf("stream bytes mismatch: got %d want %d", len(got), len(payload))
	}
}

func TestSnapshotPreservesUploadedLibrarySongs(t *testing.T) {
	t.Parallel()
	snap := Snapshot{
		Version: SnapshotVersion,
		Index:   0,
		Tracks: []SavedTrack{
			{ID: "i.up1", Title: "Uploaded Song", Storefront: "jp"},
			{ID: "123456", Title: "Catalog Song", Storefront: "jp"},
			{ID: "not-valid", Title: "Bad"},
		},
	}
	tracks, _, _, _, ok := snap.Normalized()
	if !ok || len(tracks) != 2 || tracks[0].ID != "i.up1" || tracks[1].ID != "123456" {
		t.Fatalf("Normalized() = %+v (ok=%v)", tracks, ok)
	}
}
