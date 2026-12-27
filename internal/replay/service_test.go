package replay

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

type fakeCatalog struct {
	lang          string
	storefronts   map[string]applemusic.StorefrontInfo
	acctSF        string
	acctSFErr     error
	acctSFCalls   atomic.Int64
	indexCalls    atomic.Int64
	monthsCalls   atomic.Int64
	abridgedCalls atomic.Int64
	yearCalls     atomic.Int64
	monthCalls    atomic.Int64
	allTimeCalls  atomic.Int64
	viewCalls     atomic.Int64
	msCalls       atomic.Int64
	shareCalls    atomic.Int64

	mu           sync.Mutex
	lastOpts     applemusic.ReplayOptions
	lastViewOpts applemusic.ReplayViewOptions
	lastShare    applemusic.ReplayShareAssetOptions
	lastTokens   []string

	indexFn    func(ctx context.Context, token string, opts applemusic.ReplayOptions) (applemusic.ReplayIndex, error)
	monthsFn   func(ctx context.Context, token string, year int, opts applemusic.ReplayOptions) (applemusic.ReplayMonthIndex, error)
	abridgedFn func(ctx context.Context, token string, year int, opts applemusic.ReplayOptions) ([]applemusic.ReplayMonthAbridged, error)
	yearFn     func(ctx context.Context, token string, year int, opts applemusic.ReplayOptions) (applemusic.ReplayPeriod, error)
	monthFn    func(ctx context.Context, token string, year, month int, opts applemusic.ReplayOptions) (applemusic.ReplayPeriod, error)
	allTimeFn  func(ctx context.Context, token string, opts applemusic.ReplayOptions) (applemusic.ReplayPeriod, error)
	viewFn     func(ctx context.Context, token, periodID, viewName string, opts applemusic.ReplayViewOptions) (applemusic.ReplayView, error)
	msFn       func(ctx context.Context, token string, year int, opts applemusic.ReplayOptions) ([]applemusic.ReplayMilestoneSnapshot, error)
	shareFn    func(ctx context.Context, token, periodID string, opts applemusic.ReplayShareAssetOptions) (applemusic.ReplayShareAsset, error)
}

func (f *fakeCatalog) Language() string { return f.lang }

func (f *fakeCatalog) Storefront(_ context.Context, sf string) (applemusic.StorefrontInfo, error) {
	if info, ok := f.storefronts[sf]; ok {
		return info, nil
	}
	return applemusic.StorefrontInfo{}, errors.New("unknown storefront")
}

func (f *fakeCatalog) AccountStorefront(_ context.Context, _ string) (string, error) {
	f.acctSFCalls.Add(1)
	return f.acctSF, f.acctSFErr
}

func (f *fakeCatalog) recordOpts(tok string, opts applemusic.ReplayOptions) {
	f.mu.Lock()
	f.lastOpts = opts
	f.lastTokens = append(f.lastTokens, tok)
	f.mu.Unlock()
}

func (f *fakeCatalog) ReplayIndex(ctx context.Context, tok string, opts applemusic.ReplayOptions) (applemusic.ReplayIndex, error) {
	f.indexCalls.Add(1)
	f.recordOpts(tok, opts)
	if f.indexFn != nil {
		return f.indexFn(ctx, tok, opts)
	}
	return applemusic.ReplayIndex{Years: []int{2026, 2025}, HasAllTime: true, DefaultPeriodID: "year-2026"}, nil
}

func (f *fakeCatalog) ReplayMonths(ctx context.Context, tok string, year int, opts applemusic.ReplayOptions) (applemusic.ReplayMonthIndex, error) {
	f.monthsCalls.Add(1)
	f.recordOpts(tok, opts)
	if f.monthsFn != nil {
		return f.monthsFn(ctx, tok, year, opts)
	}
	return applemusic.ReplayMonthIndex{Year: year, DefaultMonth: 3}, nil
}

func (f *fakeCatalog) ReplayMonthsAbridged(ctx context.Context, tok string, year int, opts applemusic.ReplayOptions) ([]applemusic.ReplayMonthAbridged, error) {
	f.abridgedCalls.Add(1)
	f.recordOpts(tok, opts)
	if f.abridgedFn != nil {
		return f.abridgedFn(ctx, tok, year, opts)
	}
	return []applemusic.ReplayMonthAbridged{{ID: "month-2026-1", Year: year, Month: 1}}, nil
}

