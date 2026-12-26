package jobs

import (
	"context"
	"slices"
	"sync"
	"testing"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
)

type regionArtistCatalog struct {
	mu         sync.Mutex
	accountSF  string
	albumsBySF map[string]map[string][]string // storefront -> include -> albumIDs
	mvsBySF    map[string][]string            // storefront -> mvIDs
	albumCalls []string
	mvCalls    []string
}

func (c *regionArtistCatalog) AccountStorefront(context.Context) (string, error) {
	return c.accountSF, nil
}

func (c *regionArtistCatalog) SongAlbumID(context.Context, string, string) (string, error) {
	return "", nonRetryableErr{msg: "unused"}
}

func (c *regionArtistCatalog) ArtistAlbumIDs(_ context.Context, storefront, artistID, include string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.albumCalls = append(c.albumCalls, storefront+"/"+artistID+"/"+include)
	if byInc := c.albumsBySF[storefront]; byInc != nil {
		if ids, ok := byInc[include]; ok {
			return slices.Clone(ids), nil
		}
	}
	return nil, nil
}

func (c *regionArtistCatalog) ArtistMusicVideoIDs(_ context.Context, storefront, artistID string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mvCalls = append(c.mvCalls, storefront+"/"+artistID)
	return slices.Clone(c.mvsBySF[storefront]), nil
}

func TestArtistPendingStorefrontConflictRefusesCrossRegionMergeAndPreservesSameRegion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, store := newRecordManager(t, &recordProcessor{dir: t.TempDir(), tracks: []string{"1"}}, config.Default())
	m.SetStorefronts(storefronts{"us", "jp"})
	cat := &regionArtistCatalog{
		accountSF: "us",
		albumsBySF: map[string]map[string][]string{
			"us": {domain.ArtistIncludeAlbums: {"us_alb_1"}},
			"jp": {domain.ArtistIncludeAlbums: {"jp_alb_1"}},
		},
		mvsBySF: map[string][]string{
			"us": {"us_mv_1"},
			"jp": {"jp_mv_1"},
		},
	}
	m.SetCatalog(cat)

	// 1. US artist albums queued first.
	r1 := m.SubmitBatchWith(ctx, []string{"artist|us|777"}, nil, SubmitOptions{ArtistInclude: domain.ArtistIncludeAlbums})
	if r1.Accepted != 1 || r1.Results[0].Status != domain.SubmitPending {
		t.Fatalf("first US artist submit = %+v", r1)
	}

	// 2. Adding JP music_videos for the SAME artist while US is pending MUST be
	// refused explicitly instead of silently merging music_videos into US!
	r2 := m.SubmitBatchWith(ctx, []string{"artist|jp|777"}, nil, SubmitOptions{ArtistInclude: domain.ArtistIncludeMusicVideos})
	if r2.Accepted != 0 || r2.Rejected != 1 || r2.Results[0].Status != domain.SubmitInvalid ||
		r2.Results[0].Error == nil || r2.Results[0].Error.Code != domain.SubmitCodePendingStorefrontConflict {
		t.Fatalf("conflicting JP MV submit = %+v, want explicit pending_storefront_conflict refusal", r2)
	}

	// Existing pending row must stay US albums only.
	rows, err := store.ListPending(ctx, domain.PendingAddPending)
	if err != nil || len(rows) != 1 || rows[0].Storefront != "us" || rows[0].Include != domain.ArtistIncludeAlbums {
		t.Fatalf("pending rows after conflict = %+v (err=%v), want single us/albums", rows, err)
	}

	// 3. Same-region US live addition MUST still merge cleanly into US!
	r3 := m.SubmitBatchWith(ctx, []string{"artist|us|777"}, nil, SubmitOptions{ArtistInclude: domain.ArtistIncludeLive})
	if r3.Accepted != 1 || r3.Results[0].Status != domain.SubmitPending {
		t.Fatalf("same-region US live submit = %+v, want pending merge", r3)
	}
	rows, err = store.ListPending(ctx, domain.PendingAddPending)
	if err != nil || len(rows) != 1 || rows[0].Storefront != "us" || rows[0].Include != "albums,live" {
		t.Fatalf("pending rows after same-region merge = %+v (err=%v), want us albums,live", rows, err)
	}

	// Resolve: MUST NOT touch music_videos in US or JP!
	cat.albumsBySF["us"]["albums,live"] = []string{"us_alb_1"}
	m.resolvePending(ctx)
	if len(cat.mvCalls) != 0 {
		t.Fatalf("unexpected music video reads after rejected JP MV merge: %v", cat.mvCalls)
	}
	if !slices.Equal(cat.albumCalls, []string{"us/777/albums,live"}) {
		t.Fatalf("album calls = %v, want [us/777/albums,live]", cat.albumCalls)
	}
}

