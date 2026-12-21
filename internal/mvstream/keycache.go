package mvstream

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/schedule"
)

const (
	keyCacheMaxBytes int64 = 1 << 20
	keyCacheTTL            = 30 * time.Minute
)

var errEmptyCachedKey = errors.New("mvstream: empty key")

// CachedKey holds an ephemeral unwrapped external-DRM content key for the
// currently playing music video session. Never persisted.
type CachedKey struct {
	Key []byte
	IV  []byte
}

// KeyCache deduplicates and reuses unwrapped external DRM content keys across
// quality switches of the active music video playback selection via
// amcore-hiro-go/schedule.Cache. Built-in FairPlay keys are cached directly by
// amcore.Manager / amcore.PlaybackAccount.
type KeyCache struct {
	mu    sync.Mutex
	cache *schedule.Cache[string, CachedKey]
}

type keyCacheContextKey struct{}

// WithKeyCache attaches an ephemeral playback key cache to ctx.
func WithKeyCache(ctx context.Context, c *KeyCache) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, keyCacheContextKey{}, c)
}

// KeyCacheFromContext returns the ephemeral playback key cache attached via
// WithKeyCache, or nil when none is present.
func KeyCacheFromContext(ctx context.Context) *KeyCache {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(keyCacheContextKey{}).(*KeyCache)
	return c
}

func (c *KeyCache) ensure() *schedule.Cache[string, CachedKey] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil {
		c.cache = schedule.NewCache[string, CachedKey](keyCacheMaxBytes)
	}
	return c.cache
}

// Invalidate evicts all cached content keys so subsequent loads re-acquire
// fresh licenses.
func (c *KeyCache) Invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.cache = nil
	c.mu.Unlock()
}

// Peek returns a cloned cached key if already resolved, without starting a fetch.
func (c *KeyCache) Peek(cacheKey string) (CachedKey, bool) {
	if c == nil || cacheKey == "" {
		return CachedKey{}, false
	}
	c.mu.Lock()
	cache := c.cache
	c.mu.Unlock()
	if cache == nil {
		return CachedKey{}, false
	}
	v, ok := cache.Get(cacheKey)
	if !ok {
		return CachedKey{}, false
	}
	return cloneCachedKey(v), true
}

// Load returns the cached key for cacheKey or invokes fetch once for concurrent
// callers. The context passed to fetch stays alive as long as at least one
// waiter remains active, so canceling a superseded caller does not abort a
// newer waiter sharing the same flight. Failed, empty, or canceled fetches are
// never cached.
func (c *KeyCache) Load(ctx context.Context, cacheKey string, fetch func(context.Context) (CachedKey, error)) (CachedKey, error) {
	if c == nil || cacheKey == "" {
		return fetch(ctx)
	}
	v, err := c.ensure().Do(ctx, cacheKey, keyCacheTTL, func(k CachedKey) int64 {
		return int64(len(k.Key)+len(k.IV)) + 64
	}, func(workCtx context.Context) (CachedKey, error) {
		k, ferr := fetch(workCtx)
		if ferr != nil {
			return CachedKey{}, ferr
		}
		if len(k.Key) == 0 {
			return CachedKey{}, errEmptyCachedKey
		}
		return cloneCachedKey(k), nil
	})
	if errors.Is(err, errEmptyCachedKey) {
		return CachedKey{}, nil
	}
	if err != nil {
		return CachedKey{}, err
	}
	return cloneCachedKey(v), nil
}

func cloneCachedKey(k CachedKey) CachedKey {
	return CachedKey{
		Key: append([]byte(nil), k.Key...),
		IV:  append([]byte(nil), k.IV...),
	}
}
