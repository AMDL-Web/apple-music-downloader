package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/replay"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

type replayTestCatalog struct {
	lang         string
	indexCalls   atomic.Int64
	monthsCalls  atomic.Int64
	abridgedCall atomic.Int64
	yearCalls    atomic.Int64
	monthCalls   atomic.Int64
	allTimeCalls atomic.Int64
	viewCalls    atomic.Int64
	msCalls      atomic.Int64
	shareCalls   atomic.Int64

	mu           sync.Mutex
	err          error
	lastViewOpts applemusic.ReplayViewOptions
	lastShare    applemusic.ReplayShareAssetOptions
	yearVersion  int
}

func (c *replayTestCatalog) Language() string { return c.lang }

func (c *replayTestCatalog) Storefront(_ context.Context, sf string) (applemusic.StorefrontInfo, error) {
	return applemusic.StorefrontInfo{
		ID:                    sf,
		DefaultLanguageTag:    "zh-Hans-CN",
		SupportedLanguageTags: []string{"zh-Hans-CN", "en-GB"},
	}, nil
}

func (c *replayTestCatalog) AccountStorefront(_ context.Context, _ string) (string, error) {
	return "cn", nil
}

func (c *replayTestCatalog) getErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *replayTestCatalog) ReplayIndex(_ context.Context, _ string, _ applemusic.ReplayOptions) (applemusic.ReplayIndex, error) {
	c.indexCalls.Add(1)
	if err := c.getErr(); err != nil {
		return applemusic.ReplayIndex{}, err
	}
	return applemusic.ReplayIndex{
		Items: []applemusic.ReplayIndexItem{
			{ID: "all-time", Period: "all-time", Name: "All Time"},
			{ID: "year-2026", Period: "year", Year: 2026, Name: "Replay 2026", Default: true},
		},
		Years:           []int{2026, 2025},
		HasAllTime:      true,
		FirstYear:       2025,
		DefaultPeriodID: "year-2026",
		LatestYear:      2026,
	}, nil
}

func (c *replayTestCatalog) ReplayMonths(_ context.Context, _ string, year int, _ applemusic.ReplayOptions) (applemusic.ReplayMonthIndex, error) {
	c.monthsCalls.Add(1)
	if err := c.getErr(); err != nil {
		return applemusic.ReplayMonthIndex{}, err
	}
	return applemusic.ReplayMonthIndex{
		Year:         year,
		LatestYear:   2026,
		DefaultMonth: 3,
		Months: []applemusic.ReplayMonthSummary{
			{ID: "month-2026-3", Year: year, Month: 3, Name: "March", ListenTimeInMinutes: 640, UniqueSongCount: 120},
		},
	}, nil
}

func (c *replayTestCatalog) ReplayMonthsAbridged(_ context.Context, _ string, year int, _ applemusic.ReplayOptions) ([]applemusic.ReplayMonthAbridged, error) {
	c.abridgedCall.Add(1)
	if err := c.getErr(); err != nil {
		return nil, err
	}
	return []applemusic.ReplayMonthAbridged{
		{
			ID:                  "month-2026-3",
			Year:                year,
			Month:               3,
			Name:                "March",
			ListenTimeInMinutes: 640,
			UniqueArtistCount:   30,
			TopSongs:            []applemusic.ReplayMediaRef{{ID: "song-1", Type: "songs", Name: "Song 1", ArtistName: "Aimer", ArtworkURL: "https://cdn/s1.jpg"}},
			TopArtists:          []applemusic.ReplayMediaRef{{ID: "art-1", Type: "artists", Name: "Aimer"}},
			TopAlbums:           []applemusic.ReplayMediaRef{{ID: "alb-1", Type: "albums", Name: "Album 1", ArtistName: "Aimer", ArtworkURL: "https://cdn/a1.jpg"}},
		},
	}, nil
}