func (f *fakeCatalog) ReplayYear(ctx context.Context, tok string, year int, opts applemusic.ReplayOptions) (applemusic.ReplayPeriod, error) {
	f.yearCalls.Add(1)
	f.recordOpts(tok, opts)
	if f.yearFn != nil {
		return f.yearFn(ctx, tok, year, opts)
	}
	return applemusic.ReplayPeriod{ID: "year-2026", Period: "year", Year: year}, nil
}

func (f *fakeCatalog) ReplayMonth(ctx context.Context, tok string, year, month int, opts applemusic.ReplayOptions) (applemusic.ReplayPeriod, error) {
	f.monthCalls.Add(1)
	f.recordOpts(tok, opts)
	if f.monthFn != nil {
		return f.monthFn(ctx, tok, year, month, opts)
	}
	return applemusic.ReplayPeriod{ID: "month-2026-3", Period: "month", Year: year, Month: month}, nil
}

func (f *fakeCatalog) ReplayAllTime(ctx context.Context, tok string, opts applemusic.ReplayOptions) (applemusic.ReplayPeriod, error) {
	f.allTimeCalls.Add(1)
	f.recordOpts(tok, opts)
	if f.allTimeFn != nil {
		return f.allTimeFn(ctx, tok, opts)
	}
	return applemusic.ReplayPeriod{ID: "all-time", Period: "all-time"}, nil
}

func (f *fakeCatalog) ReplayViewPage(ctx context.Context, tok, periodID, viewName string, opts applemusic.ReplayViewOptions) (applemusic.ReplayView, error) {
	f.viewCalls.Add(1)
	f.mu.Lock()
	f.lastViewOpts = opts
	f.lastTokens = append(f.lastTokens, tok)
	f.mu.Unlock()
	if f.viewFn != nil {
		return f.viewFn(ctx, tok, periodID, viewName, opts)
	}
	return applemusic.ReplayView{Name: viewName}, nil
}

func (f *fakeCatalog) ReplayMilestones(ctx context.Context, tok string, year int, opts applemusic.ReplayOptions) ([]applemusic.ReplayMilestoneSnapshot, error) {
	f.msCalls.Add(1)
	f.recordOpts(tok, opts)
	if f.msFn != nil {
		return f.msFn(ctx, tok, year, opts)
	}
	return []applemusic.ReplayMilestoneSnapshot{{ReplayMilestone: applemusic.ReplayMilestone{ID: "ms-1"}}}, nil
}

func (f *fakeCatalog) ReplayShareAsset(ctx context.Context, tok, periodID string, opts applemusic.ReplayShareAssetOptions) (applemusic.ReplayShareAsset, error) {
	f.shareCalls.Add(1)
	f.mu.Lock()
	f.lastShare = opts
	f.lastTokens = append(f.lastTokens, tok)
	f.mu.Unlock()
	if f.shareFn != nil {
		return f.shareFn(ctx, tok, periodID, opts)
	}
	return applemusic.ReplayShareAsset{
		TemplateURL: "https://example.com/{w}x{h}.{f}",
		URL:         "https://example.com/1080x1920.png",
		Format:      "png",
		Width:       1080,
		Height:      1920,
	}, nil
}

type fakeAccountStore struct {
	accounts map[string]domain.Account
}

func (f *fakeAccountStore) GetAccount(_ context.Context, id string) (domain.Account, error) {
	if a, ok := f.accounts[id]; ok {
		return a, nil
	}
	return domain.Account{}, db.ErrAccountNotFound
}

type rejectedErr struct{}

func (rejectedErr) Error() string           { return "403 Forbidden" }
func (rejectedErr) UserTokenRejected() bool { return true }

func testTokens(t *testing.T, accounts []usertoken.Account, read func(string) (string, error)) *usertoken.Provider {
	t.Helper()
	p := usertoken.NewReading(read)
	p.SetAccounts(accounts)
	t.Cleanup(p.Close)
	return p
}

