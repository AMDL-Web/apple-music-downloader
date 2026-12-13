package usertoken

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"amdl/internal/wrapper"
)

type nativeFlight struct {
	done   chan struct{}
	cancel context.CancelFunc
}

type nativeSlot struct {
	token                   string
	nextRefresh, hardExpiry time.Time
	forceRefresh            bool
	rejected                [sha256.Size]byte
	retryAfter              time.Time
	lastErr                 error
	flight                  *nativeFlight
}

func (p *Provider) dropLocked(id string) {
	if slot := p.slots[id]; slot != nil && slot.flight != nil {
		slot.flight.cancel()
	}
	delete(p.slots, id)
}

// Close prevents new exchanges, cancels pending ones and waits for workers.
func (p *Provider) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	p.endAllLoginsLocked()
	for id := range p.slots {
		p.dropLocked(id)
	}
	p.mu.Unlock()
	p.workers.Wait()
}

// Bound old values to one extra refresh interval. The released native
// engine can report now+12h on every read of a restored login. Anchor that
// hint to acquisition and request an actual exchange when the hint slides.
func nativeWindow(reply wrapper.TokenReply, now time.Time) (refresh, hard time.Time, forceNext bool) {
	const maxTTL = 12 * time.Hour
	base := now
	if reply.RefreshedAt > 0 && reply.RefreshedAt <= now.Unix() {
		base = time.Unix(reply.RefreshedAt, 0)
	}
	refresh = base.Add(nativeDefaultTTL)
	if reply.NextRefreshAt > 0 {
		refresh = time.Unix(reply.NextRefreshAt, 0)
	}
	if limit := base.Add(maxTTL); refresh.After(limit) {
		refresh = limit
		forceNext = true
	}
	if reply.RefreshedAt <= 0 && refresh.Sub(now) >= maxTTL-time.Second {
		forceNext = true
	}
	return refresh, refresh.Add(min(max(refresh.Sub(base), nativeDefaultTTL), maxTTL)), forceNext
}

func (p *Provider) fetchNative(ctx context.Context, id string, wait bool) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", context.Canceled
	}
	if p.native == nil {
		return "", nil
	}
	instance, ok := p.activeInstanceLocked(id)
	if !ok {
		return "", nil
	}
	s := p.slots[id]
	if s == nil {
		s = &nativeSlot{}
		p.slots[id] = s
	}
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if p.slots[id] != s {
			return "", context.Canceled
		}
		now := p.clock()
		if s.flight == nil && !now.Before(s.nextRefresh) && !now.Before(s.retryAfter) {
			p.startLocked(ctx, id, instance, s)
		}
		if s.token != "" && now.Before(s.hardExpiry) {
			return s.token, nil
		}
		if !wait || s.flight == nil {
			return "", s.lastErr
		}
		done := s.flight.done
		p.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-done:
		}
		p.mu.Lock()
	}
}

func (p *Provider) startLocked(parent context.Context, id, instance string, s *nativeSlot) {
	// Retain SDK rejection metadata but detach the shared work from any
	// individual waiter's deadline. The login and Close own cancellation.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), nativeFetchTimeout)
	f := &nativeFlight{done: make(chan struct{}), cancel: cancel}
	s.flight = f
	force, src := s.forceRefresh, p.native
	p.workers.Go(func() {
		defer cancel()
		reply, err := src.Fetch(ctx, instance, force)
		if err == nil {
			err = ctx.Err()
		}
		var value string
		if err == nil {
			value, err = Validate(reply.MusicToken)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		defer close(f.done)
		if p.slots[id] != s {
			return
		}
		s.flight = nil
		now := p.clock()
		if err == nil && sha256.Sum256([]byte(value)) == s.rejected {
			if !force {
				// A rejection arrived during an ordinary refresh. No ordinary
				// result may restore that value. Retry once with force.
				s.forceRefresh = true
				s.nextRefresh = time.Time{}
				return
			}
			err = wrapper.ErrUnauthorized
		}
		if err == nil {
			next, hard, legacy := nativeWindow(reply, now)
			switch {
			case !now.Before(hard):
				if !force {
					s.token = ""
					s.nextRefresh = time.Time{}
					s.forceRefresh = true
					return
				}
				err = ErrInvalid
			default:
				s.token, s.nextRefresh, s.hardExpiry = value, next, hard
				s.forceRefresh = legacy
				s.retryAfter, s.lastErr = time.Time{}, nil
				if !now.Before(next) {
					if legacy && !force {
						p.startLocked(ctx, id, instance, s)
					} else {
						// The core has already started its own background refresh.
						s.retryAfter = earlierDeadline(hard, now.Add(time.Second))
					}
				}
				return
			}
		}
		s.retryAfter = now.Add(nativeErrorRetry)
		switch {
		case errors.Is(err, wrapper.ErrNoToken), errors.Is(err, wrapper.ErrAccountNotFound):
			s.token, s.lastErr = "", nil
		case errors.Is(err, wrapper.ErrSessionExpired), errors.Is(err, wrapper.ErrReauthRequired), errors.Is(err, wrapper.ErrUnauthorized), errors.Is(err, wrapper.ErrCredentialsUnusable):
			if s.token != "" {
				s.rejected = sha256.Sum256([]byte(s.token))
			}
			s.token, s.lastErr = "", err
			s.forceRefresh = true
		default:
			if errors.Is(err, ErrInvalid) {
				s.lastErr = err
			} else {
				if s.lastErr == nil || s.lastErr.Error() != err.Error() {
					src.Logger.Warn("native media-user-token fetch failed", "account", id, "force_refresh", force, "error", err)
				}
				s.lastErr = err
			}
		}
	})
}

func earlierDeadline(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