func TestArtistStorefrontSelectionRespectsCoveredLinkAndDefaultFallback(t *testing.T) {
	t.Parallel()

	t.Run("jp-only-falls-back-us-link-to-jp-and-merges-with-jp-link", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		m, store := newRecordManager(t, &recordProcessor{dir: t.TempDir(), tracks: []string{"1"}}, config.Default())
		m.SetStorefronts(storefronts{"jp"})
		cat := &regionArtistCatalog{
			accountSF: "jp",
			albumsBySF: map[string]map[string][]string{
				"jp": {domain.ArtistIncludeAlbums: {"jp_alb_1"}},
			},
			mvsBySF: map[string][]string{
				"jp": {"jp_mv_1"},
			},
		}
		m.SetCatalog(cat)

		// Unserved US artist link falls back to default JP storefront.
		r1 := m.SubmitBatchWith(ctx, []string{"artist|us|888"}, nil, SubmitOptions{ArtistInclude: domain.ArtistIncludeAlbums})
		if r1.Accepted != 1 || r1.Results[0].Status != domain.SubmitPending {
			t.Fatalf("us link on jp-only = %+v", r1)
		}
		// Subsequent JP MV link resolves to the same JP storefront and merges cleanly.
		r2 := m.SubmitBatchWith(ctx, []string{"artist|jp|888"}, nil, SubmitOptions{ArtistInclude: domain.ArtistIncludeMusicVideos})
		if r2.Accepted != 1 || r2.Results[0].Status != domain.SubmitPending {
			t.Fatalf("jp MV link after us fallback on jp-only = %+v, want clean same-region merge", r2)
		}
		rows, err := store.ListPending(ctx, domain.PendingAddPending)
		if err != nil || len(rows) != 1 || rows[0].Storefront != "jp" || rows[0].Include != "albums,music_videos" {
			t.Fatalf("pending rows = %+v (err=%v), want jp albums,music_videos", rows, err)
		}
		m.resolvePending(ctx)
		if !slices.Equal(cat.albumCalls, []string{"jp/888/albums"}) || !slices.Equal(cat.mvCalls, []string{"jp/888"}) {
			t.Fatalf("calls: albums=%v mvs=%v, want jp only", cat.albumCalls, cat.mvCalls)
		}
		if alb, err := store.GetAlbum(ctx, "jp_alb_1"); err != nil || alb.PinnedStorefront != "jp" {
			t.Fatalf("created album pin = %q (err=%v), want jp", alb.PinnedStorefront, err)
		}
		if mv, err := store.GetMusicVideo(ctx, "jp_mv_1"); err != nil || mv.PinnedStorefront != "jp" {
			t.Fatalf("created mv pin = %q (err=%v), want jp", mv.PinnedStorefront, err)
		}
	})

	t.Run("multi-account-unserved-kr-falls-back-to-default-jp-and-conflicts-with-us", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		m, store := newRecordManager(t, &recordProcessor{dir: t.TempDir(), tracks: []string{"1"}}, config.Default())
		m.SetStorefronts(storefronts{"jp", "us"}) // jp is default, us is secondary

		r1 := m.SubmitBatchWith(ctx, []string{"artist|kr|889"}, nil, SubmitOptions{ArtistInclude: domain.ArtistIncludeAlbums})
		if r1.Accepted != 1 {
			t.Fatalf("kr fallback submit = %+v", r1)
		}
		// Now US is covered (distinct from default JP), so US MV must conflict instead of hijacking KR->JP!
		r2 := m.SubmitBatchWith(ctx, []string{"artist|us|889"}, nil, SubmitOptions{ArtistInclude: domain.ArtistIncludeMusicVideos})
		if r2.Accepted != 0 || r2.Rejected != 1 || r2.Results[0].Status != domain.SubmitInvalid ||
			r2.Results[0].Error == nil || r2.Results[0].Error.Code != domain.SubmitCodePendingStorefrontConflict {
			t.Fatalf("us submit onto kr->jp fallback = %+v, want pending_storefront_conflict", r2)
		}
		// Once KR->JP resolves and drains, a subsequent US MV submit succeeds cleanly in US.
		cat := &regionArtistCatalog{
			accountSF: "jp",
			albumsBySF: map[string]map[string][]string{
				"jp": {domain.ArtistIncludeAlbums: {"jp_alb_889"}},
			},
			mvsBySF: map[string][]string{"us": {"us_mv_889"}},
		}
		m.SetCatalog(cat)
		m.resolvePending(ctx)
		r3 := m.SubmitBatchWith(ctx, []string{"artist|us|889"}, nil, SubmitOptions{ArtistInclude: domain.ArtistIncludeMusicVideos})
		if r3.Accepted != 1 || r3.Results[0].Status != domain.SubmitPending {
			t.Fatalf("us MV after jp drained = %+v, want pending", r3)
		}
		m.resolvePending(ctx)
		if mv, err := store.GetMusicVideo(ctx, "us_mv_889"); err != nil || mv.PinnedStorefront != "us" {
			t.Fatalf("us MV after drain = %+v (err=%v), want pin=us", mv, err)
		}
	})
}