func TestLanguageNegotiationStorefrontCacheAndPurge(t *testing.T) {
	t.Parallel()
	cat := &fakeCatalog{
		lang: "en-US",
		storefronts: map[string]applemusic.StorefrontInfo{
			"cn": {ID: "cn", DefaultLanguageTag: "zh-Hans-CN", SupportedLanguageTags: []string{"zh-Hans-CN", "en-GB"}},
			"jp": {ID: "jp", DefaultLanguageTag: "ja", SupportedLanguageTags: []string{"ja", "en-US"}},
		},
		acctSF: "cn",
	}
	accts := &fakeAccountStore{accounts: map[string]domain.Account{
		"acc-cn": {ID: "acc-cn", Region: "", Enabled: true, State: domain.AccountActive},
		"acc-jp": {ID: "acc-jp", Region: "jp", Enabled: true, State: domain.AccountActive},
	}}
	tokens := testTokens(t, []usertoken.Account{
		{ID: "acc-cn", Region: "", Position: 0, Active: true},
		{ID: "acc-jp", Region: "jp", Position: 1, Active: true},
	}, func(id string) (string, error) {
		return "valid-mut-token-" + id + "-1234567890", nil
	})

	svc := New(cat, tokens, accts)
	ctx := context.Background()

	// acc-cn has empty Region -> falls back to AccountStorefront ("cn") and caches it,
	// then negotiates server language "en-US" against "cn" -> "en-GB".
	idx1, err := svc.Index(ctx, "acc-cn", false)
	if err != nil {
		t.Fatalf("Index(acc-cn): %v", err)
	}
	if idx1.Storefront != "cn" || cat.acctSFCalls.Load() != 1 || cat.indexCalls.Load() != 1 {
		t.Fatalf("idx1=%+v acctSFCalls=%d indexCalls=%d", idx1, cat.acctSFCalls.Load(), cat.indexCalls.Load())
	}
	if cat.lastOpts.Storefront != "cn" || cat.lastOpts.Language != "en-GB" {
		t.Fatalf("opts = %+v, want cn / en-GB", cat.lastOpts)
	}

	// Second call hits L1 cache and reuses cached storefront (0 extra upstream calls).
	idx2, err := svc.Index(ctx, "acc-cn", false)
	if err != nil {
		t.Fatalf("Index(acc-cn) cached: %v", err)
	}
	if idx2.AccountID != "acc-cn" || cat.acctSFCalls.Load() != 1 || cat.indexCalls.Load() != 1 {
		t.Fatalf("expected cache hit: acctSFCalls=%d indexCalls=%d", cat.acctSFCalls.Load(), cat.indexCalls.Load())
	}

	// acc-jp has Region="jp", negotiates en-US -> en-US, does not touch acc-cn cache.
	if _, err := svc.Index(ctx, "acc-jp", false); err != nil {
		t.Fatalf("Index(acc-jp): %v", err)
	}
	if cat.lastOpts.Storefront != "jp" || cat.lastOpts.Language != "en-US" {
		t.Fatalf("jp opts = %+v, want jp / en-US", cat.lastOpts)
	}

	// PurgeAccount(acc-cn) evicts acc-cn cache & storefront without affecting acc-jp.
	svc.PurgeAccount("acc-cn")
	if _, err := svc.Index(ctx, "acc-jp", false); err != nil {
		t.Fatalf("Index(acc-jp) after cn purge: %v", err)
	}
	if cat.indexCalls.Load() != 2 {
		t.Fatalf("acc-jp should still be cached, indexCalls=%d", cat.indexCalls.Load())
	}
	if _, err := svc.Index(ctx, "acc-cn", false); err != nil {
		t.Fatalf("Index(acc-cn) after purge: %v", err)
	}
	if cat.indexCalls.Load() != 3 || cat.acctSFCalls.Load() != 2 {
		t.Fatalf("expected refetched cn after purge: indexCalls=%d acctSFCalls=%d", cat.indexCalls.Load(), cat.acctSFCalls.Load())
	}
}

