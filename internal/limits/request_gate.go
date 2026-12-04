package limits

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// maxCooldown caps the process-wide or per-host pause a single 429 can impose.
// Cooldowns hold back Apple requests, interactive API calls included, so one
// oversized or malformed Retry-After (from Apple, or a proxy or CDN in front of
// the manifest hosts) must not stall the service for minutes. A caller still
// throttled after the cap gets another 429 and another bounded wait, so the cap
// never turns into a request storm.
const maxCooldown = 60 * time.Second

// RequestGate combines a shared request-concurrency limit, a token bucket for
// rate-limited endpoints, and cooldowns (global and host-scoped) after an
// upstream 429. The gate is safe for concurrent use.
type RequestGate struct {
	concurrency *Semaphore
	rate        *rate.Limiter

	cooldownMu    sync.Mutex
	cooldownUntil time.Time
	hostCooldowns map[string]time.Time
}

// NewRequestGate returns a gate admitting maxParallel concurrent requests and,
// for rate-limited ones, requestsPerSecond with the given burst. Non-positive
// values behave as 1.
func NewRequestGate(maxParallel, requestsPerSecond, burst int) *RequestGate {
	if requestsPerSecond <= 0 {
		requestsPerSecond = 1
	}
	if burst <= 0 {
		burst = 1
	}
	return &RequestGate{
		concurrency:   NewSemaphore(maxParallel),
		rate:          rate.NewLimiter(rate.Limit(requestsPerSecond), burst),
		hostCooldowns: make(map[string]time.Time),
	}
}

// Acquire waits for cooldown and shared concurrency before optional
// token-bucket admission. Taking the concurrency slot first keeps token
// admission adjacent to the actual HTTP start (callers queued behind a full
// pool cannot pre-consume tokens and later escape the configured burst), while
// releasing the concurrency slot whenever the token bucket requires a sleep
// prevents rate-limited traffic from starving non-rate-limited requests.
// The returned release function is idempotent.
func (g *RequestGate) Acquire(ctx context.Context, rateLimited bool) (func(), error) {
	return g.acquireHost(ctx, "", rateLimited)
}

func (g *RequestGate) acquireHost(ctx context.Context, host string, rateLimited bool) (func(), error) {
	for {
		if err := g.waitCooldown(ctx, host); err != nil {
			return nil, err
		}
		release, err := g.concurrency.Acquire(ctx)
		if err != nil {
			return nil, err
		}

		// A 429 may have extended the cooldown while this caller waited for
		// concurrency. Do not let queued requests escape that new penalty.
		if g.coolingDown(host) {
			release()
			continue
		}
		if rateLimited {
			res := g.rate.Reserve()
			if !res.OK() {
				release()
				return nil, fmt.Errorf("request rate limiter cannot admit request")
			}
			if delay := res.Delay(); delay > 0 {
				// Return the token and concurrency slot before sleeping so
				// non-rate-limited callers (artwork, CDN manifests) are never
				// stalled behind catalog RPS pacing, and priority-ordered
				// concurrency decides who claims the next token when ready.
				res.Cancel()
				release()
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
				continue
			}
			// A 429 may also arrive while admitting the token.
			if g.coolingDown(host) {
				res.Cancel()
				release()
				continue
			}
		}
		return release, nil
	}
}

func requestHost(req *http.Request) string {
	if req == nil || req.URL == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(req.URL.Hostname()))
}

// Do admits an HTTP request and holds its concurrency permit until the
// response body is closed. Transport failures release immediately.
func (g *RequestGate) Do(ctx context.Context, client *http.Client, req *http.Request, rateLimited bool) (*http.Response, error) {
	release, err := g.acquireHost(ctx, requestHost(req), rateLimited)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		release()
		return nil, err
	}
	if resp.Body == nil {
		release()
		return resp, nil
	}
	resp.Body = &releaseOnClose{ReadCloser: resp.Body, release: release}
	return resp, nil
}

// DoWith429Retry behaves like Do, but a 429 penalizes requests to that upstream
// host through the gate's host-scoped cooldown and is retried once. The first
// response body is closed before waiting so it cannot retain a concurrency
// permit or transport connection. The first attempt consumes a request body, so
// the retry sends a fresh one from req.GetBody; a request with a body and no
// GetBody gets the 429 back instead of a retry with an empty body. retryDelay
// is injectable for callers' deterministic tests.
func (g *RequestGate) DoWith429Retry(ctx context.Context, client *http.Client, req *http.Request, rateLimited bool, retryDelay func(http.Header) time.Duration) (*http.Response, error) {
	if retryDelay == nil {
		retryDelay = DefaultRetryDelay
	}
	for attempt := 0; ; attempt++ {
		resp, err := g.Do(ctx, client, req, rateLimited)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusTooManyRequests {
			return resp, nil
		}
		g.PenalizeHost(requestHost(req), retryDelay(resp.Header))
		if attempt == 1 {
			return resp, nil
		}
		next, ok := rewound(req)
		if !ok {
			return resp, nil
		}
		if resp.Body != nil {
			_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
			_ = resp.Body.Close()
		}
		req = next
	}
}

