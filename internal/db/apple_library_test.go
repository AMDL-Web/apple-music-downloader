package db

import (
	"context"
	"testing"

	"amdl/internal/domain"
)

func TestUpsertAppleLibraryItemsBatchTracksChangesAndPresignedArtwork(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()

	initial := []domain.AppleLibraryItem{
		{ID: "i.1", CatalogID: "1001", Name: "One", ArtistName: "Artist", AddOrder: 3, ArtworkURL: "https://example.test/{w}x{h}bb.jpg"},
		{ID: "i.2", CatalogID: "1002", Name: "Two", ArtistName: "Artist", AddOrder: 2, ArtworkURL: "https://signed.example/v1.jpg"},
		{ID: "i.3", CatalogID: "1003", Name: "Three", ArtistName: "Artist", AddOrder: 1, ArtworkURL: "https://example.test/{w}x{h}bb.jpg"},
	}
	res, err := store.UpsertAppleLibraryItems(ctx, "acct", "songs", initial, "run-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 3 || res.Changed != 0 {
		t.Fatalf("initial upsert = %+v, want added=3 changed=0", res)
	}

	// Second run: i.1 unchanged (seen_run-only fast path), i.2 pre-signed
	// artwork rotated (fingerprint unchanged, row still updated), i.3 renamed
	// (changed), i.4 added.
	second := []domain.AppleLibraryItem{
		{ID: "i.1", CatalogID: "1001", Name: "One", ArtistName: "Artist", AddOrder: 3, ArtworkURL: "https://example.test/{w}x{h}bb.jpg"},
		{ID: "i.2", CatalogID: "1002", Name: "Two", ArtistName: "Artist", AddOrder: 2, ArtworkURL: "https://signed.example/v2.jpg"},
		{ID: "i.3", CatalogID: "1003", Name: "Three (Remastered)", ArtistName: "Artist", AddOrder: 1, ArtworkURL: "https://example.test/{w}x{h}bb.jpg"},
		{ID: "i.4", CatalogID: "1004", Name: "Four", ArtistName: "Artist", AddOrder: 4, ArtworkURL: "https://example.test/{w}x{h}bb.jpg"},
	}
	res, err = store.UpsertAppleLibraryItems(ctx, "acct", "songs", second, "run-2", true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 1 || res.Changed != 1 {
		t.Fatalf("second upsert = %+v, want added=1 changed=1", res)
	}

	// All 4 items were marked seen by run-2, so DeleteAppleLibraryUnseen must remove 0.
	removed, err := store.DeleteAppleLibraryUnseen(ctx, "acct", "songs", "run-2")
	if err != nil || removed != 0 {
		t.Fatalf("DeleteAppleLibraryUnseen = (%d, %v), want (0, nil)", removed, err)
	}

	items, total, err := store.ListAppleLibrary(ctx, AppleLibraryQuery{AccountID: "acct", Kind: "songs", Sort: "added", Desc: true, Limit: 10})
	if err != nil || total != 4 {
		t.Fatalf("ListAppleLibrary = (%d, %v), want 4", total, err)
	}
	byID := make(map[string]domain.AppleLibraryItem, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}
	if byID["i.2"].ArtworkURL != "https://signed.example/v2.jpg" {
		t.Fatalf("pre-signed artwork not updated: %q", byID["i.2"].ArtworkURL)
	}
	if byID["i.3"].Name != "Three (Remastered)" {
		t.Fatalf("changed name not stored: %q", byID["i.3"].Name)
	}
}