func TestRefreshBypassesCacheWithoutClobberingOnError(t *testing.T) {
	t.Parallel()
	var fail atomic.Bool
	var ver atomic.Int64
	cat := &fakeCatalog{
		storefronts: map[string]applemusic.StorefrontInfo{
			"cn": {ID: "cn", DefaultLanguageTag: "zh-Hans-CN", SupportedLanguageTags: []string{"zh-Hans-CN"}},
		},
		yearFn: func(_ context.Context, _ string, year int, _ applemusic.ReplayOptions) (applemusic.ReplayPeriod, error) {
			if fail.Load() {
				return applemusic.ReplayPeriod{}, errors.New("upstream 502")
			}
			v := int(ver.Add(1))
			return applemusic.ReplayPeriod{ID: "year-2026", Period: "year", Year: year, ListenTimeInMinutes: v * 100}, nil
		},
	}
	accts := &fakeAccountStore{accounts: map[string]domain.Account{
		"a1": {ID: "a1", Region: "cn", Enabled: true, State: domain.AccountActive},
	}}
	tokens := testTokens(t, []usertoken.Account{{ID: "a1", Region: "cn", Active: true}}, func(string) (string, error) {
		return "valid-mut-token-a1-1234567890", nil
	})
	svc := New(cat, tokens, accts)
	ctx := context.Background()

	// Seed L1 cache.
	p1, err := svc.Period(ctx, "a1", "year-2026", false)
	if err != nil || p1.ListenTimeInMinutes != 100 {
		t.Fatalf("p1 = %+v, %v", p1, err)
	}

	// Refresh fails -> error returned, existing L1 cache remains intact.
	fail.Store(true)
	if _, err := svc.Period(ctx, "a1", "year-2026", true); err == nil {
		t.Fatal("expected refresh error")
	}
	fail.Store(false)

	// Non-refresh read STILL returns preserved cached value (100), not clobbered!
	p2, err := svc.Period(ctx, "a1", "year-2026", false)
	if err != nil || p2.ListenTimeInMinutes != 100 {
		t.Fatalf("expected preserved cache (100), got %+v, %v", p2, err)
	}

	// Successful refresh updates L1 cache to 200.
	p3, err := svc.Period(ctx, "a1", "year-2026", true)
	if err != nil || p3.ListenTimeInMinutes != 200 {
		t.Fatalf("expected refreshed value (200), got %+v, %v", p3, err)
	}
	p4, err := svc.Period(ctx, "a1", "year-2026", false)
	if err != nil || p4.ListenTimeInMinutes != 200 {
		t.Fatalf("expected updated cache (200), got %+v, %v", p4, err)
	}
}

func TestSingleRetryOnTokenRejection(t *testing.T) {
	t.Parallel()
	var nativeFetches atomic.Int64
	tokens := usertoken.New()
	t.Cleanup(tokens.Close)
	tokens.SetAccounts([]usertoken.Account{{ID: "a1", Region: "cn", Active: true}})
	tokens.UseNative(usertoken.NativeSource{
		Fetch: func(_ context.Context, _ string, force bool) (wrapper.TokenReply, error) {
			n := nativeFetches.Add(1)
			if n == 1 {
				return wrapper.TokenReply{MusicToken: "stale-mut-token-1234567890123456"}, nil
			}
			return wrapper.TokenReply{MusicToken: "fresh-mut-token-1234567890123456"}, nil
		},
	})
	cat := &fakeCatalog{
		storefronts: map[string]applemusic.StorefrontInfo{"cn": {ID: "cn", DefaultLanguageTag: "zh-Hans-CN"}},
		indexFn: func(_ context.Context, tok string, _ applemusic.ReplayOptions) (applemusic.ReplayIndex, error) {
			if tok == "stale-mut-token-1234567890123456" {
				return applemusic.ReplayIndex{}, rejectedErr{}
			}
			return applemusic.ReplayIndex{Years: []int{2026}, DefaultPeriodID: "year-2026"}, nil
		},
	}
	accts := &fakeAccountStore{accounts: map[string]domain.Account{
		"a1": {ID: "a1", Region: "cn", Enabled: true, State: domain.AccountActive},
	}}

	svc := New(cat, tokens, accts)
	idx, err := svc.Index(context.Background(), "a1", false)
	if err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if len(idx.Years) != 1 || idx.Years[0] != 2026 {
		t.Fatalf("idx = %+v", idx)
	}
	if cat.indexCalls.Load() != 2 || nativeFetches.Load() != 2 {
		t.Fatalf("indexCalls=%d nativeFetches=%d, want 2 and 2", cat.indexCalls.Load(), nativeFetches.Load())
	}
}