func (c *replayTestCatalog) ReplayYear(_ context.Context, _ string, year int, _ applemusic.ReplayOptions) (applemusic.ReplayPeriod, error) {
	c.yearCalls.Add(1)
	if err := c.getErr(); err != nil {
		return applemusic.ReplayPeriod{}, err
	}
	if year == 2019 {
		return applemusic.ReplayPeriod{}, applemusic.ErrReplayUnavailable
	}
	c.mu.Lock()
	c.yearVersion++
	v := c.yearVersion
	c.mu.Unlock()
	return applemusic.ReplayPeriod{
		ID:                  "year-2026",
		Period:              "year",
		Year:                year,
		Name:                "Replay 2026",
		ListenTimeInMinutes: 1000 * v,
		Playlist: &applemusic.ReplayPlaylistRef{
			ID:           "pl.rp-a700f16AklzR",
			Name:         "Replay 2026",
			PlaylistType: "replay",
		},
		TopSongs: &applemusic.ReplayView{
			Name:  "top-songs",
			Count: 1,
			Items: []applemusic.ReplayEntry{
				{Rank: 1, PlayCount: 42, Item: applemusic.ReplayMediaRef{ID: "song-1", Type: "songs", Name: "Song 1", ArtistName: "Aimer", ArtworkURL: "https://cdn/s1.jpg"}},
			},
		},
		TopAlbums: &applemusic.ReplayView{
			Name:  "top-albums",
			Count: 1,
			Items: []applemusic.ReplayEntry{
				{Rank: 1, PlayCount: 20, Item: applemusic.ReplayMediaRef{ID: "alb-1", Type: "albums", Name: "Album 1", ArtistName: "Aimer", ArtworkURL: "https://cdn/a1.jpg"}},
			},
		},
		TopArtists: &applemusic.ReplayView{
			Name:  "top-artists",
			Count: 1,
			Items: []applemusic.ReplayEntry{
				{Rank: 1, ListenTimeInMinutes: 500, Item: applemusic.ReplayMediaRef{ID: "art-1", Type: "artists", Name: "Aimer", ArtworkURL: "https://cdn/aimer-404.jpg"}},
			},
		},
	}, nil
}

func (c *replayTestCatalog) ReplayMonth(_ context.Context, _ string, year, month int, _ applemusic.ReplayOptions) (applemusic.ReplayPeriod, error) {
	c.monthCalls.Add(1)
	if err := c.getErr(); err != nil {
		return applemusic.ReplayPeriod{}, err
	}
	return applemusic.ReplayPeriod{ID: "month-2026-3", Period: "month", Year: year, Month: month, ListenTimeInMinutes: 300}, nil
}

func (c *replayTestCatalog) ReplayAllTime(_ context.Context, _ string, _ applemusic.ReplayOptions) (applemusic.ReplayPeriod, error) {
	c.allTimeCalls.Add(1)
	if err := c.getErr(); err != nil {
		return applemusic.ReplayPeriod{}, err
	}
	return applemusic.ReplayPeriod{ID: "all-time", Period: "all-time", ListenTimeInMinutes: 50000}, nil
}

func (c *replayTestCatalog) ReplayViewPage(_ context.Context, _, _, viewName string, opts applemusic.ReplayViewOptions) (applemusic.ReplayView, error) {
	c.viewCalls.Add(1)
	c.mu.Lock()
	c.lastViewOpts = opts
	c.mu.Unlock()
	if err := c.getErr(); err != nil {
		return applemusic.ReplayView{}, err
	}
	return applemusic.ReplayView{
		Name:  viewName,
		Count: 2,
		Next:  "/v1/me/music-summaries/year-2026/view/" + viewName + "?offset=10",
		Items: []applemusic.ReplayEntry{
			{Rank: 1, Item: applemusic.ReplayMediaRef{ID: "song-1", Type: "songs", Name: "Song 1"}},
		},
	}, nil
}

