package applemusic

import (
	"context"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
)

// Replay type aliases re-exported from amcore-hiro-go/ampapi/library so amdl
// packages stay decoupled from upstream wire paths.
type (
	StorefrontInfo          = ampapi.StorefrontInfo
	ReplayOptions           = library.ReplayOptions
	ReplayViewOptions       = library.ReplayViewOptions
	ReplayShareAssetOptions = library.ReplayShareAssetOptions
	ReplayIndex             = library.ReplayIndex
	ReplayIndexItem         = library.ReplayIndexItem
	ReplayMonthIndex        = library.ReplayMonthIndex
	ReplayMonthSummary      = library.ReplayMonthSummary
	ReplayMonthAbridged     = library.ReplayMonthAbridged
	ReplayPeriod            = library.ReplayPeriod
	ReplayStreak            = library.ReplayStreak
	ReplayEditorialTag      = library.ReplayEditorialTag
	ReplayHighlightReelMeta = library.ReplayHighlightReelMeta
	ReplayPlaylistRef       = library.ReplayPlaylistRef
	ReplayViewHighlight     = library.ReplayViewHighlight
	ReplayView              = library.ReplayView
	ReplayInsightHistory    = library.ReplayInsightHistory
	ReplayMediaRef          = library.ReplayMediaRef
	ReplayEntry             = library.ReplayEntry
	ReplayYearComparison    = library.ReplayYearComparison
	ReplayComparisonCard    = library.ReplayComparisonCard
	ReplayMilestone         = library.ReplayMilestone
	ReplayMilestoneSnapshot = library.ReplayMilestoneSnapshot
	ReplayShareAsset        = library.ReplayShareAsset
)

// ErrReplayUnavailable indicates a successful Apple response containing no
// Replay summary for the requested period.
var ErrReplayUnavailable = library.ErrReplayUnavailable

// ReplayColorScheme returns Apple's deterministic Replay background color
// scheme for periodID ("0".."9" for year/month periods, "-1" for all-time).
func ReplayColorScheme(periodID string) string {
	return library.ReplayColorScheme(periodID)
}

// Language returns the server's configured catalog language tag ("" when
// configured to follow each storefront's default language).
func (c *CatalogClient) Language() string {
	if c == nil {
		return ""
	}
	if c.api != nil {
		return strings.TrimSpace(c.api.Language())
	}
	return strings.TrimSpace(c.cfg.Language)
}

// Storefront returns cached storefront metadata (including default and
// supported language tags) from /v1/storefronts/{storefront}.
func (c *CatalogClient) Storefront(ctx context.Context, storefront string) (StorefrontInfo, error) {
	info, err := c.api.Storefront(ctx, storefront)
	return info, cleanAMPAPIError(err)
}

// ReplayIndex lists the signed-in account's available Replay years and
// All-Time summary.
func (c *CatalogClient) ReplayIndex(ctx context.Context, mediaUserToken string, opts ReplayOptions) (ReplayIndex, error) {
	out, err := c.data(ctx, mediaUserToken).Library().ReplayIndex(ctx, opts)
	return out, cleanAMPAPIError(err)
}

// ReplayMonths fetches the 12-month Replay availability index for year.
func (c *CatalogClient) ReplayMonths(ctx context.Context, mediaUserToken string, year int, opts ReplayOptions) (ReplayMonthIndex, error) {
	out, err := c.data(ctx, mediaUserToken).Library().ReplayMonths(ctx, year, opts)
	return out, cleanAMPAPIError(err)
}

// ReplayMonthsAbridged fetches the abridged monthly top songs, artists, and
// albums for year.
func (c *CatalogClient) ReplayMonthsAbridged(ctx context.Context, mediaUserToken string, year int, opts ReplayOptions) ([]ReplayMonthAbridged, error) {
	out, err := c.data(ctx, mediaUserToken).Library().ReplayMonthsAbridged(ctx, year, opts)
	return out, cleanAMPAPIError(err)
}

// ReplayYear fetches the merged Page + Highlights yearly Replay summary for year.
func (c *CatalogClient) ReplayYear(ctx context.Context, mediaUserToken string, year int, opts ReplayOptions) (ReplayPeriod, error) {
	out, err := c.data(ctx, mediaUserToken).Library().ReplayYear(ctx, year, opts)
	return out, cleanAMPAPIError(err)
}

// ReplayMonth fetches one monthly Replay summary.
func (c *CatalogClient) ReplayMonth(ctx context.Context, mediaUserToken string, year, month int, opts ReplayOptions) (ReplayPeriod, error) {
	out, err := c.data(ctx, mediaUserToken).Library().ReplayMonth(ctx, year, month, opts)
	return out, cleanAMPAPIError(err)
}

// ReplayAllTime fetches the signed-in account's All-Time Replay summary.
func (c *CatalogClient) ReplayAllTime(ctx context.Context, mediaUserToken string, opts ReplayOptions) (ReplayPeriod, error) {
	out, err := c.data(ctx, mediaUserToken).Library().ReplayAllTime(ctx, opts)
	return out, cleanAMPAPIError(err)
}

// ReplayViewPage fetches one paginated page of a Replay view.
func (c *CatalogClient) ReplayViewPage(ctx context.Context, mediaUserToken, periodID, viewName string, opts ReplayViewOptions) (ReplayView, error) {
	out, err := c.data(ctx, mediaUserToken).Library().ReplayViewPage(ctx, periodID, viewName, opts)
	return out, cleanAMPAPIError(err)
}

// ReplayMilestones fetches achieved milestones for year with historical Top-3
// snapshots.
func (c *CatalogClient) ReplayMilestones(ctx context.Context, mediaUserToken string, year int, opts ReplayOptions) ([]ReplayMilestoneSnapshot, error) {
	out, err := c.data(ctx, mediaUserToken).Library().ReplayMilestones(ctx, year, opts)
	return out, cleanAMPAPIError(err)
}

// ReplayShareAsset generates a 1080x1920 PNG share image URL for periodID.
func (c *CatalogClient) ReplayShareAsset(ctx context.Context, mediaUserToken, periodID string, opts ReplayShareAssetOptions) (ReplayShareAsset, error) {
	out, err := c.data(ctx, mediaUserToken).Library().ReplayShareAsset(ctx, periodID, opts)
	return out, cleanAMPAPIError(err)
}
