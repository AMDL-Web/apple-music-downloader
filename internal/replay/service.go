// Package replay serves Apple Music Replay summaries, views, milestones, and
// share assets for signed-in accounts behind a pure bounded in-memory L1 cache
// (no SQLite migrations and no disk cache).
package replay

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/limits"
	"amdl/internal/usertoken"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

const (
	defaultCacheBytes     int64 = 16 << 20
	constrainedCacheBytes int64 = 8 << 20

	closedPeriodTTL  = 6 * time.Hour
	currentPeriodTTL = 15 * time.Minute
	shareAssetTTL    = 10 * time.Minute

	minReplayYear = 2015
	maxReplayYear = 2999

	maxSongsViewLimit = 100
	maxOtherViewLimit = 30
	nextURLPathPrefix = "/v1/me/music-summaries/"
)

// Reason codes carried by UnavailableError (matching apple_library_unavailable).
const (
	ReasonNoToken      = "no_token"
	ReasonTokenRefused = "token_refused"
)

// ErrAccountNotFound is returned when an explicit account ID does not exist.
var ErrAccountNotFound = errors.New("account not found")

// InvalidRequestError reports malformed Replay path or query parameters (400).
type InvalidRequestError struct {
	Message string
}

func (e InvalidRequestError) Error() string { return e.Message }

// UnavailableError reports that Replay cannot be read for an account because
// there is no usable media-user-token or Apple refused it (503).
type UnavailableError struct {
	Reason string
}

func (e UnavailableError) Error() string {
	switch e.Reason {
	case ReasonTokenRefused:
		return "Apple Music refused this account's media-user-token"
	default:
		return "no usable media-user-token is available for this account"
	}
}

// Catalog is the subset of *applemusic.CatalogClient used by Service.
type Catalog interface {
	Language() string
	Storefront(ctx context.Context, storefront string) (applemusic.StorefrontInfo, error)
	AccountStorefront(ctx context.Context, mediaUserToken string) (string, error)
	ReplayIndex(ctx context.Context, mediaUserToken string, opts applemusic.ReplayOptions) (applemusic.ReplayIndex, error)
	ReplayMonths(ctx context.Context, mediaUserToken string, year int, opts applemusic.ReplayOptions) (applemusic.ReplayMonthIndex, error)
	ReplayMonthsAbridged(ctx context.Context, mediaUserToken string, year int, opts applemusic.ReplayOptions) ([]applemusic.ReplayMonthAbridged, error)
	ReplayYear(ctx context.Context, mediaUserToken string, year int, opts applemusic.ReplayOptions) (applemusic.ReplayPeriod, error)
	ReplayMonth(ctx context.Context, mediaUserToken string, year, month int, opts applemusic.ReplayOptions) (applemusic.ReplayPeriod, error)
	ReplayAllTime(ctx context.Context, mediaUserToken string, opts applemusic.ReplayOptions) (applemusic.ReplayPeriod, error)
	ReplayViewPage(ctx context.Context, mediaUserToken, periodID, viewName string, opts applemusic.ReplayViewOptions) (applemusic.ReplayView, error)
	ReplayMilestones(ctx context.Context, mediaUserToken string, year int, opts applemusic.ReplayOptions) ([]applemusic.ReplayMilestoneSnapshot, error)
	ReplayShareAsset(ctx context.Context, mediaUserToken, periodID string, opts applemusic.ReplayShareAssetOptions) (applemusic.ReplayShareAsset, error)
}

// AccountStore looks up stored account metadata (satisfied by *db.Store).
type AccountStore interface {
	GetAccount(ctx context.Context, id string) (domain.Account, error)
}

// ViewQuery configures a paginated Replay view request.
type ViewQuery struct {
	Offset    int
	HasOffset bool
	Limit     int
	NextURL   string
	Refresh   bool
}

// ShareAssetQuery configures a Replay share-asset request.
type ShareAssetQuery struct {
	AssetKind   string
	ColorTheme  string
	Scheme      string
	PriorScheme string
	Value       string
}

