package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"amdl/internal/domain"
)

// Replay response type aliases matching internal/api/openapi.yaml 1:1.
type (
	ReplayIndex             = domain.ReplayIndex
	ReplayIndexItem         = domain.ReplayIndexItem
	ReplayMonthIndex        = domain.ReplayMonthIndex
	ReplayMonthSummary      = domain.ReplayMonthSummary
	ReplayMonthsAbridged    = domain.ReplayMonthsAbridged
	ReplayMonthAbridged     = domain.ReplayMonthAbridged
	ReplayPeriod            = domain.ReplayPeriod
	ReplayStreak            = domain.ReplayStreak
	ReplayEditorialTag      = domain.ReplayEditorialTag
	ReplayArtwork           = domain.ReplayArtwork
	ReplayHighlightReelMeta = domain.ReplayHighlightReelMeta
	ReplayPlaylistRef       = domain.ReplayPlaylistRef
	ReplayViewHighlight     = domain.ReplayViewHighlight
	ReplayView              = domain.ReplayView
	ReplayViewPage          = domain.ReplayViewPage
	ReplayInsightHistory    = domain.ReplayInsightHistory
	ReplayMediaRef          = domain.ReplayMediaRef
	ReplayEntry             = domain.ReplayEntry
	ReplayYearComparison    = domain.ReplayYearComparison
	ReplayComparisonCard    = domain.ReplayComparisonCard
	ReplayMilestone         = domain.ReplayMilestone
	ReplayMilestoneSnapshot = domain.ReplayMilestoneSnapshot
	ReplayMilestones        = domain.ReplayMilestones
	ReplayShareAsset        = domain.ReplayShareAsset
)

// ReplayViewQuery holds query parameters for GET /api/v1/replay/periods/{period_id}/views/{view}.
type ReplayViewQuery struct {
	Account   string
	Offset    int
	HasOffset bool
	Limit     int
	Next      string
	Refresh   bool
}

// ReplayShareAssetQuery holds query parameters for GET /api/v1/replay/periods/{period_id}/share-asset.
type ReplayShareAssetQuery struct {
	Account     string
	AssetKind   string
	ColorTheme  string
	Scheme      string
	PriorScheme string
	Value       string
}

func replayAccountRefreshQuery(account string, refresh bool) url.Values {
	v := url.Values{}
	if a := strings.TrimSpace(account); a != "" {
		v.Set("account", a)
	}
	if refresh {
		v.Set("refresh", "1")
	}
	return v
}

// ReplayIndex reads GET /api/v1/replay/index.
func (c *Client) ReplayIndex(ctx context.Context, account string, refresh bool) (ReplayIndex, error) {
	var out ReplayIndex
	err := c.do(ctx, http.MethodGet, "/api/v1/replay/index", replayAccountRefreshQuery(account, refresh), nil, &out)
	return out, err
}

// ReplayMonths reads GET /api/v1/replay/years/{year}/months.
func (c *Client) ReplayMonths(ctx context.Context, year int, account string, refresh bool) (ReplayMonthIndex, error) {
	var out ReplayMonthIndex
	path := "/api/v1/replay/years/" + strconv.Itoa(year) + "/months"
	err := c.do(ctx, http.MethodGet, path, replayAccountRefreshQuery(account, refresh), nil, &out)
	return out, err
}

// ReplayMonthsAbridged reads GET /api/v1/replay/years/{year}/abridged.
func (c *Client) ReplayMonthsAbridged(ctx context.Context, year int, account string, refresh bool) (ReplayMonthsAbridged, error) {
	var out ReplayMonthsAbridged
	path := "/api/v1/replay/years/" + strconv.Itoa(year) + "/abridged"
	err := c.do(ctx, http.MethodGet, path, replayAccountRefreshQuery(account, refresh), nil, &out)
	return out, err
}

// ReplayPeriod reads GET /api/v1/replay/periods/{period_id}.
func (c *Client) ReplayPeriod(ctx context.Context, periodID, account string, refresh bool) (ReplayPeriod, error) {
	var out ReplayPeriod
	path := "/api/v1/replay/periods/" + url.PathEscape(periodID)
	err := c.do(ctx, http.MethodGet, path, replayAccountRefreshQuery(account, refresh), nil, &out)
	return out, err
}

// ReplayViewPage reads GET /api/v1/replay/periods/{period_id}/views/{view}.
func (c *Client) ReplayViewPage(ctx context.Context, periodID, view string, q ReplayViewQuery) (ReplayViewPage, error) {
	v := replayAccountRefreshQuery(q.Account, q.Refresh)
	if q.HasOffset || q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if next := strings.TrimSpace(q.Next); next != "" {
		v.Set("next", next)
	}
	var out ReplayViewPage
	path := "/api/v1/replay/periods/" + url.PathEscape(periodID) + "/views/" + url.PathEscape(view)
	err := c.do(ctx, http.MethodGet, path, v, nil, &out)
	return out, err
}

// ReplayMilestones reads GET /api/v1/replay/years/{year}/milestones.
func (c *Client) ReplayMilestones(ctx context.Context, year int, account string, refresh bool) (ReplayMilestones, error) {
	var out ReplayMilestones
	path := "/api/v1/replay/years/" + strconv.Itoa(year) + "/milestones"
	err := c.do(ctx, http.MethodGet, path, replayAccountRefreshQuery(account, refresh), nil, &out)
	return out, err
}

// ReplayShareAsset reads GET /api/v1/replay/periods/{period_id}/share-asset.
func (c *Client) ReplayShareAsset(ctx context.Context, periodID string, q ReplayShareAssetQuery) (ReplayShareAsset, error) {
	v := url.Values{}
	if a := strings.TrimSpace(q.Account); a != "" {
		v.Set("account", a)
	}
	if k := strings.TrimSpace(q.AssetKind); k != "" {
		v.Set("asset_kind", k)
	}
	if t := strings.TrimSpace(q.ColorTheme); t != "" {
		v.Set("color_theme", t)
	}
	if s := strings.TrimSpace(q.Scheme); s != "" {
		v.Set("scheme", s)
	}
	if p := strings.TrimSpace(q.PriorScheme); p != "" {
		v.Set("prior_scheme", p)
	}
	if val := strings.TrimSpace(q.Value); val != "" {
		v.Set("value", val)
	}
	var out ReplayShareAsset
	path := "/api/v1/replay/periods/" + url.PathEscape(periodID) + "/share-asset"
	err := c.do(ctx, http.MethodGet, path, v, nil, &out)
	return out, err
}