func TestArtistFallbackArtworkEnrichmentAndCloneIsolation(t *testing.T) {
	t.Parallel()
	cat := &fakeCatalog{
		storefronts: map[string]applemusic.StorefrontInfo{"cn": {ID: "cn", DefaultLanguageTag: "zh-Hans-CN"}},
		yearFn: func(_ context.Context, _ string, year int, _ applemusic.ReplayOptions) (applemusic.ReplayPeriod, error) {
			return applemusic.ReplayPeriod{
				ID:     "year-2026",
				Period: "year",
				Year:   year,
				TopAlbums: &applemusic.ReplayView{
					Name: "top-albums",
					Items: []applemusic.ReplayEntry{
						{Rank: 1, Item: applemusic.ReplayMediaRef{ID: "alb1", Type: "albums", Name: "Dawn", ArtistName: "Aimer", ArtworkURL: "https://cdn/aimer-album.jpg"}},
					},
				},
				TopSongs: &applemusic.ReplayView{
					Name: "top-songs",
					Items: []applemusic.ReplayEntry{
						{Rank: 1, Item: applemusic.ReplayMediaRef{ID: "s1", Type: "songs", Name: "Track", ArtistName: "MissingArt & Guest", ArtworkURL: "https://cdn/song-cover.jpg"}},
					},
				},
				TopArtists: &applemusic.ReplayView{
					Name: "top-artists",
					Items: []applemusic.ReplayEntry{
						// Non-empty artist URL still receives FallbackArtworkURL in case CDN 404s.
						{Rank: 1, Item: applemusic.ReplayMediaRef{ID: "ar1", Type: "artists", Name: "Aimer", ArtworkURL: "https://cdn/aimer-portrait-404.jpg"}},
						// Empty artist URL receives FallbackArtworkURL from song collaboration.
						{Rank: 2, Item: applemusic.ReplayMediaRef{ID: "ar2", Type: "artists", Name: "MissingArt", ArtworkURL: ""}},
					},
				},
			}, nil
		},
	}
	accts := &fakeAccountStore{accounts: map[string]domain.Account{
		"a1": {ID: "a1", Region: "cn", Enabled: true, State: domain.AccountActive},
	}}
	tokens := testTokens(t, []usertoken.Account{{ID: "a1", Region: "cn", Active: true}}, func(string) (string, error) {
		return "valid-mut-token-a1-1234567890", nil
	})
	svc := New(cat, tokens, accts)
	ctx := context.Background()

	p, err := svc.Period(ctx, "a1", "year-2026", false)
	if err != nil {
		t.Fatalf("Period: %v", err)
	}
	gotAimer := p.TopArtists.Items[0].Item
	if gotAimer.ArtworkURL != "https://cdn/aimer-portrait-404.jpg" || gotAimer.FallbackArtworkURL != "https://cdn/aimer-album.jpg" {
		t.Fatalf("Aimer = %+v, want fallback https://cdn/aimer-album.jpg", gotAimer)
	}
	gotMissing := p.TopArtists.Items[1].Item
	if gotMissing.ArtworkURL != "" || gotMissing.FallbackArtworkURL != "https://cdn/song-cover.jpg" {
		t.Fatalf("MissingArt = %+v, want fallback https://cdn/song-cover.jpg", gotMissing)
	}

	// Mutate returned ResourceMark on caller's copy and confirm cached entry stays clean.
	p.TopSongs.Items[0].Item.Resource = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "alb-mutated"}
	pCached, err := svc.Period(ctx, "a1", "year-2026", false)
	if err != nil {
		t.Fatalf("Period cached: %v", err)
	}
	if pCached.TopSongs.Items[0].Item.Resource != nil {
		t.Fatalf("cached entry mutated by caller: %+v", pCached.TopSongs.Items[0].Item.Resource)
	}
}

