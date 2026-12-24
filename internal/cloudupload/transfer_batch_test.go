package cloudupload_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/usertoken"
)

type batchCountingCatalog struct {
	*fakeCatalog

	mu              sync.Mutex
	albumCalls      []string
	songMetaCalls   []string
	songsBatchCalls [][]string
	isrcCalls       []string
	isrcBatchCalls  [][]string
	albumErr        map[string]error
	songsBatchErr   error
	isrcBatchErr    error
}

func (c *batchCountingCatalog) Album(ctx context.Context, storefront, albumID string) (applemusic.Collection, error) {
	c.mu.Lock()
	c.albumCalls = append(c.albumCalls, storefront+":"+albumID)
	if err, ok := c.albumErr[storefront+":"+albumID]; ok {
		c.mu.Unlock()
		return applemusic.Collection{}, err
	}
	c.mu.Unlock()
	return c.fakeCatalog.Album(ctx, storefront, albumID)
}

func (c *batchCountingCatalog) SongMetadata(ctx context.Context, storefront, songID string) (applemusic.Song, error) {
	c.mu.Lock()
	c.songMetaCalls = append(c.songMetaCalls, storefront+":"+songID)
	c.mu.Unlock()
	return c.fakeCatalog.SongMetadata(ctx, storefront, songID)
}

func (c *batchCountingCatalog) SongsByISRC(ctx context.Context, storefront, isrc string) ([]applemusic.Song, error) {
	c.mu.Lock()
	c.isrcCalls = append(c.isrcCalls, storefront+":"+isrc)
	c.mu.Unlock()
	return c.fakeCatalog.SongsByISRC(ctx, storefront, isrc)
}

func (c *batchCountingCatalog) SongsBatch(_ context.Context, storefront string, ids []string) (map[string]applemusic.Song, error) {
	c.mu.Lock()
	copied := append([]string(nil), ids...)
	c.songsBatchCalls = append(c.songsBatchCalls, copied)
	err := c.songsBatchErr
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	c.fakeCatalog.mu.Lock()
	defer c.fakeCatalog.mu.Unlock()
	out := make(map[string]applemusic.Song, len(ids))
	for _, id := range ids {
		if s, ok := c.fakeCatalog.songs[storefront+":"+id]; ok {
			out[id] = s
		}
	}
	return out, nil
}

func (c *batchCountingCatalog) SongsByISRCBatch(_ context.Context, storefront string, isrcs []string) (map[string][]applemusic.Song, error) {
	c.mu.Lock()
	copied := append([]string(nil), isrcs...)
	c.isrcBatchCalls = append(c.isrcBatchCalls, copied)
	err := c.isrcBatchErr
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	c.fakeCatalog.mu.Lock()
	defer c.fakeCatalog.mu.Unlock()
	out := make(map[string][]applemusic.Song, len(isrcs))
	for _, code := range isrcs {
		if songs, ok := c.fakeCatalog.isrcSongs[storefront+":"+code]; ok {
			out[code] = songs
		} else {
			out[code] = []applemusic.Song{}
		}
	}
	return out, nil
}

func newBatchTransferService(t *testing.T, cat cloudupload.CatalogClient) *cloudupload.Service {
	t.Helper()
	return cloudupload.New(cloudupload.Deps{
		Store: dbtest.Open(t),
		Hub:   events.NewHub(),
		Accounts: &fakeAccounts{accounts: []domain.Account{
			{ID: "acct-jp", Name: "jp@example.com", Region: "jp", Enabled: true, State: domain.AccountActive},
			{ID: "acct-us", Name: "us@example.com", Region: "us", Enabled: true, State: domain.AccountActive},
		}},
		Tokens: &fakeTokens{tokens: map[string]usertoken.Token{
			"acct-jp": {Account: "acct-jp", Value: "tok-jp", Source: usertoken.SourceWrapper},
			"acct-us": {Account: "acct-us", Value: "tok-us", Source: usertoken.SourceWrapper},
		}},
		Catalog: cat,
		TempDir: t.TempDir,
	})
}

