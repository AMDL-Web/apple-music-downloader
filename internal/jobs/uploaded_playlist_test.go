package jobs

import (
	"context"
	"testing"
	"time"

	"amdl/internal/domain"
)

func TestAddLibraryPlaylistEnqueuesUploadedSongsAndSkipsWithdrawn(t *testing.T) {
	t.Parallel()
	manager := newTestManager(t)
	ctx := context.Background()
	now := time.Now().UTC()

	const (
		accountID  = "acct-jp"
		playlistID = "p.mix1"
	)
	if _, err := manager.store.UpsertAppleLibraryItems(ctx, accountID, "playlists", []domain.AppleLibraryItem{
		{ID: playlistID, Name: "Mixed Playlist", TrackCount: 3},
	}, "run-1", true); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.ReplaceAppleLibraryPlaylistTracks(ctx, accountID, playlistID, "v1", []domain.AppleLibraryTrack{
		{Position: 0, SongID: "i.cat1", CatalogID: "1001", Name: "Catalog Track"},
		{Position: 1, SongID: "i.up1", Uploaded: true, Name: "Uploaded Track"},
		{Position: 2, SongID: "i.gone1", Uploaded: false, Name: "Withdrawn Track"},
	}); err != nil {
		t.Fatal(err)
	}

	res, ok := manager.addLibraryPlaylist(ctx, "https://music.apple.com/jp/library/playlist/"+playlistID, playlistID, nil, now)
	if !ok || res.Status != domain.SubmitPending {
		t.Fatalf("addLibraryPlaylist = (%+v, %v), want SubmitPending", res, ok)
	}

	pending, err := manager.store.ListPending(ctx, domain.PendingAddPending)
	if err != nil {
		t.Fatal(err)
	}
	gotIDs := make(map[string]bool, len(pending))
	for _, p := range pending {
		gotIDs[p.CatalogID] = true
	}
	if !gotIDs["1001"] {
		t.Fatalf("expected catalog track 1001 in pending adds, got %+v", gotIDs)
	}
	if !gotIDs["i.up1"] {
		t.Fatalf("expected uploaded track i.up1 in pending adds, got %+v", gotIDs)
	}
	if gotIDs["i.gone1"] {
		t.Fatalf("withdrawn non-uploaded track i.gone1 must be skipped, got %+v", gotIDs)
	}
}
