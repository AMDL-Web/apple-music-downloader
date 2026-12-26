package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"amdl/internal/domain"
)

const timeSecond = time.Second

func TestAddPendingRejectsIncompatibleArtistStorefrontMergeAndKeepsSameRegionMerge(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := mustTime(t, "2026-12-27T01:00:00Z")

	// 1. Existing pending US artist (albums) + incoming JP artist (music_videos)
	// MUST be rejected with ErrPendingStorefrontConflict without mutating US.
	usRow, err := store.AddPending(ctx, domain.PendingAdd{
		Kind:       domain.PendingArtist,
		CatalogID:  "9001",
		Source:     domain.SourceManual,
		Include:    domain.ArtistIncludeAlbums,
		Storefront: "us",
		AddedAt:    now,
	})
	must(t, err)
	if usRow.Storefront != "us" || usRow.Include != domain.ArtistIncludeAlbums {
		t.Fatalf("initial US pending = %+v, want us/albums", usRow)
	}

	_, err = store.AddPending(ctx, domain.PendingAdd{
		Kind:       domain.PendingArtist,
		CatalogID:  "9001",
		Source:     domain.SourceManual,
		Include:    domain.ArtistIncludeMusicVideos,
		Storefront: "jp",
		AddedAt:    now.Add(timeSecond),
	})
	if !errors.Is(err, ErrPendingStorefrontConflict) {
		t.Fatalf("AddPending(jp MV) err = %v, want ErrPendingStorefrontConflict", err)
	}
	var conflictErr *PendingStorefrontConflictError
	if !errors.As(err, &conflictErr) || conflictErr.ExistingStorefront != "us" || conflictErr.RequestedStorefront != "jp" {
		t.Fatalf("conflict details = %+v, want us vs jp", conflictErr)
	}

	got, err := store.GetPending(ctx, usRow.ID)
	must(t, err)
	if got.Storefront != "us" || got.Include != domain.ArtistIncludeAlbums {
		t.Fatalf("existing US pending mutated after rejected JP merge: %+v", got)
	}

	// Unpinned ("") incoming onto explicit "us" must also be rejected.
	if _, err := store.AddPending(ctx, domain.PendingAdd{
		Kind:       domain.PendingArtist,
		CatalogID:  "9001",
		Source:     domain.SourceManual,
		Include:    domain.ArtistIncludeSingles,
		Storefront: "",
		AddedAt:    now.Add(2 * timeSecond),
	}); !errors.Is(err, ErrPendingStorefrontConflict) {
		t.Fatalf("AddPending(empty storefront) err = %v, want ErrPendingStorefrontConflict", err)
	}

	// 2. Same-region merge (us + US) MUST still work and union shelves.
	merged, err := store.AddPending(ctx, domain.PendingAdd{
		Kind:       domain.PendingArtist,
		CatalogID:  "9001",
		Source:     domain.SourceManual,
		Include:    domain.ArtistIncludeMusicVideos,
		Storefront: "US",
		AddedAt:    now.Add(3 * timeSecond),
	})
	must(t, err)
	if merged.ID != usRow.ID || merged.Storefront != "us" || merged.Include != "albums,music_videos" {
		t.Fatalf("same-region merge = %+v, want id=%d us albums,music_videos", merged, usRow.ID)
	}

	// 3. Existing unpinned ("") + incoming explicit "jp" must also be rejected
	// instead of silently hijacking the unpinned row's storefront to "jp".
	defRow, err := store.AddPending(ctx, domain.PendingAdd{
		Kind:       domain.PendingArtist,
		CatalogID:  "9002",
		Source:     domain.SourceManual,
		Include:    domain.ArtistIncludeAlbums,
		Storefront: "",
		AddedAt:    now,
	})
	must(t, err)
	if _, err := store.AddPending(ctx, domain.PendingAdd{
		Kind:       domain.PendingArtist,
		CatalogID:  "9002",
		Source:     domain.SourceManual,
		Include:    domain.ArtistIncludeMusicVideos,
		Storefront: "jp",
		AddedAt:    now.Add(timeSecond),
	}); !errors.Is(err, ErrPendingStorefrontConflict) {
		t.Fatalf("AddPending(jp) onto unpinned err = %v, want ErrPendingStorefrontConflict", err)
	}
	gotDef, err := store.GetPending(ctx, defRow.ID)
	must(t, err)
	if gotDef.Storefront != "" || gotDef.Include != domain.ArtistIncludeAlbums {
		t.Fatalf("existing unpinned pending mutated: %+v", gotDef)
	}

	// Same unpinned ("") + ("") still merges cleanly.
	mergedDef, err := store.AddPending(ctx, domain.PendingAdd{
		Kind:       domain.PendingArtist,
		CatalogID:  "9002",
		Source:     domain.SourceManual,
		Include:    domain.ArtistIncludeLive,
		Storefront: "",
		AddedAt:    now.Add(2 * timeSecond),
	})
	must(t, err)
	if mergedDef.Include != "albums,live" || mergedDef.Storefront != "" {
		t.Fatalf("unpinned same-region merge = %+v, want albums,live", mergedDef)
	}

	// 4. AddPendingBatch rolls back cleanly on incompatible storefront merge.
	err = store.AddPendingBatch(ctx, []domain.PendingAdd{
		{Kind: domain.PendingArtist, CatalogID: "9003", Source: domain.SourceManual, Include: domain.ArtistIncludeAlbums, Storefront: "us", AddedAt: now},
		{Kind: domain.PendingArtist, CatalogID: "9003", Source: domain.SourceManual, Include: domain.ArtistIncludeMusicVideos, Storefront: "jp", AddedAt: now},
	})
	if !errors.Is(err, ErrPendingStorefrontConflict) {
		t.Fatalf("AddPendingBatch cross-region err = %v, want ErrPendingStorefrontConflict", err)
	}
	rows, err := store.ListPending(ctx, "")
	must(t, err)
	for _, r := range rows {
		if r.CatalogID == "9003" {
			t.Fatalf("AddPendingBatch did not roll back conflicting artist 9003: %+v", r)
		}
	}
}