// rewound returns req ready to be sent again: req itself when it has no body,
// otherwise a clone with a fresh body from GetBody. It reports false when the
// body cannot be produced again.
func rewound(req *http.Request) (*http.Request, bool) {
	if req.Body == nil || req.Body == http.NoBody {
		return req, true
	}
	if req.GetBody == nil {
		return nil, false
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, false
	}
	next := req.Clone(req.Context())
	next.Body = body
	return next, true
}

// DefaultRetryDelay parses Retry-After as either delta-seconds or an HTTP
// date. Apple sometimes omits it, so the fallback is one second plus up to
// 250ms of random jitter to keep concurrent retries from forming another
// burst. The result is not capped here; Penalize caps the cooldown it causes.
func DefaultRetryDelay(header http.Header) time.Duration {
	if raw := strings.TrimSpace(header.Get("Retry-After")); raw != "" {
		if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil && seconds >= 0 {
			return time.Duration(seconds) * time.Second
		}
		if at, err := http.ParseTime(raw); err == nil {
			if delay := time.Until(at); delay > 0 {
				return delay
			}
			return 0
		}
	}
	return time.Second + rand.N(250*time.Millisecond)
}

// Penalize extends the shared process-wide cooldown by delay, capped at
// maxCooldown with a warning through slog.Default (the gate has no logger of
// its own). A shorter concurrent penalty never reduces a longer one already in
// force.
func (g *RequestGate) Penalize(delay time.Duration) {
	if delay <= 0 {
		return
	}
	if delay > maxCooldown {
		slog.Default().Warn("upstream retry delay exceeds the cooldown cap; clamping",
			"component", "limits", "requested", delay, "applied", maxCooldown)
		delay = maxCooldown
	}
	until := time.Now().Add(delay)
	g.cooldownMu.Lock()
	if until.After(g.cooldownUntil) {
		g.cooldownUntil = until
	}
	g.cooldownMu.Unlock()
}

// PenalizeHost extends the cooldown for host by delay, capped at maxCooldown,
// so a 429 from one Apple upstream (e.g. amp-api) does not stall unrelated
// hosts (e.g. artwork CDN or play.*). An empty host falls back to Penalize.
func (g *RequestGate) PenalizeHost(host string, delay time.Duration) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		g.Penalize(delay)
		return
	}
	if delay <= 0 {
		return
	}
	if delay > maxCooldown {
		slog.Default().Warn("upstream retry delay exceeds the cooldown cap; clamping",
			"component", "limits", "host", host, "requested", delay, "applied", maxCooldown)
		delay = maxCooldown
	}
	now := time.Now()
	until := now.Add(delay)
	g.cooldownMu.Lock()
	if g.hostCooldowns == nil {
		g.hostCooldowns = make(map[string]time.Time)
	}
	if len(g.hostCooldowns) > 16 {
		for k, exp := range g.hostCooldowns {
			if !now.Before(exp) {
				delete(g.hostCooldowns, k)
			}
		}
	}
	if until.After(g.hostCooldowns[host]) {
		g.hostCooldowns[host] = until
	}
	g.cooldownMu.Unlock()
}

func (g *RequestGate) cooldownDeadline(host string) time.Time {
	g.cooldownMu.Lock()
	until := g.cooldownUntil
	if host != "" && len(g.hostCooldowns) > 0 {
		if hostUntil := g.hostCooldowns[host]; hostUntil.After(until) {
			until = hostUntil
		}
	}
	g.cooldownMu.Unlock()
	return until
}

func (g *RequestGate) waitCooldown(ctx context.Context, host string) error {
	for {
		delay := time.Until(g.cooldownDeadline(host))
		if delay <= 0 {
			return nil
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

func (g *RequestGate) coolingDown(host string) bool {
	return time.Now().Before(g.cooldownDeadline(host))
}

type releaseOnClose struct {
	io.ReadCloser
	release func()
	once    sync.Once
}

func (b *releaseOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}
