package db

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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

func TestScanAppleLibraryOrderProjectionAndErrors(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()

	seed := []domain.AppleLibraryItem{
		{ID: "i.b", CatalogID: "2002", URL: "https://music.apple.com/us/song/2002", Name: "beta", ArtistName: "ArtB", AlbumName: "AlbB", ArtworkURL: "https://art/b.jpg", Description: "desc", Genre: "Pop", AddOrder: 10},
		{ID: "i.a2", CatalogID: "2001", URL: "https://music.apple.com/us/song/2001", Name: "Alpha", ArtistName: "ArtA", AlbumName: "AlbA", ArtworkURL: "https://art/a2.jpg", AddOrder: 10},
		{ID: "i.a1", CatalogID: "2000", URL: "https://music.apple.com/us/song/2000", Name: "alpha", ArtistName: "ArtA", AlbumName: "AlbA", ArtworkURL: "https://art/a1.jpg", AddOrder: 10},
		{ID: "i.top", CatalogID: "2003", URL: "https://music.apple.com/us/song/2003", Name: "Zeta", ArtistName: "ArtZ", AlbumName: "AlbZ", ArtworkURL: "https://art/z.jpg", AddOrder: 20},
	}
	if _, err := store.UpsertAppleLibraryItems(ctx, "acct", "songs", seed, "run-1", true); err != nil {
		t.Fatal(err)
	}
	// Other kind and other account must not leak into the scan.
	if _, err := store.UpsertAppleLibraryItems(ctx, "acct", "albums", []domain.AppleLibraryItem{
		{ID: "l.1", CatalogID: "3001", Name: "OtherKind", AddOrder: 99},
	}, "run-1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAppleLibraryItems(ctx, "other-acct", "songs", []domain.AppleLibraryItem{
		{ID: "i.other", CatalogID: "4001", Name: "OtherAcct", AddOrder: 99},
	}, "run-1", true); err != nil {
		t.Fatal(err)
	}

	listed, total, err := store.ListAppleLibrary(ctx, AppleLibraryQuery{
		AccountID: "acct", Kind: "songs", Sort: "added", Desc: true, Limit: 10,
	})
	if err != nil || total != 4 {
		t.Fatalf("ListAppleLibrary = (%d, %v), want 4", total, err)
	}

	var scanned []domain.AppleLibraryItem
	if err := store.ScanAppleLibrary(ctx, "acct", "songs", func(it domain.AppleLibraryItem) error {
		scanned = append(scanned, it)
		return nil
	}); err != nil {
		t.Fatalf("ScanAppleLibrary: %v", err)
	}
	if len(scanned) != len(listed) {
		t.Fatalf("scanned %d items, want %d", len(scanned), len(listed))
	}
	for i := range listed {
		if scanned[i].ID != listed[i].ID ||
			scanned[i].CatalogID != listed[i].CatalogID ||
			scanned[i].URL != listed[i].URL ||
			scanned[i].Name != listed[i].Name ||
			scanned[i].ArtistName != listed[i].ArtistName ||
			scanned[i].AlbumName != listed[i].AlbumName ||
			scanned[i].Kind != "songs" {
			t.Fatalf("item %d mismatch: got %+v, want projected fields of %+v", i, scanned[i], listed[i])
		}
		if scanned[i].ArtworkURL != "" || scanned[i].Description != "" || scanned[i].Genre != "" || scanned[i].AddOrder != 0 {
			t.Fatalf("item %d populated non-projected metadata: %+v", i, scanned[i])
		}
	}

	// Callback error stops iteration early and is propagated.
	stopErr := errors.New("stop early")
	visited := 0
	err = store.ScanAppleLibrary(ctx, "acct", "songs", func(domain.AppleLibraryItem) error {
		visited++
		if visited == 2 {
			return stopErr
		}
		return nil
	})
	if !errors.Is(err, stopErr) || visited != 2 {
		t.Fatalf("early stop = (%v, visited=%d), want (%v, 2)", err, visited, stopErr)
	}
}

func BenchmarkAppleLibraryScanVsOffset(b *testing.B) {
	ctx := context.Background()
	for _, n := range []int{5000, 25000} {
		b.Run(fmt.Sprintf("items=%d", n), func(b *testing.B) {
			store, err := Open(filepath.Join(b.TempDir(), "bench.db"))
			if err != nil {
				b.Fatalf("Open: %v", err)
			}
			b.Cleanup(func() { _ = store.Close() })

			const batchSize = 1000
			batch := make([]domain.AppleLibraryItem, 0, batchSize)
			for i := range n {
				batch = append(batch, domain.AppleLibraryItem{
					ID:          fmt.Sprintf("i.%06d", i),
					CatalogID:   fmt.Sprintf("%d", 1000000+i),
					URL:         fmt.Sprintf("https://music.apple.com/us/song/%d", 1000000+i),
					Name:        fmt.Sprintf("Track %06d", i),
					ArtistName:  fmt.Sprintf("Artist %03d", i%500),
					AlbumName:   fmt.Sprintf("Album %04d", i%2000),
					ArtworkURL:  "https://is1-ssl.mzstatic.com/image/thumb/Music/{w}x{h}bb.jpg",
					Description: "Cached Apple Music library entry",
					Genre:       "Pop",
					AddOrder:    int64(n - i),
				})
				if len(batch) == batchSize || i == n-1 {
					if _, err := store.UpsertAppleLibraryItems(ctx, "acct", "songs", batch, "run-1", true); err != nil {
						b.Fatalf("seed batch: %v", err)
					}
					batch = batch[:0]
				}
			}

			b.Run("offset_200", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					seen := 0
					for offset := 0; ; {
						items, total, err := store.ListAppleLibrary(ctx, AppleLibraryQuery{
							AccountID: "acct", Kind: "songs", Sort: "added", Desc: true, Limit: 200, Offset: offset,
						})
						if err != nil {
							b.Fatal(err)
						}
						if len(items) == 0 {
							break
						}
						seen += len(items)
						offset += len(items)
						if offset >= total {
							break
						}
					}
					if seen != n {
						b.Fatalf("offset scan saw %d rows, want %d", seen, n)
					}
				}
			})

			b.Run("single_pass", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					seen := 0
					if err := store.ScanAppleLibrary(ctx, "acct", "songs", func(domain.AppleLibraryItem) error {
						seen++
						return nil
					}); err != nil {
						b.Fatal(err)
					}
					if seen != n {
						b.Fatalf("single-pass scan saw %d rows, want %d", seen, n)
					}
				}
			})
		})
	}
}