func (c *replayTestCatalog) ReplayMilestones(_ context.Context, _ string, _ int, _ applemusic.ReplayOptions) ([]applemusic.ReplayMilestoneSnapshot, error) {
	c.msCalls.Add(1)
	if err := c.getErr(); err != nil {
		return nil, err
	}
	return []applemusic.ReplayMilestoneSnapshot{
		{
			ReplayMilestone: applemusic.ReplayMilestone{ID: "ms-1", Kind: "total-minutes-listened", Status: "achieved", Value: "5000"},
			TopSongs:        []applemusic.ReplayMediaRef{{ID: "song-1", Type: "songs", Name: "Song 1", ArtistName: "Aimer", ArtworkURL: "https://cdn/s1.jpg"}},
			TopAlbums:       []applemusic.ReplayMediaRef{{ID: "alb-1", Type: "albums", Name: "Album 1", ArtistName: "Aimer", ArtworkURL: "https://cdn/a1.jpg"}},
			TopArtists:      []applemusic.ReplayMediaRef{{ID: "art-1", Type: "artists", Name: "Aimer"}},
		},
	}, nil
}

func (c *replayTestCatalog) ReplayShareAsset(_ context.Context, _, _ string, opts applemusic.ReplayShareAssetOptions) (applemusic.ReplayShareAsset, error) {
	c.shareCalls.Add(1)
	c.mu.Lock()
	c.lastShare = opts
	c.mu.Unlock()
	if err := c.getErr(); err != nil {
		return applemusic.ReplayShareAsset{}, err
	}
	return applemusic.ReplayShareAsset{
		TemplateURL: "https://is1.mzstatic.com/share/{w}x{h}.{f}",
		URL:         "https://is1.mzstatic.com/share/1080x1920.png",
		Format:      "png",
		Width:       1080,
		Height:      1920,
	}, nil
}