type cacheKey struct {
	accountID  string
	storefront string
	language   string
	kind       string
	target     string
	params     string
}

// Service serves Apple Music Replay reads with a bounded in-memory L1 cache,
// storefront/language negotiation, usertoken pass management, and artist
// fallback artwork enrichment.
type Service struct {
	catalog  Catalog
	tokens   *usertoken.Provider
	accounts AccountStore
	cache    *ampapi.Cache[cacheKey, any]
	now      func() time.Time

	sfMu        sync.RWMutex
	storefronts map[string]string
}

// New constructs a Replay Service backed by a byte-bounded L1 in-memory cache
// (16 MiB default, 8 MiB under constrained memory).
func New(catalog Catalog, tokens *usertoken.Provider, accounts AccountStore) *Service {
	maxBytes := defaultCacheBytes
	if limits.ConstrainedMemory() {
		maxBytes = constrainedCacheBytes
	}
	return &Service{
		catalog:     catalog,
		tokens:      tokens,
		accounts:    accounts,
		cache:       ampapi.NewCache[cacheKey, any](maxBytes),
		now:         time.Now,
		storefronts: make(map[string]string),
	}
}

// SetClock overrides the service clock (for tests).
func (s *Service) SetClock(now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	s.now = now
}

// PurgeAccount evicts all cached L1 Replay entries and cached storefront
// resolution for accountID.
func (s *Service) PurgeAccount(accountID string) {
	if s == nil {
		return
	}
	id := strings.TrimSpace(accountID)
	if id == "" {
		return
	}
	s.cache.DeleteFunc(func(k cacheKey) bool {
		return k.accountID == id || (id == domain.ImplicitAccountID && k.accountID == "")
	})
	s.sfMu.Lock()
	delete(s.storefronts, id)
	if id == domain.ImplicitAccountID {
		delete(s.storefronts, "")
	}
	s.sfMu.Unlock()
}

// PurgeAll drops every cached L1 entry and storefront resolution.
func (s *Service) PurgeAll() {
	if s == nil {
		return
	}
	s.cache.Clear()
	s.sfMu.Lock()
	clear(s.storefronts)
	s.sfMu.Unlock()
}

type resolvedAccount struct {
	accountID  string
	storefront string
	language   string
	pass       *usertoken.Pass
}

func (s *Service) resolveAccount(ctx context.Context, rawAccount string) (resolvedAccount, context.Context, context.CancelFunc, error) {
	if s == nil || s.catalog == nil || s.tokens == nil {
		return resolvedAccount{}, ctx, func() {}, UnavailableError{Reason: ReasonNoToken}
	}
	accountID := strings.TrimSpace(rawAccount)
	explicit := accountID != ""
	if accountID == "" {
		accountID = s.tokens.DefaultAccount()
	}

	var storefront string
	if s.accounts != nil && accountID != "" {
		acct, err := s.accounts.GetAccount(ctx, accountID)
		if err != nil {
			if errors.Is(err, db.ErrAccountNotFound) || errors.Is(err, sql.ErrNoRows) {
				if explicit && accountID != domain.ImplicitAccountID {
					return resolvedAccount{}, ctx, func() {}, fmt.Errorf("%w: %s", ErrAccountNotFound, accountID)
				}
			} else {
				return resolvedAccount{}, ctx, func() {}, err
			}
		} else {
			if !acct.Enabled {
				return resolvedAccount{}, ctx, func() {}, UnavailableError{Reason: ReasonNoToken}
			}
			storefront = strings.ToLower(strings.TrimSpace(acct.Region))
		}
	}

	pass := s.tokens.BeginPass(ctx, accountID)
	if pass == nil {
		return resolvedAccount{}, ctx, func() {}, UnavailableError{Reason: ReasonNoToken}
	}
	callCtx, release := pass.Bind(ctx)

	if !ampapi.ValidStorefront(storefront) {
		storefront = s.cachedStorefront(accountID)
	}
	if !ampapi.ValidStorefront(storefront) {
		sf, err := runWithPass(callCtx, pass, func(c context.Context, tok string) (string, error) {
			return s.catalog.AccountStorefront(c, tok)
		})
		if err != nil {
			if applemusic.IsUserTokenRejected(err) {
				release()
				return resolvedAccount{}, ctx, func() {}, UnavailableError{Reason: ReasonTokenRefused}
			}
			if callCtx.Err() != nil {
				release()
				return resolvedAccount{}, ctx, func() {}, callCtx.Err()
			}
			// Transient storefront lookup errors do not prevent /v1/me/music-summaries
			// calls from succeeding; fall back to un-negotiated server language.
			sf = ""
		}
		sf = strings.ToLower(strings.TrimSpace(sf))
		if ampapi.ValidStorefront(sf) {
			storefront = sf
			if pass.Current() {
				s.cacheStorefront(accountID, sf)
			}
		}
	}

	lang := s.negotiateLanguage(callCtx, storefront)
	return resolvedAccount{
		accountID:  accountID,
		storefront: storefront,
		language:   lang,
		pass:       pass,
	}, callCtx, release, nil
}

