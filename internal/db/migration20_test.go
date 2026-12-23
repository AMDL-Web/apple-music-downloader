package db

import (
	"context"
	"testing"

	"amdl/internal/domain"
)

func TestMigrateTo20PersistsUploadedFlagAndIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openStore(t)

	items := []domain.AppleLibraryItem{
		{ID: "i.up1", Name: "Uploaded Song", URL: "https://music.apple.com/jp/song/i.up1", Uploaded: true, AddOrder: 2},
		{ID: "i.gone", Name: "Withdrawn Song", Uploaded: false, AddOrder: 1},
	}
	if _, err := store.UpsertAppleLibraryItems(ctx, "acct1", "songs", items, "run-1", true); err != nil {
		t.Fatalf("UpsertAppleLibraryItems: %v", err)
	}
	got, total, err := store.ListAppleLibrary(ctx, AppleLibraryQuery{AccountID: "acct1", Kind: "songs", Sort: "added", Desc: true, Limit: 10})
	if err != nil || total != 2 || len(got) != 2 {
		t.Fatalf("ListAppleLibrary = %d/%d, %v", len(got), total, err)
	}
	if !got[0].Uploaded || got[1].Uploaded {
		t.Fatalf("uploaded flags = [%v, %v], want [true, false]", got[0].Uploaded, got[1].Uploaded)
	}

	if _, err := store.UpsertAppleLibraryItems(ctx, "acct1", "playlists", []domain.AppleLibraryItem{{ID: "p.1", Name: "Mix"}}, "run-1", true); err != nil {
		t.Fatalf("Upsert playlist: %v", err)
	}
	if err := store.ReplaceAppleLibraryPlaylistTracks(ctx, "acct1", "p.1", "v1", []domain.AppleLibraryTrack{
		{Position: 0, SongID: "i.up1", URL: "https://music.apple.com/jp/song/i.up1", Name: "Uploaded Song", Uploaded: true},
		{Position: 1, SongID: "i.gone", Name: "Withdrawn Song", Uploaded: false},
	}); err != nil {
		t.Fatalf("ReplaceAppleLibraryPlaylistTracks: %v", err)
	}
	tracks, _, found, err := store.AppleLibraryPlaylistTracks(ctx, "acct1", "p.1")
	if err != nil || !found || len(tracks) != 2 {
		t.Fatalf("AppleLibraryPlaylistTracks = %d, %v, %v", len(tracks), found, err)
	}
	if !tracks[0].Uploaded || tracks[1].Uploaded {
		t.Fatalf("playlist track uploaded flags = [%v, %v], want [true, false]", tracks[0].Uploaded, tracks[1].Uploaded)
	}

	// Re-running migrateTo20 invalidates playlists holding non-catalog tracks
	// (so upgrading from v19 forces a re-read to populate uploaded flags) and
	// remains idempotent.
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateTo20(ctx, tx, migrationEnv{}); err != nil {
		_ = tx.Rollback()
		t.Fatalf("second migrateTo20: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var tv, tra string
	if err := store.readDB.QueryRowContext(ctx, `SELECT tracks_version, tracks_read_at FROM apple_library_items WHERE account_id='acct1' AND kind='playlists' AND item_id='p.1'`).Scan(&tv, &tra); err != nil {
		t.Fatal(err)
	}
	if tv != "" || tra != "" {
		t.Fatalf("playlist cache not invalidated after migrateTo20: version=%q read_at=%q", tv, tra)
	}
}
