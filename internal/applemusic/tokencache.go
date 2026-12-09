package applemusic

import (
	"context"
	"sync"
	"time"
)

// tokenCache holds one bearer token and replaces it through fetch when it is
// empty or past its cached expiry. A fetched token is trusted for half of the
// TTL fetch reports (cacheUntil).
//
// mu guards value and until and is never held across fetch. refreshMu
// serializes fetches, and the cache is checked again once it is held, so a
// burst of callers shares one scrape or signature instead of stampeding Apple.
type tokenCache struct {
	fetch func(ctx context.Context) (token string, ttl time.Duration, err error)

	refreshMu sync.Mutex
	mu        sync.Mutex
	value     string
	until     time.Time
}

// cacheUntil is the half-life refresh policy: a token is trusted from the cache
// for half of its validity window (ttl), so it rotates well before Apple's own
// expiry, or an early rejection of a still-valid token, could stall requests
// until a full TTL passes.
func cacheUntil(now time.Time, ttl time.Duration) time.Time {
	return now.Add(ttl / 2)
}

// get returns the cached token, fetching a new one when the cache is empty or
// expired.
func (t *tokenCache) get(ctx context.Context) (string, error) {
	token, _, err := t.getWithExpiry(ctx, false)
	return token, err
}

// getWithExpiry returns the cached token and its cache deadline, forcing a
// refresh when forceRefresh is true.
func (t *tokenCache) getWithExpiry(ctx context.Context, forceRefresh bool) (string, time.Time, error) {
	if !forceRefresh {
		if token, until, ok := t.currentWithExpiry(); ok {
			return token, until, nil
		}
	}
	t.refreshMu.Lock()
	defer t.refreshMu.Unlock()
	if !forceRefresh {
		if token, until, ok := t.currentWithExpiry(); ok {
			return token, until, nil
		}
	}
	return t.refreshLockedWithExpiry(ctx)
}

// invalidate clears rejected only while it is still the cached token. A
// concurrent request may already have replaced it after this one was sent; an
// old 401 must not evict that newer token.
func (t *tokenCache) invalidate(rejected string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.value == rejected {
		t.value = ""
		t.until = time.Time{}
	}
}

// refreshIfExpiring fetches a replacement when the cached token is within lead
// of its cached expiry. An empty cache is left alone, so a token nothing has
// asked for is never fetched in the background. On error the old token stays
// cached until it expires.
func (t *tokenCache) refreshIfExpiring(ctx context.Context, lead time.Duration) error {
	if !t.expiring(lead) {
		return nil
	}
	t.refreshMu.Lock()
	defer t.refreshMu.Unlock()
	// A get may have refreshed while this waited for refreshMu.
	if !t.expiring(lead) {
		return nil
	}
	_, _, err := t.refreshLockedWithExpiry(ctx)
	return err
}

func (t *tokenCache) current() (string, bool) {
	v, _, ok := t.currentWithExpiry()
	return v, ok
}

func (t *tokenCache) currentWithExpiry() (string, time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.value != "" && time.Now().Before(t.until) {
		return t.value, t.until, true
	}
	return "", time.Time{}, false
}

func (t *tokenCache) expiring(lead time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.value != "" && !time.Now().Before(t.until.Add(-lead))
}

// refreshLockedWithExpiry fetches and stores a new token. The caller holds refreshMu.
func (t *tokenCache) refreshLockedWithExpiry(ctx context.Context) (string, time.Time, error) {
	token, ttl, err := t.fetch(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	until := cacheUntil(time.Now(), ttl)
	t.mu.Lock()
	t.value = token
	t.until = until
	t.mu.Unlock()
	return token, until, nil
}