func TestTransferBatchProbeFullAlbumSingleTargetFetch(t *testing.T) {
	t.Parallel()

	tracks := make([]applemusic.Song, 12)
	for i := range tracks {
		id := fmt.Sprintf("10%02d", i+1)
		tracks[i] = applemusic.Song{
			ID:               id,
			ISRC:             fmt.Sprintf("JPU9025%05d", i+1),
			Name:             fmt.Sprintf("Track %d", i+1),
			AlbumName:        "Full Dual Region Album",
			DurationInMillis: 210000,
			EnhancedHLS:      "https://hls.example/" + id + ".m3u8",
		}
	}

	cat := &batchCountingCatalog{
		fakeCatalog: &fakeCatalog{
			albums: map[string]applemusic.Collection{
				"jp:900": {ID: "900", Name: "Full Dual Region Album", Tracks: tracks},
				"us:900": {ID: "900", Name: "Full Dual Region Album", Tracks: tracks},
			},
		},
	}
	svc := newBatchTransferService(t, cat)

	prev, err := svc.PreviewTransfer(t.Context(), cloudupload.TransferRequest{
		AccountID: "acct-us",
		URL:       "https://music.apple.com/jp/album/full-dual-region-album/900",
	})
	if err != nil {
		t.Fatalf("PreviewTransfer: %v", err)
	}
	if prev.Summary.Total != 12 || prev.Summary.CatalogAdd != 12 || prev.Summary.Upload != 0 {
		t.Fatalf("summary = %+v, want 12 catalog_add", prev.Summary)
	}
	if len(cat.albumCalls) != 2 || cat.albumCalls[0] != "jp:900" || cat.albumCalls[1] != "us:900" {
		t.Fatalf("albumCalls = %v, want [jp:900 us:900]", cat.albumCalls)
	}
	if len(cat.songsBatchCalls) != 0 || len(cat.isrcBatchCalls) != 0 || len(cat.songMetaCalls) != 0 || len(cat.isrcCalls) != 0 {
		t.Fatalf("unexpected extra calls: songsBatch=%v isrcBatch=%v songMeta=%v isrc=%v",
			cat.songsBatchCalls, cat.isrcBatchCalls, cat.songMetaCalls, cat.isrcCalls)
	}
}

