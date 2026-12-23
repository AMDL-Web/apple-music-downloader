package webplayer

import (
	"testing"

	"amdl/internal/playerrpc"
)

func TestUploadedLibrarySongIDValidationAndLyricsFallback(t *testing.T) {
	t.Parallel()
	if got := normalizeSongID("i.V7BvxrvC6VNEZVO"); got != "i.V7BvxrvC6VNEZVO" {
		t.Fatalf("normalizeSongID(i.*) = %q, want i.V7BvxrvC6VNEZVO", got)
	}
	if got := normalizeSongID("invalid/id"); got != "" {
		t.Fatalf("normalizeSongID(invalid/id) = %q, want empty", got)
	}

	// Lyrics on an uploaded i.* song must not fail with missing-account when no
	// local sidecar exists; it skips Apple catalog lyrics lookup and returns nil.
	svc := New(Config{})
	defer svc.Close()
	lines, err := svc.Lyrics(t.Context(), playerrpc.LyricsRequest{SongID: "i.V7BvxrvC6VNEZVO"})
	if err != nil {
		t.Fatalf("Lyrics(i.*) err = %v, want nil", err)
	}
	if len(lines) != 0 {
		t.Fatalf("Lyrics(i.*) = %+v, want empty", lines)
	}
}