func (s *Service) cachedStorefront(accountID string) string {
	s.sfMu.RLock()
	sf := s.storefronts[accountID]
	s.sfMu.RUnlock()
	return sf
}

func (s *Service) cacheStorefront(accountID, storefront string) {
	s.sfMu.Lock()
	s.storefronts[accountID] = storefront
	s.sfMu.Unlock()
}

func (s *Service) negotiateLanguage(ctx context.Context, storefront string) string {
	pref := strings.TrimSpace(s.catalog.Language())
	if !ampapi.ValidStorefront(storefront) {
		return pref
	}
	info, err := s.catalog.Storefront(ctx, storefront)
	if err != nil {
		return pref
	}
	if resolved := ampapi.ResolveLanguage(pref, info); resolved != "" {
		return resolved
	}
	return pref
}

func runWithPass[T any](ctx context.Context, pass *usertoken.Pass, fn func(context.Context, string) (T, error)) (T, error) {
	var zero T
	res, err := fn(ctx, pass.Initial())
	if err != nil && applemusic.IsUserTokenRejected(err) {
		if !pass.TriedNativeRefresh() {
			if refreshed, rerr := pass.Refresh(ctx, pass.Initial()); rerr == nil && refreshed != "" && refreshed != pass.Initial() {
				res, err = fn(ctx, refreshed)
			}
		}
		if err != nil && applemusic.IsUserTokenRejected(err) {
			pass.Reject()
			return zero, err
		}
	}
	return res, err
}

func mapUpstreamErr(err error) error {
	if err == nil {
		return nil
	}
	if applemusic.IsUserTokenRejected(err) {
		return UnavailableError{Reason: ReasonTokenRefused}
	}
	return err
}

func (s *Service) fetchCached(
	ctx context.Context,
	key cacheKey,
	ttl time.Duration,
	refresh bool,
	fetch func(context.Context) (any, error),
) (any, error) {
	if refresh {
		val, err := fetch(ctx)
		if err != nil {
			return nil, mapUpstreamErr(err)
		}
		s.cache.Put(key, val, cacheValueCost(val), ttl)
		return val, nil
	}
	val, err := s.cache.Do(ctx, key, ttl, cacheValueCost, fetch)
	if err != nil {
		return nil, mapUpstreamErr(err)
	}
	return val, nil
}

func (s *Service) yearTTL(year int) time.Duration {
	if year < s.now().Year() {
		return closedPeriodTTL
	}
	return currentPeriodTTL
}

func (s *Service) monthTTL(year, month int) time.Duration {
	now := s.now()
	if year < now.Year() || (year == now.Year() && month < int(now.Month())) {
		return closedPeriodTTL
	}
	return currentPeriodTTL
}

func (s *Service) periodTTL(p parsedPeriod) time.Duration {
	switch p.kind {
	case periodYear:
		return s.yearTTL(p.year)
	case periodMonth:
		return s.monthTTL(p.year, p.month)
	default:
		return currentPeriodTTL
	}
}