func TestTransferBatchProbePartialAlbumAndFallbacks(t *testing.T) {
	t.Parallel()

	jpTracks := []applemusic.Song{
		// 1. Playable directly in US target album (resolved in Tier 1).
		{ID: "t1", ISRC: "JPU902500001", Name: "Shared", AlbumName: "Mix", DurationInMillis: 200000, EnhancedHLS: "https://hls/jp/t1.m3u8"},
		// 2. Placeholder inside US target album, matched in Tier 3 ISRC (skips Tier 2).
		{ID: "t2", ISRC: "JPU902500002", Name: "PlaceholderISRC", AlbumName: "Mix", DurationInMillis: 200000, EnhancedHLS: "https://hls/jp/t2.m3u8"},
		// 3. Missing from US target album, playable by ID in Tier 2 SongsBatch (e.g. single release).
		{ID: "t3", ISRC: "JPU902500003", Name: "SingleByID", AlbumName: "Mix", DurationInMillis: 200000, EnhancedHLS: "https://hls/jp/t3.m3u8"},
		// 4. Missing from US target album & SongsBatch, ambiguous in Tier 3 ISRC -> upload (target_catalog_ambiguous).
		{ID: "t4", ISRC: "JPU902500004", Name: "Ambiguous", AlbumName: "Mix", DurationInMillis: 200000, EnhancedHLS: "https://hls/jp/t4.m3u8"},
		// 5. Truly JP exclusive -> upload (target_catalog_missing).
		{ID: "t5", ISRC: "JPU902500005", Name: "Exclusive", AlbumName: "Mix", DurationInMillis: 200000, EnhancedHLS: "https://hls/jp/t5.m3u8"},
	}

	cat := &batchCountingCatalog{
		fakeCatalog: &fakeCatalog{
			albums: map[string]applemusic.Collection{
				"jp:901": {ID: "901", Name: "Mix", Tracks: jpTracks},
				"us:901": {
					ID:   "901",
					Name: "Mix",
					Tracks: []applemusic.Song{
						{ID: "t1", ISRC: "JPU902500001", Name: "Shared", DurationInMillis: 200000, EnhancedHLS: "https://hls/us/t1.m3u8"},
						{ID: "t2", ISRC: "JPU902500002", Name: "PlaceholderISRC", DurationInMillis: 0, EnhancedHLS: ""},
					},
				},
			},
			songs: map[string]applemusic.Song{
				"us:t3": {ID: "t3", ISRC: "JPU902500003", Name: "SingleByID", DurationInMillis: 200000, EnhancedHLS: "https://hls/us/t3.m3u8"},
			},
			isrcSongs: map[string][]applemusic.Song{
				"us:JPU902500002": {
					{ID: "us-t2", ISRC: "JPU902500002", Name: "PlaceholderISRC", AlbumName: "Mix", DurationInMillis: 200500, EnhancedHLS: "https://hls/us/us-t2.m3u8"},
				},
				"us:JPU902500004": {
					{ID: "us-t4a", ISRC: "JPU902500004", Name: "Ambiguous", AlbumName: "Other A", DurationInMillis: 200000, EnhancedHLS: "https://hls/us/a.m3u8"},
					{ID: "us-t4b", ISRC: "JPU902500004", Name: "Ambiguous", AlbumName: "Other B", DurationInMillis: 200000, EnhancedHLS: "https://hls/us/b.m3u8"},
				},
			},
		},
	}
	svc := newBatchTransferService(t, cat)

	prev, err := svc.PreviewTransfer(t.Context(), cloudupload.TransferRequest{
		AccountID: "acct-us",
		URL:       "https://music.apple.com/jp/album/mix/901",
	})
	if err != nil {
		t.Fatalf("PreviewTransfer: %v", err)
	}
	if prev.Summary.CatalogAdd != 3 || prev.Summary.Upload != 2 {
		t.Fatalf("summary = %+v, want 3 catalog_add + 2 upload", prev.Summary)
	}

	want := []struct {
		action, targetID, reason string
	}{
		{"catalog_add", "t1", "target_catalog_playable"},
		{"catalog_add", "us-t2", "target_catalog_isrc"},
		{"catalog_add", "t3", "target_catalog_playable"},
		{"upload", "", "target_catalog_ambiguous"},
		{"upload", "", "target_catalog_missing"},
	}
	for i, w := range want {
		got := prev.Items[i]
		if got.PlannedAction != w.action || got.TargetCatalogID != w.targetID || got.Reason != w.reason {
			t.Errorf("item[%d] = (%s, %q, %s), want (%s, %q, %s)", i, got.PlannedAction, got.TargetCatalogID, got.Reason, w.action, w.targetID, w.reason)
		}
	}

	// Tier 2 must query ONLY [t3, t4, t5] in 1 batch (not t1 or placeholder t2).
	if len(cat.songsBatchCalls) != 1 || len(cat.songsBatchCalls[0]) != 3 {
		t.Fatalf("songsBatchCalls = %v, want 1 call of 3 IDs [t3 t4 t5]", cat.songsBatchCalls)
	}
	// Tier 3 must query ONLY [JPU902500002, JPU902500004, JPU902500005] in 1 batch.
	if len(cat.isrcBatchCalls) != 1 || len(cat.isrcBatchCalls[0]) != 3 {
		t.Fatalf("isrcBatchCalls = %v, want 1 call of 3 ISRCs", cat.isrcBatchCalls)
	}
	if len(cat.songMetaCalls) != 0 || len(cat.isrcCalls) != 0 {
		t.Fatalf("expected 0 serial calls, got songMeta=%v isrc=%v", cat.songMetaCalls, cat.isrcCalls)
	}
}

