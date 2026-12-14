package applemusic

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"

	"amdl/internal/config"
)

// DefaultCoverTotalBudget is the default wall-clock budget for fetching a
// track's cover across edge hedging, fresh-edge retries, and alternate URLs.
const DefaultCoverTotalBudget = cdnhttp.DefaultCoverTotalBudget

// ErrCoverTimeout reports that an artwork fetch exhausted its timeout/stall
// budget on slow or unresponsive CDN edges without silently downgrading the
// requested resolution.
var ErrCoverTimeout = cdnhttp.ErrCoverTimeout

// CoverEventKind classifies live progress notifications emitted by FetchCover
// when a cover fetch triggers slow-edge hedging or exhausts its budget.
type CoverEventKind = cdnhttp.CoverEventKind

const (
	CoverEventHedge   CoverEventKind = cdnhttp.CoverEventHedge
	CoverEventRetry   CoverEventKind = cdnhttp.CoverEventRetry
	CoverEventTimeout CoverEventKind = cdnhttp.CoverEventTimeout
)

// CoverEvent describes a notable slow-edge transition inside FetchCover.
type CoverEvent = cdnhttp.CoverEvent

// WithCoverProgressHook attaches a callback invoked when FetchCover launches a
// speculative alternate-edge hedge, retries on a fresh edge, or exhausts its
// timeout budget.
func WithCoverProgressHook(ctx context.Context, fn func(CoverEvent)) context.Context {
	return cdnhttp.WithCoverProgressHook(ctx, fn)
}

// WrapCoverTimeout wraps a timeout/deadline cause in a non-retryable
// ErrCoverTimeout error so outer retry loops do not multiply the cover budget.
func WrapCoverTimeout(size string, cause error) error {
	if size == "" {
		size = "5000x5000"
	}
	return cdnhttp.WrapCoverTimeout(size, cause)
}

type coverFetchPolicy struct {
	TotalBudget    time.Duration
	AttemptTimeout time.Duration
	StallTimeout   time.Duration
	HedgeDelay     time.Duration
}

// FetchCover downloads the first artwork in artworkURLs that answers,
// delegating edge hedging, stall detection, and non-downgrading retry logic to
// amcore-hiro-go/cdnhttp.FetchCover.
func (c *CatalogClient) FetchCover(ctx context.Context, artworkURLs []string, format, size string) ([]byte, error) {
	if format == "" {
		format = "jpg"
	}
	if norm, ok := config.NormalizeCoverSize(size); ok {
		size = norm
	}
	pref := size
	if pref == "" {
		pref = "5000x5000"
	}
	totalBudget := c.coverPolicy.TotalBudget
	if totalBudget <= 0 {
		totalBudget = DefaultCoverTotalBudget
	}
	// Share the deadline across artwork sources, but let cdnhttp enforce
	// the remaining budget. A second timer on its parent would turn an
	// internal cover timeout into a retryable caller deadline.
	deadline := time.Now().Add(totalBudget)

	sizes := coverSizeFallbacks(size)
	edge, customClient := c.coverTransportAndClient()

	var lastErr error
	for _, artworkURL := range artworkURLs {
		if artworkURL == "" {
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		candidates := make([]string, len(sizes))
		for i, s := range sizes {
			candidates[i] = formatArtworkURL(artworkURL, format, s)
		}
		remBudget := time.Until(deadline)
		if remBudget <= 0 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(lastErr, ErrCoverTimeout) {
				return nil, lastErr
			}
			return nil, WrapCoverTimeout(pref, context.DeadlineExceeded)
		}
		opts := cdnhttp.CoverFetchOptions{
			TotalBudget:    remBudget,
			AttemptTimeout: c.coverPolicy.AttemptTimeout,
			StallTimeout:   c.coverPolicy.StallTimeout,
			HedgeDelay:     c.coverPolicy.HedgeDelay,
			MaxBytes:       maxArtworkBytes,
			Size:           pref,
			CheckRedirect:  ampapi.CheckAppleRedirect,
			Gate:           c.gate,
			RetryDelay:     c.retryDelay,
			HTTPClient:     customClient,
		}
		data, _, err := cdnhttp.FetchCover(ctx, edge, candidates, opts)
		if err == nil && len(data) > 0 {
			return data, nil
		}
		if err != nil {
			lastErr = err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if lastErr == nil {
		return nil, fmt.Errorf("no artwork url available")
	}
	return nil, lastErr
}

func (c *CatalogClient) coverTransportAndClient() (*cdnhttp.EdgeTransport, *http.Client) {
	if c.http != nil {
		if _, isDefault := c.http.Transport.(*cdnhttp.ProxyTransport); !isDefault {
			// Tests (such as newTestClient) replace c.http.Transport directly.
			// Use a zero-Timeout shallow copy so cdnhttp.FetchCover's own
			// per-attempt and stall timers govern cancellation cleanly.
			cp := *c.http
			cp.Timeout = 0
			return nil, &cp
		}
	}
	if c.artworkEdge != nil {
		return c.artworkEdge, nil
	}
	if c.http != nil {
		cp := *c.http
		cp.Timeout = 0
		return nil, &cp
	}
	return nil, http.DefaultClient
}

func coverSizeFallbacks(preferred string) []string {
	defaults := []string{"5000x5000", "3000x3000", "1400x1400", "600x600", "300x300"}
	if norm, ok := config.NormalizeCoverSize(preferred); ok {
		preferred = norm
	}
	if preferred == "" {
		return defaults
	}
	out := []string{preferred}
	pw, ph, hasPreferred := parseCoverDims(preferred)
	for _, size := range defaults {
		if size == preferred {
			continue
		}
		if hasPreferred {
			if dw, dh, ok := parseCoverDims(size); ok && (dw > pw || dh > ph) {
				continue
			}
		}
		out = append(out, size)
	}
	return out
}

func parseCoverDims(size string) (int, int, bool) {
	wStr, hStr, ok := strings.Cut(size, "x")
	if !ok {
		return 0, 0, false
	}
	w, errW := strconv.Atoi(wStr)
	h, errH := strconv.Atoi(hStr)
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func formatArtworkURL(artworkURL, format, size string) string {
	return ampapi.FormatArtworkURL(artworkURL, format, size)
}