// Index returns the user's available Replay years and All-Time summary.
func (s *Service) Index(ctx context.Context, account string, refresh bool) (domain.ReplayIndex, error) {
	acc, callCtx, release, err := s.resolveAccount(ctx, account)
	if err != nil {
		return domain.ReplayIndex{}, err
	}
	defer release()

	tz := s.now().Format("-07:00")
	key := cacheKey{
		accountID:  acc.accountID,
		storefront: acc.storefront,
		language:   acc.language,
		kind:       "index",
	}
	val, err := s.fetchCached(callCtx, key, currentPeriodTTL, refresh, func(fctx context.Context) (any, error) {
		raw, err := runWithPass(fctx, acc.pass, func(c context.Context, tok string) (applemusic.ReplayIndex, error) {
			return s.catalog.ReplayIndex(c, tok, applemusic.ReplayOptions{
				Storefront: acc.storefront,
				Language:   acc.language,
				Timezone:   tz,
			})
		})
		if err != nil {
			return nil, err
		}
		return toIndexDTO(acc.accountID, acc.storefront, raw), nil
	})
	if err != nil {
		return domain.ReplayIndex{}, err
	}
	return cloneIndex(val.(domain.ReplayIndex)), nil
}

// Months returns the 12-month Replay availability index for year.
func (s *Service) Months(ctx context.Context, account string, year int, refresh bool) (domain.ReplayMonthIndex, error) {
	if err := ValidateYear(year); err != nil {
		return domain.ReplayMonthIndex{}, err
	}
	acc, callCtx, release, err := s.resolveAccount(ctx, account)
	if err != nil {
		return domain.ReplayMonthIndex{}, err
	}
	defer release()

	key := cacheKey{
		accountID:  acc.accountID,
		storefront: acc.storefront,
		language:   acc.language,
		kind:       "months",
		target:     strconv.Itoa(year),
	}
	val, err := s.fetchCached(callCtx, key, s.yearTTL(year), refresh, func(fctx context.Context) (any, error) {
		raw, err := runWithPass(fctx, acc.pass, func(c context.Context, tok string) (applemusic.ReplayMonthIndex, error) {
			return s.catalog.ReplayMonths(c, tok, year, applemusic.ReplayOptions{
				Storefront: acc.storefront,
				Language:   acc.language,
			})
		})
		if err != nil {
			return nil, err
		}
		return toMonthIndexDTO(acc.accountID, acc.storefront, raw), nil
	})
	if err != nil {
		return domain.ReplayMonthIndex{}, err
	}
	return cloneMonthIndex(val.(domain.ReplayMonthIndex)), nil
}

// MonthsAbridged returns the abridged monthly breakdown used by Highlight Reel.
func (s *Service) MonthsAbridged(ctx context.Context, account string, year int, refresh bool) (domain.ReplayMonthsAbridged, error) {
	if err := ValidateYear(year); err != nil {
		return domain.ReplayMonthsAbridged{}, err
	}
	acc, callCtx, release, err := s.resolveAccount(ctx, account)
	if err != nil {
		return domain.ReplayMonthsAbridged{}, err
	}
	defer release()

	key := cacheKey{
		accountID:  acc.accountID,
		storefront: acc.storefront,
		language:   acc.language,
		kind:       "abridged",
		target:     strconv.Itoa(year),
	}
	val, err := s.fetchCached(callCtx, key, s.yearTTL(year), refresh, func(fctx context.Context) (any, error) {
		raw, err := runWithPass(fctx, acc.pass, func(c context.Context, tok string) ([]applemusic.ReplayMonthAbridged, error) {
			return s.catalog.ReplayMonthsAbridged(c, tok, year, applemusic.ReplayOptions{
				Storefront: acc.storefront,
				Language:   acc.language,
			})
		})
		if err != nil {
			return nil, err
		}
		return toMonthsAbridgedDTO(acc.accountID, acc.storefront, year, raw), nil
	})
	if err != nil {
		return domain.ReplayMonthsAbridged{}, err
	}
	return cloneMonthsAbridged(val.(domain.ReplayMonthsAbridged)), nil
}

