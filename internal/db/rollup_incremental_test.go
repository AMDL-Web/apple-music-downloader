package db

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"amdl/internal/domain"
)

func TestFileWritePointLookups(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	for _, kind := range []domain.ResourceKind{domain.ResourceAlbum, domain.ResourcePlaylist} {
		plan := explainPlan(t, s.db, rollupSongSQL[kind], "r", "1")
		t.Log(kind, plan)
		if !strings.Contains(plan, "SEARCH t ") || !strings.Contains(plan, "SEARCH f ") || strings.Count(plan, "song_id=?") < 2 {
			t.Fatalf("%s rollup should seek both track and file rows by song:\n%s", kind, plan)
		}
	}
	plan := explainPlan(t, s.db, pathHolderSQL, "1.m4a", "album", "r", "1", "main")
	if !strings.Contains(plan, "idx_files_path") {
		t.Fatalf("checking the destination should not scan all files:\n%s", plan)
	}
}

func TestRollupLargeBatchAndCompletionTransitions(t *testing.T) {
	t.Parallel()
	s, ctx, stamp := openStore(t), t.Context(), now()
	var keys []domain.FileKey
	var songs []string
	for i := range maxRollupSongs + 1 {
		songs = append(songs, strconv.Itoa(i))
		keys = append(keys, mainSlot(domain.ResourceAlbum, "a", strconv.Itoa(i)))
	}
	_, err := s.AddAlbum(ctx, AlbumAdd{ID: "a", Source: domain.SourceManual, SongIDs: songs, Now: stamp})
	must(t, err)
	_, err = s.FailPendingOrRunningFiles(ctx, keys, FileFailure{Now: stamp})
	must(t, err)
	assertRollupsConsistent(t, s)
	_, err = s.ResetFiles(ctx, FileReset{Kind: domain.ResourceAlbum, ID: "a", SongIDs: songs, Now: stamp})
	must(t, err)
	assertRollupsConsistent(t, s)
	for i, key := range keys {
		must(t, s.MarkFileDone(ctx, key, FileOutcome{Path: "/music/" + songs[i], Codec: "alac", Now: stamp}))
	}
	assertRollupsConsistent(t, s) // All done, but still unresolved.
	resolved := stamp.Add(time.Minute)
	must(t, s.ApplyAlbumRead(ctx, albumRead("a", resolved, songs...)))
	addon := keys[0]
	addon.Slot = "atmos"
	must(t, s.RequestSlot(ctx, addon, resolved))
	failed := resolved.Add(time.Minute)
	_, err = s.MarkFileFailed(ctx, addon, FileFailure{Now: failed})
	must(t, err)
	a, err := s.GetAlbum(ctx, "a")
	must(t, err)
	if a.CompletedAt == nil || !a.CompletedAt.Equal(resolved) || !a.UpdatedAt.Equal(failed) || a.TracksFailed != 1 {
		t.Fatalf("addon failure should update flags but preserve completion: %+v", a)
	}
	files, err := s.DoneFiles(ctx, "", "")
	must(t, err)
	_, err = s.MarkFilesMissing(ctx, files, failed.Add(time.Minute))
	must(t, err)
	assertRollupsConsistent(t, s)
}
