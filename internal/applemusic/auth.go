package applemusic

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// WebTokenProvider binds a single downstream AMP client to this cache.
// Its force flag refers to the last token that client received, which can
// lag the catalog's current token. Keep the two clients' transports separate.
func (c *CatalogClient) WebTokenProvider() ampapi.DeveloperTokenProvider {
	var delivered atomic.Pointer[string]
	return func(ctx context.Context, force bool) (string, time.Time, error) {
		var previous string
		if last := delivered.Load(); last != nil {
			previous = *last
		}
		tok, until, err := c.webToken(ctx, force, previous)
		if err == nil {
			delivered.Store(&tok)
		}
		return tok, until, err
	}
}

// WebToken reads or explicitly refreshes the catalog's own credential.
func (c *CatalogClient) WebToken(ctx context.Context, forceRefresh bool) (string, time.Time, error) {
	var current string
	if forceRefresh {
		current, _ = c.api.CachedDeveloperToken()
	}
	return c.webToken(ctx, forceRefresh, current)
}

func (c *CatalogClient) webToken(ctx context.Context, forceRefresh bool, previous string) (string, time.Time, error) {
	var (
		tok string
		err error
	)
	if forceRefresh {
		tok, err = c.api.RefreshDeveloperToken(ctx, previous)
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