// Period returns the full Replay summary for year-YYYY, month-YYYY-M, or all-time.
func (s *Service) Period(ctx context.Context, account, periodID string, refresh bool) (domain.ReplayPeriod, error) {
	parsed, err := parsePeriodID(periodID)
	if err != nil {
		return domain.ReplayPeriod{}, err
	}
	acc, callCtx, release, err := s.resolveAccount(ctx, account)
	if err != nil {
		return domain.ReplayPeriod{}, err
	}
	defer release()

	key := cacheKey{
		accountID:  acc.accountID,
		storefront: acc.storefront,
		language:   acc.language,
		kind:       "period",
		target:     parsed.id,
	}
	opts := applemusic.ReplayOptions{
		Storefront: acc.storefront,
		Language:   acc.language,
	}
	val, err := s.fetchCached(callCtx, key, s.periodTTL(parsed), refresh, func(fctx context.Context) (any, error) {
		raw, err := runWithPass(fctx, acc.pass, func(c context.Context, tok string) (applemusic.ReplayPeriod, error) {
			switch parsed.kind {
			case periodYear:
				return s.catalog.ReplayYear(c, tok, parsed.year, opts)
			case periodMonth:
				return s.catalog.ReplayMonth(c, tok, parsed.year, parsed.month, opts)
			default:
				return s.catalog.ReplayAllTime(c, tok, opts)
			}
		})
		if err != nil {
			return nil, err
		}
		return toPeriodDTO(acc.accountID, acc.storefront, raw), nil
	})
	if err != nil {
		return domain.ReplayPeriod{}, err
	}
	return clonePeriod(val.(domain.ReplayPeriod)), nil
}