func newReplayTestServer(t *testing.T, cat *replayTestCatalog, token string) (*Server, http.Handler) {
	t.Helper()
	store := openStore(t)
	if _, err := store.SyncAccounts(context.Background(), db.AccountDiscovery{
		Seen: []db.SeenAccount{
			{ID: "acc-cn", Name: "cn@icloud.com", Region: "cn"},
		},
		Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	tokens := usertoken.New()
	if token != "" {
		tokens = usertoken.NewReading(func(string) (string, error) { return token, nil })
	}
	t.Cleanup(tokens.Close)
	tokens.SetAccounts([]usertoken.Account{{ID: "acc-cn", Region: "cn", Position: 0, Active: true}})
	if err := tokens.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	svc := replay.New(cat, tokens, store)
	fakeWrap := &fakeWrapperService{
		statusResult: wrapper.Status{
			Ready: true, Listed: true, LoginSupported: true,
			Instances: []wrapper.Instance{{ID: "acc-cn", Region: "cn", Name: "cn@icloud.com"}},
		},
	}
	srv := newServer(t, Deps{
		Store:   store,
		Tokens:  tokens,
		Wrapper: fakeWrap,
		Replay:  svc,
	})
	return srv, srv.Routes()
}

func TestReplayAllSevenRoutesAndResourceMarks(t *testing.T) {
	t.Parallel()
	cat := &replayTestCatalog{lang: "en-US"}
	srv, handler := newReplayTestServer(t, cat, mutToken)
	ctx := context.Background()

	now := time.Now().UTC()
	// Seed local download records for album "alb-1" (holding "song-1") and Replay playlist "pl.rp-a700f16AklzR".
	if _, err := srv.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "alb-1", Name: "Album 1", ArtistName: "Aimer", ReleaseTrackCount: 1},
		Tracks: []domain.Track{
			{AlbumID: "alb-1", SongID: "song-1", DiscNumber: 1, TrackNumber: 1, SongNumber: 1, Name: "Song 1", Availability: domain.Available},
		},
		Storefront: "cn",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1", SongID: "song-1", Slot: domain.SlotMain,
	}, db.FileOutcome{Path: "Album 1/01.m4a", Codec: "alac", Now: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.AddPlaylist(ctx, db.PlaylistAdd{ID: "pl.rp-a700f16AklzR", Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}

	// 1. GET /api/v1/replay/index
	rec := requestJSON(t, handler, http.MethodGet, "/api/v1/replay/index", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("index = %d %s", rec.Code, rec.Body.String())
	}
	var idx domain.ReplayIndex
	if err := json.Unmarshal(rec.Body.Bytes(), &idx); err != nil {
		t.Fatal(err)
	}
	if idx.AccountID != "acc-cn" || idx.Storefront != "cn" || !idx.HasAllTime || len(idx.Years) != 2 {
		t.Fatalf("idx = %+v", idx)
	}

	// 2. GET /api/v1/replay/years/{year}/months
	rec = requestJSON(t, handler, http.MethodGet, "/api/v1/replay/years/2026/months", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("months = %d %s", rec.Code, rec.Body.String())
	}

	// 3. GET /api/v1/replay/years/{year}/abridged
	rec = requestJSON(t, handler, http.MethodGet, "/api/v1/replay/years/2026/abridged", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("abridged = %d %s", rec.Code, rec.Body.String())
	}
	var ab domain.ReplayMonthsAbridged
	if err := json.Unmarshal(rec.Body.Bytes(), &ab); err != nil {
		t.Fatal(err)
	}
	if len(ab.Months) != 1 || ab.Months[0].TopSongs[0].Resource == nil || ab.Months[0].TopAlbums[0].Resource == nil {
		t.Fatalf("abridged missing ResourceMarks: %+v", ab)
	}
	if ab.Months[0].TopArtists[0].FallbackArtworkURL != "https://cdn/a1.jpg" {
		t.Fatalf("abridged artist fallback = %q, want https://cdn/a1.jpg", ab.Months[0].TopArtists[0].FallbackArtworkURL)
	}

	// 4. GET /api/v1/replay/periods/{period_id} (year, month, all-time)
	rec = requestJSON(t, handler, http.MethodGet, "/api/v1/replay/periods/year-2026", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("period year = %d %s", rec.Code, rec.Body.String())
	}
	var period domain.ReplayPeriod
	if err := json.Unmarshal(rec.Body.Bytes(), &period); err != nil {
		t.Fatal(err)
	}
	if period.Playlist == nil || period.Playlist.Resource == nil || period.Playlist.Resource.ID != "pl.rp-a700f16AklzR" {
		t.Fatalf("playlist missing ResourceMark: %+v", period.Playlist)
	}
	if period.TopSongs.Items[0].Item.Resource == nil || period.TopSongs.Items[0].Item.Resource.SongState != domain.AudioDone {
		t.Fatalf("top song missing ResourceMark: %+v", period.TopSongs.Items[0].Item.Resource)
	}
	if period.TopAlbums.Items[0].Item.Resource == nil || period.TopAlbums.Items[0].Item.Resource.ID != "alb-1" {
		t.Fatalf("top album missing ResourceMark: %+v", period.TopAlbums.Items[0].Item.Resource)
	}
	if period.TopArtists.Items[0].Item.FallbackArtworkURL != "https://cdn/a1.jpg" {
		t.Fatalf("top artist fallback = %q", period.TopArtists.Items[0].Item.FallbackArtworkURL)
	}

	// L1 cache hit vs ?refresh=1 bypass.
	recCached := requestJSON(t, handler, http.MethodGet, "/api/v1/replay/periods/year-2026", "")
	if recCached.Code != http.StatusOK || cat.yearCalls.Load() != 1 {
		t.Fatalf("expected L1 cache hit: code=%d yearCalls=%d", recCached.Code, cat.yearCalls.Load())
	}
	recRefreshed := requestJSON(t, handler, http.MethodGet, "/api/v1/replay/periods/year-2026?refresh=1", "")
	if recRefreshed.Code != http.StatusOK || cat.yearCalls.Load() != 2 {
		t.Fatalf("expected refresh bypass: code=%d yearCalls=%d", recRefreshed.Code, cat.yearCalls.Load())
	}
	var refreshedPeriod domain.ReplayPeriod
	if err := json.Unmarshal(recRefreshed.Body.Bytes(), &refreshedPeriod); err != nil {
		t.Fatal(err)
	}
	if refreshedPeriod.ListenTimeInMinutes != 2000 {
		t.Fatalf("refreshed listen_time = %d, want 2000", refreshedPeriod.ListenTimeInMinutes)
	}

	// Month & all-time periods.
	if r := requestJSON(t, handler, http.MethodGet, "/api/v1/replay/periods/month-2026-3", ""); r.Code != http.StatusOK {
		t.Fatalf("month period = %d %s", r.Code, r.Body.String())
	}
	if r := requestJSON(t, handler, http.MethodGet, "/api/v1/replay/periods/all-time", ""); r.Code != http.StatusOK {
		t.Fatalf("all-time period = %d %s", r.Code, r.Body.String())
	}

	// 5. GET /api/v1/replay/periods/{period_id}/views/{view}
	rec = requestJSON(t, handler, http.MethodGet, "/api/v1/replay/periods/year-2026/views/top-songs?limit=250&offset=0", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("view = %d %s", rec.Code, rec.Body.String())
	}
	var vp domain.ReplayViewPage
	if err := json.Unmarshal(rec.Body.Bytes(), &vp); err != nil {
		t.Fatal(err)
	}
	if vp.Items[0].Item.Resource == nil || vp.Items[0].Item.Resource.SongState != domain.AudioDone {
		t.Fatalf("view item missing ResourceMark: %+v", vp.Items[0].Item)
	}
	if cat.lastViewOpts.Limit != 100 {
		t.Fatalf("top-songs limit = %d, want clamped 100", cat.lastViewOpts.Limit)
	}

	// 6. GET /api/v1/replay/years/{year}/milestones
	rec = requestJSON(t, handler, http.MethodGet, "/api/v1/replay/years/2026/milestones", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("milestones = %d %s", rec.Code, rec.Body.String())
	}
	var ms domain.ReplayMilestones
	if err := json.Unmarshal(rec.Body.Bytes(), &ms); err != nil {
		t.Fatal(err)
	}
	if len(ms.Milestones) != 1 || ms.Milestones[0].TopSongs[0].Resource == nil {
		t.Fatalf("milestones missing ResourceMark: %+v", ms)
	}

	// 7. GET /api/v1/replay/periods/{period_id}/share-asset
	rec = requestJSON(t, handler, http.MethodGet, "/api/v1/replay/periods/year-2026/share-asset?asset_kind=yearly-summary&color_theme=light", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("share-asset = %d %s", rec.Code, rec.Body.String())
	}
	var sa domain.ReplayShareAsset
	if err := json.Unmarshal(rec.Body.Bytes(), &sa); err != nil {
		t.Fatal(err)
	}
	if sa.Width != 1080 || sa.Height != 1920 || sa.Format != "png" || cat.lastShare.ColorTheme != "light" {
		t.Fatalf("share-asset = %+v, opts=%+v", sa, cat.lastShare)
	}
}

func TestReplayValidationErrorsAndStatusCodes(t *testing.T) {
	t.Parallel()
	cat := &replayTestCatalog{}
	_, handler := newReplayTestServer(t, cat, mutToken)

	// 400 validation errors.
	badPaths := []string{
		"/api/v1/replay/index?refresh=maybe",
		"/api/v1/replay/years/2014/months",
		"/api/v1/replay/years/abcd/abridged",
		"/api/v1/replay/years/2014/milestones",
		"/api/v1/replay/periods/bad-period",
		"/api/v1/replay/periods/month-2026-03",
		"/api/v1/replay/periods/year-2026/views/year-summary-comparison",
		"/api/v1/replay/periods/year-2026/views/not-a-view",
		"/api/v1/replay/periods/year-2026/views/top-songs?offset=-1",
		"/api/v1/replay/periods/year-2026/views/top-songs?limit=0",
		"/api/v1/replay/periods/year-2026/views/top-songs?next=https://evil.example/v1/me/music-summaries/year-2026",
		"/api/v1/replay/periods/year-2026/views/top-songs?next=/v1/me/music-summaries/../library",
		"/api/v1/replay/periods/year-2026/views/top-songs?offset=0&next=/v1/me/music-summaries/year-2026/view/top-songs",
		"/api/v1/replay/periods/year-2026/share-asset",
		"/api/v1/replay/periods/year-2026/share-asset?asset_kind=yearly-summary&color_theme=neon",
	}
	for _, p := range badPaths {
		rec := requestJSON(t, handler, http.MethodGet, p, "")
		assertErrorCode(t, rec, http.StatusBadRequest, CodeInvalidRequest)
	}

	// 404 missing account & gap year.
	assertErrorCode(t, requestJSON(t, handler, http.MethodGet, "/api/v1/replay/index?account=missing-id", ""), http.StatusNotFound, CodeAccountNotFound)
	assertErrorCode(t, requestJSON(t, handler, http.MethodGet, "/api/v1/replay/periods/year-2019", ""), http.StatusNotFound, CodeCatalogNotFound)

	// 503 token refused.
	cat.mu.Lock()
	cat.err = refusedToken{}
	cat.mu.Unlock()
	details := assertErrorCode(t, requestJSON(t, handler, http.MethodGet, "/api/v1/replay/index?refresh=1", ""), http.StatusServiceUnavailable, CodeAppleLibraryUnavailable)
	if !strings.Contains(string(details), `"token_refused"`) {
		t.Fatalf("details = %s, want token_refused", details)
	}

	// 503 no token.
	_, noTokHandler := newReplayTestServer(t, &replayTestCatalog{}, "")
	details = assertErrorCode(t, requestJSON(t, noTokHandler, http.MethodGet, "/api/v1/replay/index", ""), http.StatusServiceUnavailable, CodeAppleLibraryUnavailable)
	if !strings.Contains(string(details), `"no_token"`) {
		t.Fatalf("details = %s, want no_token", details)
	}
}

func TestReplayAccountPurgeOnTokenMutationAndDelete(t *testing.T) {
	t.Parallel()
	cat := &replayTestCatalog{}
	_, handler := newReplayTestServer(t, cat, mutToken)

	// Prime cache.
	if rec := requestJSON(t, handler, http.MethodGet, "/api/v1/replay/index?account=acc-cn", ""); rec.Code != http.StatusOK {
		t.Fatalf("prime index = %d %s", rec.Code, rec.Body.String())
	}
	if cat.indexCalls.Load() != 1 {
		t.Fatalf("indexCalls = %d, want 1", cat.indexCalls.Load())
	}

	// PUT manual token -> must purge Replay L1 cache for acc-cn!
	putBody := `{"token":"` + strings.Repeat("Z", 48) + `","mode":"override"}`
	if rec := requestJSON(t, handler, http.MethodPut, "/api/v1/accounts/acc-cn/media-user-token", putBody); rec.Code != http.StatusOK {
		t.Fatalf("set token = %d %s", rec.Code, rec.Body.String())
	}
	if rec := requestJSON(t, handler, http.MethodGet, "/api/v1/replay/index?account=acc-cn", ""); rec.Code != http.StatusOK {
		t.Fatalf("after set token = %d %s", rec.Code, rec.Body.String())
	}
	if cat.indexCalls.Load() != 2 {
		t.Fatalf("expected cache miss after token update: indexCalls=%d, want 2", cat.indexCalls.Load())
	}

	// DELETE manual token -> must purge again!
	if rec := requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/acc-cn/media-user-token", ""); rec.Code != http.StatusOK {
		t.Fatalf("clear token = %d %s", rec.Code, rec.Body.String())
	}
	if rec := requestJSON(t, handler, http.MethodGet, "/api/v1/replay/index?account=acc-cn", ""); rec.Code != http.StatusOK {
		t.Fatalf("after clear token = %d %s", rec.Code, rec.Body.String())
	}
	if cat.indexCalls.Load() != 3 {
		t.Fatalf("expected cache miss after token clear: indexCalls=%d, want 3", cat.indexCalls.Load())
	}

	// DELETE account -> purges cache and removes account (subsequent lookup 404).
	if rec := requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/acc-cn", ""); rec.Code != http.StatusOK {
		t.Fatalf("delete account = %d %s", rec.Code, rec.Body.String())
	}
	assertErrorCode(t, requestJSON(t, handler, http.MethodGet, "/api/v1/replay/index?account=acc-cn", ""), http.StatusNotFound, CodeAccountNotFound)
}
