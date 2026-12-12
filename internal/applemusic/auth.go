package applemusic

import (
	"context"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// WebToken satisfies ampapi.DeveloperTokenProvider so an embedded
// *amcore.Manager shares this CatalogClient's scraped web-player JWT cache
// instead of scraping music.apple.com independently.
func (c *CatalogClient) WebToken(ctx context.Context, forceRefresh bool) (string, time.Time, error) {
	var (
		tok string
		err error
	)
	if forceRefresh {
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		cur, _ := c.api.DeveloperToken(canceledCtx)
		tok, err = c.api.RefreshDeveloperToken(ctx, cur)
	} else {
		tok, err = c.api.DeveloperToken(ctx)
	}
	if err != nil {
		return "", time.Time{}, err
	}
	if exp, ok := ampapi.ParseJWTExpiry(tok); ok {
		return tok, exp, nil
	}
	return tok, time.Now().Add(c.cfg.TokenTTL()), nil
}

// RunTokenRefresher proactively re-scrapes the music.apple.com web token
// shortly before its cached validity lapses, delegating to ampapi.Client.
func (c *CatalogClient) RunTokenRefresher(ctx context.Context) {
	c.api.RunTokenRefresher(ctx)
}

// WarmWebToken proactively populates the scraped web-player JWT cache when it
// is empty or expired, so the first catalog or search request does not block on
// scraping music.apple.com. Errors are logged and ignored so offline startup or
// transient failures never block the caller.
func (c *CatalogClient) WarmWebToken(ctx context.Context) {
	if _, err := c.api.DeveloperToken(ctx); err != nil && ctx.Err() == nil {
		c.logger.Warn("proactive web token warmup failed; first request will retry", "error", err)
	}
}
