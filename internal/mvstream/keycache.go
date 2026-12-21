package mvstream

import (
	"context"
	"sync"
)

// CachedKey holds an ephemeral decrypted content key (and optional FairPlay
// ContentIV) for the currently playing music video session. Never persisted.
type CachedKey struct {
	Key []byte
	IV  []byte
}

type keyCacheSlot struct {
	mu   sync.Mutex
	busy chan struct{}
	done bool
	val  CachedKey
}

// KeyCache deduplicates and reuses content keys across quality switches of the
// single active music video playback selection. It expires with the active
// selection and is never written to disk.
type KeyCache struct {
	mu    sync.Mutex
	slots map[string]*keyCacheSlot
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

// Invalidate evicts all cached content keys so subsequent loads re-acquire
// fresh licenses.
func (c *KeyCache) Invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.slots = nil
	c.mu.Unlock()
}

// Peek returns a cloned cached key if already resolved, without starting a fetch.
func (c *KeyCache) Peek(cacheKey string) (CachedKey, bool) {
	if c == nil || cacheKey == "" {
		return CachedKey{}, false
	}
	c.mu.Lock()
	slot := c.slots[cacheKey]
	c.mu.Unlock()
	if slot == nil {
		return CachedKey{}, false
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if !slot.done {
		return CachedKey{}, false
	}
	return cloneCachedKey(slot.val), true
}

// Load returns the cached key for cacheKey or invokes fetch once for concurrent
// callers. Failed or canceled fetches are never cached.
func (c *KeyCache) Load(ctx context.Context, cacheKey string, fetch func() (CachedKey, error)) (CachedKey, error) {
	if c == nil || cacheKey == "" {
		return fetch()
	}
	c.mu.Lock()
	if c.slots == nil {
		c.slots = make(map[string]*keyCacheSlot)
	}
	slot := c.slots[cacheKey]
	if slot == nil {
		slot = &keyCacheSlot{}
		c.slots[cacheKey] = slot
	}
	c.mu.Unlock()

	for {
		if err := ctx.Err(); err != nil {
			return CachedKey{}, err
		}
		slot.mu.Lock()
		if slot.done {
			v := cloneCachedKey(slot.val)
			slot.mu.Unlock()
			return v, nil
		}
		if wait := slot.busy; wait != nil {
			slot.mu.Unlock()
			select {
			case <-ctx.Done():
				return CachedKey{}, ctx.Err()
			case <-wait:
				continue
			}
		}
		slot.busy = make(chan struct{})
		slot.mu.Unlock()

		v, err := fetch()
		slot.mu.Lock()
		if err == nil && ctx.Err() == nil && len(v.Key) > 0 {
			slot.val = cloneCachedKey(v)
			slot.done = true
		}
		close(slot.busy)
		slot.busy = nil
		slot.mu.Unlock()
		return v, err
	}
}

func cloneCachedKey(k CachedKey) CachedKey {
	return CachedKey{
		Key: append([]byte(nil), k.Key...),
		IV:  append([]byte(nil), k.IV...),
	}
}