func TestTransferBatchProbePlaylistDeduplicatesAndSkipsTier1(t *testing.T) {
	t.Parallel()

	var tracks []applemusic.Song
	usSongs := map[string]applemusic.Song{}
	usISRCs := map[string][]applemusic.Song{}
	for i := 1; i <= 30; i++ {
		id := fmt.Sprintf("p%02d", i)
		isrc := fmt.Sprintf("JPU90251%04d", i)
		tracks = append(tracks, applemusic.Song{
			ID: id, ISRC: isrc, Name: fmt.Sprintf("P %d", i), DurationInMillis: 195000,
		})
		if i <= 15 {
			usSongs["us:"+id] = applemusic.Song{ID: id, ISRC: isrc, DurationInMillis: 195000, EnhancedHLS: "https://hls/us/" + id + ".m3u8"}
		} else if i <= 25 {
			usISRCs["us:"+isrc] = []applemusic.Song{{ID: "us-" + id, ISRC: isrc, DurationInMillis: 195000, EnhancedHLS: "https://hls/us/us-" + id + ".m3u8"}}
		}
	}
	// Add duplicate song and a music video.
	tracks = append(tracks, tracks[0], applemusic.Song{ID: "mv1", Kind: applemusic.TypeVideo, Name: "MV"})

	cat := &batchCountingCatalog{
		fakeCatalog: &fakeCatalog{
			playlists: map[string]applemusic.Collection{
				"jp:pl.u-123": {ID: "pl.u-123", Name: "Big Mix", Tracks: tracks},
			},
			songs:     usSongs,
			isrcSongs: usISRCs,
		},
	}
	svc := newBatchTransferService(t, cat)

	prev, err := svc.PreviewTransfer(t.Context(), cloudupload.TransferRequest{
		AccountID: "acct-us",
		URL:       "https://music.apple.com/jp/playlist/big-mix/pl.u-123",
	})
	if err != nil {
		t.Fatalf("PreviewTransfer: %v", err)
	}
	if prev.Summary.Total != 32 || prev.Summary.CatalogAdd != 26 || prev.Summary.Upload != 5 || prev.Summary.Unavailable != 1 {
		t.Fatalf("summary = %+v, want total=32 catalog=26 upload=5 unavailable=1", prev.Summary)
	}
	if len(cat.albumCalls) != 0 {
		t.Fatalf("playlist must skip Tier 1 Album lookup, got albumCalls=%v", cat.albumCalls)
	}
	if len(cat.songsBatchCalls) != 1 || len(cat.songsBatchCalls[0]) != 30 {
		t.Fatalf("songsBatchCalls = %v, want 1 deduplicated call of 30 IDs", cat.songsBatchCalls)
	}
	if len(cat.isrcBatchCalls) != 1 || len(cat.isrcBatchCalls[0]) != 15 {
		t.Fatalf("isrcBatchCalls = %v, want 1 call of 15 unresolved ISRCs", cat.isrcBatchCalls)
	}
}

func TestTransferBatchProbePropagatesNonNotFoundErrors(t *testing.T) {
	t.Parallel()

	boom := errors.New("ampapi: upstream 503")
	srcAlbum := applemusic.Collection{
		ID:   "902",
		Name: "Err Album",
		Tracks: []applemusic.Song{
			{ID: "e1", ISRC: "JPU902599001", Name: "E1", DurationInMillis: 180000, EnhancedHLS: "https://hls/jp/e1.m3u8"},
		},
	}

	t.Run("tier1-album-error", func(t *testing.T) {
		cat := &batchCountingCatalog{
			fakeCatalog: &fakeCatalog{albums: map[string]applemusic.Collection{"jp:902": srcAlbum}},
			albumErr:    map[string]error{"us:902": boom},
		}
		svc := newBatchTransferService(t, cat)
		if _, err := svc.PreviewTransfer(t.Context(), cloudupload.TransferRequest{
			AccountID: "acct-us", URL: "https://music.apple.com/jp/album/err/902",
		}); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})

	t.Run("tier2-songs-batch-error", func(t *testing.T) {
		cat := &batchCountingCatalog{
			fakeCatalog:   &fakeCatalog{albums: map[string]applemusic.Collection{"jp:902": srcAlbum}},
			songsBatchErr: boom,
		}
		svc := newBatchTransferService(t, cat)
		if _, err := svc.PreviewTransfer(t.Context(), cloudupload.TransferRequest{
			AccountID: "acct-us", URL: "https://music.apple.com/jp/album/err/902",
		}); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})

	t.Run("tier3-isrc-batch-error", func(t *testing.T) {
		cat := &batchCountingCatalog{
			fakeCatalog:  &fakeCatalog{albums: map[string]applemusic.Collection{"jp:902": srcAlbum}},
			isrcBatchErr: boom,
		}
		svc := newBatchTransferService(t, cat)
		if _, err := svc.PreviewTransfer(t.Context(), cloudupload.TransferRequest{
			AccountID: "acct-us", URL: "https://music.apple.com/jp/album/err/902",
		}); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
	})
}