func TestValidationAndTTLs(t *testing.T) {
	t.Parallel()
	cat := &fakeCatalog{
		storefronts: map[string]applemusic.StorefrontInfo{"cn": {ID: "cn", DefaultLanguageTag: "zh-Hans-CN"}},
	}
	accts := &fakeAccountStore{accounts: map[string]domain.Account{
		"a1": {ID: "a1", Region: "cn", Enabled: true, State: domain.AccountActive},
	}}
	tokens := testTokens(t, []usertoken.Account{{ID: "a1", Region: "cn", Active: true}}, func(string) (string, error) {
		return "valid-mut-token-a1-1234567890", nil
	})
	svc := New(cat, tokens, accts)
	svc.SetClock(func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) })
	ctx := context.Background()

	// TTL boundaries.
	if got := svc.yearTTL(2025); got != closedPeriodTTL {
		t.Fatalf("yearTTL(2025) = %v, want %v", got, closedPeriodTTL)
	}
	if got := svc.yearTTL(2026); got != currentPeriodTTL {
		t.Fatalf("yearTTL(2026) = %v, want %v", got, currentPeriodTTL)
	}
	if got := svc.monthTTL(2026, 5); got != closedPeriodTTL {
		t.Fatalf("monthTTL(2026, 5) = %v, want %v", got, closedPeriodTTL)
	}
	if got := svc.monthTTL(2026, 6); got != currentPeriodTTL {
		t.Fatalf("monthTTL(2026, 6) = %v, want %v", got, currentPeriodTTL)
	}

	// Bad period_ids.
	for _, bad := range []string{"", "year-2014", "year-26", "month-2026-03", "month-2026-13", "month-2026-0", "../etc"} {
		if _, err := svc.Period(ctx, "a1", bad, false); !errors.As(err, new(InvalidRequestError)) {
			t.Errorf("Period(%q) err = %v, want InvalidRequestError", bad, err)
		}
	}

	// Bad views & year-summary-comparison.
	for _, bad := range []string{"", "year-summary-comparison", "unknown-view", "top_songs"} {
		if _, err := svc.ViewPage(ctx, "a1", "year-2026", bad, ViewQuery{}); !errors.As(err, new(InvalidRequestError)) {
			t.Errorf("ViewPage(%q) err = %v, want InvalidRequestError", bad, err)
		}
	}

	// SSRF / traversal next cursors.
	for _, bad := range []string{
		"https://evil.example/v1/me/music-summaries/year-2026/view/top-songs",
		"//evil.example/v1/me/music-summaries/year-2026/view/top-songs",
		"/v1/me/library/songs",
		"/v1/me/music-summaries/year-2026/../../library/songs",
		"/v1/me/music-summaries/year-2026/%2e%2e/library",
		"/v1/me/music-summaries/year-2026/view/year-summary-comparison",
	} {
		if _, err := svc.ViewPage(ctx, "a1", "year-2026", "top-songs", ViewQuery{NextURL: bad}); !errors.As(err, new(InvalidRequestError)) {
			t.Errorf("ViewPage(next=%q) err = %v, want InvalidRequestError", bad, err)
		}
	}

	// Simultaneous offset + next rejected.
	if _, err := svc.ViewPage(ctx, "a1", "year-2026", "top-songs", ViewQuery{
		Offset: 10, HasOffset: true, NextURL: "/v1/me/music-summaries/year-2026/view/top-songs?offset=10",
	}); !errors.As(err, new(InvalidRequestError)) {
		t.Fatalf("offset+next err = %v, want InvalidRequestError", err)
	}

	// Limit clamping: top-songs -> <=100, top-albums -> <=30.
	if _, err := svc.ViewPage(ctx, "a1", "year-2026", "top-songs", ViewQuery{Limit: 500}); err != nil {
		t.Fatalf("ViewPage top-songs: %v", err)
	}
	if cat.lastViewOpts.Limit != 100 {
		t.Fatalf("top-songs clamped limit = %d, want 100", cat.lastViewOpts.Limit)
	}
	if _, err := svc.ViewPage(ctx, "a1", "year-2026", "top-albums", ViewQuery{Limit: 99}); err != nil {
		t.Fatalf("ViewPage top-albums: %v", err)
	}
	if cat.lastViewOpts.Limit != 30 {
		t.Fatalf("top-albums clamped limit = %d, want 30", cat.lastViewOpts.Limit)
	}

	// Explicit missing account -> ErrAccountNotFound.
	if _, err := svc.Index(ctx, "no-such-account", false); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("missing account err = %v, want ErrAccountNotFound", err)
	}
}