// ViewPage returns one paginated page of a Replay view.
func (s *Service) ViewPage(ctx context.Context, account, periodID, viewName string, q ViewQuery) (domain.ReplayViewPage, error) {
	parsed, err := parsePeriodID(periodID)
	if err != nil {
		return domain.ReplayViewPage{}, err
	}
	view, err := ValidateViewName(viewName)
	if err != nil {
		return domain.ReplayViewPage{}, err
	}
	if q.Offset < 0 {
		return domain.ReplayViewPage{}, InvalidRequestError{Message: "offset must be 0 or greater"}
	}
	nextRaw := strings.TrimSpace(q.NextURL)
	if (q.HasOffset || q.Offset > 0) && nextRaw != "" {
		return domain.ReplayViewPage{}, InvalidRequestError{Message: "offset and next cannot be used together"}
	}
	if nextRaw != "" {
		if err := ValidateNextURL(nextRaw); err != nil {
			return domain.ReplayViewPage{}, err
		}
	}
	maxLimit := ViewMaxLimit(view)
	limit := q.Limit
	if limit < 0 {
		return domain.ReplayViewPage{}, InvalidRequestError{Message: "limit must be positive"}
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	if limit == 0 && nextRaw == "" {
		limit = maxLimit
	}

	acc, callCtx, release, err := s.resolveAccount(ctx, account)
	if err != nil {
		return domain.ReplayViewPage{}, err
	}
	defer release()

	paramsKey := fmt.Sprintf("o=%d&l=%d&n=%s", q.Offset, limit, nextRaw)
	key := cacheKey{
		accountID:  acc.accountID,
		storefront: acc.storefront,
		language:   acc.language,
		kind:       "view",
		target:     parsed.id + "|" + view,
		params:     paramsKey,
	}
	val, err := s.fetchCached(callCtx, key, s.periodTTL(parsed), q.Refresh, func(fctx context.Context) (any, error) {
		raw, err := runWithPass(fctx, acc.pass, func(c context.Context, tok string) (applemusic.ReplayView, error) {
			return s.catalog.ReplayViewPage(c, tok, parsed.id, view, applemusic.ReplayViewOptions{
				Storefront: acc.storefront,
				Language:   acc.language,
				Offset:     q.Offset,
				Limit:      limit,
				NextURL:    nextRaw,
			})
		})
		if err != nil {
			return nil, err
		}
		dto := domain.ReplayViewPage{
			AccountID:  acc.accountID,
			Storefront: acc.storefront,
			PeriodID:   parsed.id,
			ReplayView: *toViewDTO(&raw),
		}
		var coverIdx *artistCoverIndex
		if cachedPeriod, ok := s.cache.Get(cacheKey{
			accountID:  acc.accountID,
			storefront: acc.storefront,
			language:   acc.language,
			kind:       "period",
			target:     parsed.id,
		}); ok {
			p := cachedPeriod.(domain.ReplayPeriod)
			coverIdx = buildPeriodArtistCoverIndex(&p)
		}
		enrichViewArtistFallbacks(&dto.ReplayView, coverIdx)
		return dto, nil
	})
	if err != nil {
		return domain.ReplayViewPage{}, err
	}
	return cloneViewPage(val.(domain.ReplayViewPage)), nil
}

// Milestones returns achieved milestones for year with historical Top-3 snapshots.
func (s *Service) Milestones(ctx context.Context, account string, year int, refresh bool) (domain.ReplayMilestones, error) {
	if err := ValidateYear(year); err != nil {
		return domain.ReplayMilestones{}, err
	}
	acc, callCtx, release, err := s.resolveAccount(ctx, account)
	if err != nil {
		return domain.ReplayMilestones{}, err
	}
	defer release()

	key := cacheKey{
		accountID:  acc.accountID,
		storefront: acc.storefront,
		language:   acc.language,
		kind:       "milestones",
		target:     strconv.Itoa(year),
	}
	val, err := s.fetchCached(callCtx, key, s.yearTTL(year), refresh, func(fctx context.Context) (any, error) {
		raw, err := runWithPass(fctx, acc.pass, func(c context.Context, tok string) ([]applemusic.ReplayMilestoneSnapshot, error) {
			return s.catalog.ReplayMilestones(c, tok, year, applemusic.ReplayOptions{
				Storefront: acc.storefront,
				Language:   acc.language,
			})
		})
		if err != nil {
			return nil, err
		}
		return toMilestonesDTO(acc.accountID, acc.storefront, year, raw), nil
	})
	if err != nil {
		return domain.ReplayMilestones{}, err
	}
	return cloneMilestones(val.(domain.ReplayMilestones)), nil
}

// ShareAsset generates a 1080x1920 PNG share image URL for periodID.
func (s *Service) ShareAsset(ctx context.Context, account, periodID string, q ShareAssetQuery) (domain.ReplayShareAsset, error) {
	parsed, err := parsePeriodID(periodID)
	if err != nil {
		return domain.ReplayShareAsset{}, err
	}
	assetKind := strings.TrimSpace(q.AssetKind)
	if assetKind == "" {
		return domain.ReplayShareAsset{}, InvalidRequestError{Message: "asset_kind is required"}
	}
	if !isSafeToken(assetKind, 64) {
		return domain.ReplayShareAsset{}, InvalidRequestError{Message: fmt.Sprintf("invalid asset_kind %q", q.AssetKind)}
	}
	colorTheme := strings.ToLower(strings.TrimSpace(q.ColorTheme))
	if colorTheme == "" {
		colorTheme = "dark"
	}
	if colorTheme != "dark" && colorTheme != "light" {
		return domain.ReplayShareAsset{}, InvalidRequestError{Message: "color_theme must be dark or light"}
	}
	scheme := strings.TrimSpace(q.Scheme)
	if scheme == "" {
		scheme = applemusic.ReplayColorScheme(parsed.id)
	} else if !isSafeToken(scheme, 32) {
		return domain.ReplayShareAsset{}, InvalidRequestError{Message: fmt.Sprintf("invalid scheme %q", q.Scheme)}
	}
	priorScheme := strings.TrimSpace(q.PriorScheme)
	if priorScheme != "" && !isSafeToken(priorScheme, 32) {
		return domain.ReplayShareAsset{}, InvalidRequestError{Message: fmt.Sprintf("invalid prior_scheme %q", q.PriorScheme)}
	}
	value := strings.TrimSpace(q.Value)
	if len(value) > 128 {
		return domain.ReplayShareAsset{}, InvalidRequestError{Message: "value must be at most 128 characters"}
	}

	acc, callCtx, release, err := s.resolveAccount(ctx, account)
	if err != nil {
		return domain.ReplayShareAsset{}, err
	}
	defer release()

	paramsKey := fmt.Sprintf("k=%s&t=%s&s=%s&p=%s&v=%s", assetKind, colorTheme, scheme, priorScheme, value)
	key := cacheKey{
		accountID:  acc.accountID,
		storefront: acc.storefront,
		language:   acc.language,
		kind:       "share",
		target:     parsed.id,
		params:     paramsKey,
	}
	val, err := s.fetchCached(callCtx, key, shareAssetTTL, false, func(fctx context.Context) (any, error) {
		raw, err := runWithPass(fctx, acc.pass, func(c context.Context, tok string) (applemusic.ReplayShareAsset, error) {
			return s.catalog.ReplayShareAsset(c, tok, parsed.id, applemusic.ReplayShareAssetOptions{
				Storefront:                     acc.storefront,
				Language:                       acc.language,
				AssetKind:                      assetKind,
				ColorTheme:                     colorTheme,
				BackgroundColorScheme:          scheme,
				PriorYearBackgroundColorScheme: priorScheme,
				Value:                          value,
			})
		})
		if err != nil {
			return nil, err
		}
		return domain.ReplayShareAsset{
			AccountID:   acc.accountID,
			Storefront:  acc.storefront,
			PeriodID:    parsed.id,
			TemplateURL: raw.TemplateURL,
			URL:         raw.URL,
			Format:      raw.Format,
			Width:       raw.Width,
			Height:      raw.Height,
		}, nil
	})
	if err != nil {
		return domain.ReplayShareAsset{}, err
	}
	return val.(domain.ReplayShareAsset), nil
}

// ---------------------------------------------------------------------------
// Validation Helpers
// ---------------------------------------------------------------------------

type periodKind uint8

const (
	periodAllTime periodKind = iota
	periodYear
	periodMonth
)

type parsedPeriod struct {
	id    string
	kind  periodKind
	year  int
	month int
}

// ValidateYear checks that year is within Apple Music Replay's supported bounds.
func ValidateYear(year int) error {
	if year < minReplayYear || year > maxReplayYear {
		return InvalidRequestError{Message: fmt.Sprintf("year must be between %d and %d", minReplayYear, maxReplayYear)}
	}
	return nil
}

// ValidatePeriodID validates "all-time", "year-YYYY", or "month-YYYY-M".
func ValidatePeriodID(periodID string) (string, error) {
	p, err := parsePeriodID(periodID)
	if err != nil {
		return "", err
	}
	return p.id, nil
}

func parsePeriodID(periodID string) (parsedPeriod, error) {
	id := strings.TrimSpace(periodID)
	if id == "all-time" {
		return parsedPeriod{id: id, kind: periodAllTime}, nil
	}
	if strings.HasPrefix(id, "year-") {
		ys := strings.TrimPrefix(id, "year-")
		if len(ys) == 4 && isASCIIDigits(ys) {
			if y, err := strconv.Atoi(ys); err == nil && ValidateYear(y) == nil {
				return parsedPeriod{id: id, kind: periodYear, year: y}, nil
			}
		}
		return parsedPeriod{}, InvalidRequestError{Message: fmt.Sprintf("invalid period_id %q: expected all-time, year-YYYY, or month-YYYY-M", periodID)}
	}
	if strings.HasPrefix(id, "month-") {
		rest := strings.TrimPrefix(id, "month-")
		ys, ms, ok := strings.Cut(rest, "-")
		if ok && len(ys) == 4 && isASCIIDigits(ys) && len(ms) >= 1 && len(ms) <= 2 && isASCIIDigits(ms) {
			y, yerr := strconv.Atoi(ys)
			m, merr := strconv.Atoi(ms)
			if yerr == nil && merr == nil && ValidateYear(y) == nil && m >= 1 && m <= 12 && strconv.Itoa(m) == ms {
				return parsedPeriod{id: id, kind: periodMonth, year: y, month: m}, nil
			}
		}
		return parsedPeriod{}, InvalidRequestError{Message: fmt.Sprintf("invalid period_id %q: expected all-time, year-YYYY, or month-YYYY-M", periodID)}
	}
	return parsedPeriod{}, InvalidRequestError{Message: fmt.Sprintf("invalid period_id %q: expected all-time, year-YYYY, or month-YYYY-M", periodID)}
}

var allowedReplayViews = map[string]bool{
	"top-songs":                           true,
	"top-songs-for-months":                true,
	"top-artists":                         true,
	"top-artists-for-months":              true,
	"all-time-top-artists":                true,
	"top-albums":                          true,
	"top-albums-for-months":               true,
	"top-genres":                          true,
	"top-playlists":                       true,
	"top-stations":                        true,
	"top-artist-by-month":                 true,
	"top-song-by-month":                   true,
	"top-album-by-month":                  true,
	"milestones":                          true,
	"achieved-milestones":                 true,
	"achieved-and-in-progress-milestones": true,
}

// ValidateViewName validates a Replay view name and explicitly rejects
// standalone year-summary-comparison.
func ValidateViewName(raw string) (string, error) {
	view := strings.TrimSpace(raw)
	if view == "" {
		return "", InvalidRequestError{Message: "view is required"}
	}
	if view == "year-summary-comparison" {
		return "", InvalidRequestError{Message: "standalone year-summary-comparison view is unsupported; read it from GET /api/v1/replay/periods/{period_id}"}
	}
	if !allowedReplayViews[view] {
		return "", InvalidRequestError{Message: fmt.Sprintf("unsupported replay view %q", raw)}
	}
	return view, nil
}

// ViewMaxLimit returns the clamped maximum page limit for view (100 for
// top-songs* views, 30 for all other views).
func ViewMaxLimit(view string) int {
	if strings.HasPrefix(view, "top-songs") {
		return maxSongsViewLimit
	}
	return maxOtherViewLimit
}

// ValidateNextURL verifies that raw is a canonical relative Apple Music
// continuation path strictly under /v1/me/music-summaries/ with no scheme,
// host, userinfo, fragment, or path traversal.
func ValidateNextURL(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return InvalidRequestError{Message: "next must not be empty"}
	}
	if strings.HasPrefix(s, "//") || strings.ContainsAny(s, "\\\r\n") {
		return InvalidRequestError{Message: "invalid next cursor URL"}
	}
	rawPath, _, _ := strings.Cut(s, "?")
	lowerRawPath := strings.ToLower(rawPath)
	if strings.Contains(rawPath, "..") || strings.Contains(lowerRawPath, "%2e") || strings.Contains(lowerRawPath, "%2f") || strings.Contains(lowerRawPath, "%5c") {
		return InvalidRequestError{Message: "next cursor must not contain path traversal"}
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" || u.User != nil || u.Fragment != "" {
		return InvalidRequestError{Message: "next cursor must be a relative path starting with /v1/me/music-summaries/"}
	}
	if !strings.HasPrefix(u.Path, nextURLPathPrefix) {
		return InvalidRequestError{Message: "next cursor must start with /v1/me/music-summaries/"}
	}
	if strings.Contains(u.Path, "..") || strings.Contains(u.EscapedPath(), "..") {
		return InvalidRequestError{Message: "next cursor must not contain path traversal"}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == ".." || seg == "." {
			return InvalidRequestError{Message: "next cursor must not contain dot segments"}
		}
	}
	trimmed := strings.TrimRight(u.Path, "/")
	if trimmed == "" || path.Clean(u.Path) != trimmed {
		return InvalidRequestError{Message: "next cursor path must be canonical"}
	}
	if strings.HasSuffix(trimmed, "/view/year-summary-comparison") {
		return InvalidRequestError{Message: "standalone year-summary-comparison view is unsupported"}
	}
	return nil
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isSafeToken(s string, maxLen int) bool {
	if len(s) == 0 || len(s) > maxLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