func TestRetryArtistKeepsPendingPinWhenAccountsGoOffline(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := config.Default()
	cfg.Catalog.DefaultStorefront = "jp"
	m, st := newRecordManager(t, &recordProcessor{dir: t.TempDir()}, cfg)
	m.SetStorefronts(storefronts{"us"})
	cat := &regionArtistCatalog{
		accountSF:  "jp",
		albumsBySF: map[string]map[string][]string{"us": {"albums": {"100"}}},
		mvsBySF:    map[string][]string{"us": {"101"}},
	}
	m.SetCatalog(cat)
	r := m.SubmitBatchWith(ctx, []string{"artist|us|555"}, nil, SubmitOptions{ArtistInclude: "albums,music_videos"})
	if r.Accepted != 1 {
		t.Fatalf("submit artist = %+v", r)
	}
	id := r.Results[0].PendingID
	if err := st.RecordPendingFailure(ctx, id, "temporarily unavailable", true); err != nil {
		t.Fatal(err)
	}
	m.SetStorefronts(storefronts{""})
	if err := m.RetryPending(ctx, id); err != nil {
		t.Fatal(err)
	}
	m.resolvePending(ctx)
	if a, err := st.GetAlbum(ctx, "100"); err != nil || a.PinnedStorefront != "us" {
		t.Errorf("album after retry: pin=%q, reads=%v, err=%v", a.PinnedStorefront, cat.albumCalls, err)
	}
	if v, err := st.GetMusicVideo(ctx, "101"); err != nil || v.PinnedStorefront != "us" {
		t.Errorf("MV after retry: pin=%q, reads=%v, err=%v", v.PinnedStorefront, cat.mvCalls, err)
	}
}

func TestArtistFallbackToRemoteWrapperSharesTheServedRegion(t *testing.T) {
	t.Parallel()
	m, st := newRecordManager(t, &recordProcessor{dir: t.TempDir()}, config.Default())
	tokens := usertoken.NewReading(nil)
	tokens.SetExtraRegions([]string{"jp"})
	m.SetStorefronts(tokens)
	m.SetCatalog(&regionArtistCatalog{accountSF: "jp"})
	ctx := t.Context()
	for _, url := range []string{"artist|us|556", "artist|jp|556"} {
		if r := m.SubmitBatch(ctx, []string{url}, nil); r.Accepted != 1 {
			t.Fatalf("%s refused for the same JP wrapper: %+v", url, r.Results)
		}
	}
	if rows, err := st.ListPending(ctx, ""); err != nil || len(rows) != 1 || rows[0].Storefront != "jp" {
		t.Fatalf("wrapper pending = %+v, err=%v", rows, err)
	}
}
