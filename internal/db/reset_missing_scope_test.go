package db

import (
	"testing"
	"time"

	"amdl/internal/domain"
)

func TestResetMissingIgnoresCompletedSongsWithHistoricalConflict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		oldConflict bool
		songs       []string
	}{
		{"clean", false, nil}, {"explicit", true, []string{"s2"}}, {"album", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, ctx, stamp := openStore(t), t.Context(), now()
			_, err := s.AddAlbum(ctx, AlbumAdd{ID: "alb1", SongIDs: []string{"s1", "s2"}, Source: domain.SourceManual, Now: stamp})
			must(t, err)
			for _, song := range []string{"s1", "s2"} {
				must(t, s.MarkFileDone(ctx, mainSlot(domain.ResourceAlbum, "alb1", song), FileOutcome{Path: "/music/" + song + ".m4a", Codec: "alac", FileSize: 1000, Now: stamp}))
			}
			aacSlot := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: "aac"}
			must(t, s.RequestSlot(ctx, aacSlot, stamp))
			must(t, s.MarkFileDone(ctx, aacSlot, FileOutcome{Path: "/music/s1 [AAC].m4a", Codec: "aac", FileSize: 500, Now: stamp}))
			if tc.oldConflict {
				// Historical main AAC fallback alongside a copy requested as an extra quality.
				must(t, s.MarkFileDone(ctx, mainSlot(domain.ResourceAlbum, "alb1", "s1"), FileOutcome{Path: "/music/s1.m4a", Codec: "aac", FileSize: 500, Now: stamp.Add(time.Second)}))
			}
			s2 := mainSlot(domain.ResourceAlbum, "alb1", "s2")
			ok, err := s.MarkFileMissing(ctx, s2, stamp.Add(2*time.Second))
			must(t, err)
			if !ok {
				t.Fatal("missing not applied")
			}
			n, err := s.ResetFiles(ctx, FileReset{Kind: domain.ResourceAlbum, ID: "alb1", SongIDs: tc.songs, States: []domain.AudioState{domain.AudioMissing}, SkipConflictingSecondary: true, Now: stamp.Add(time.Minute)})
			got, gerr := s.GetFile(ctx, s2)
			must(t, gerr)
			if err != nil || n != 1 || got.AudioState != domain.AudioPending {
				t.Errorf("Reset missing n=%d err=%v s2=%s", n, err, got.AudioState)
			}
		})
	}
}
