package applemusic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	defaultCoverTotalBudget    = 25 * time.Second
	defaultCoverAttemptTimeout = 15 * time.Second
	defaultCoverStallTimeout   = 8 * time.Second
	defaultCoverHedgeDelay     = 3 * time.Second
	coverReadBufferBytes       = 32 << 10

	// DefaultCoverTotalBudget is the default wall-clock budget for fetching a
	// track's cover across edge hedging, fresh-edge retries, and alternate URLs.
	DefaultCoverTotalBudget = defaultCoverTotalBudget
)

var (
	// ErrCoverTimeout reports that an artwork fetch exhausted its timeout/stall
	// budget on slow or unresponsive CDN edges without silently downgrading the
	// requested resolution.
	ErrCoverTimeout = errors.New("cover fetch timed out")

	errCoverAttemptTimeout = errors.New("cover attempt timed out")
	errCoverHedgeLost      = errors.New("cover hedge lost")
)

// CoverEventKind classifies live progress notifications emitted by FetchCover
// when a cover fetch triggers slow-edge hedging or exhausts its budget.
type CoverEventKind string

const (
	CoverEventHedge   CoverEventKind = "hedge"
	CoverEventRetry   CoverEventKind = "retry"
	CoverEventTimeout CoverEventKind = "timeout"
)

// CoverEvent describes a notable slow-edge transition inside FetchCover.
type CoverEvent struct {
	Kind CoverEventKind
	Size string
	Err  error
}

type coverProgressHookKey struct{}

// WithCoverProgressHook attaches a callback invoked when FetchCover launches a
// speculative alternate-edge hedge, retries on a fresh edge, or exhausts its
// timeout budget.
func WithCoverProgressHook(ctx context.Context, fn func(CoverEvent)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, coverProgressHookKey{}, fn)
}

func emitCoverEvent(ctx context.Context, ev CoverEvent) {
	if ctx == nil {
		return
	}
	if fn, ok := ctx.Value(coverProgressHookKey{}).(func(CoverEvent)); ok && fn != nil {
		fn(ev)
	}
}

type coverFetchPolicy struct {
	TotalBudget    time.Duration
	AttemptTimeout time.Duration
	StallTimeout   time.Duration
	HedgeDelay     time.Duration
}

func (p coverFetchPolicy) resolved() coverFetchPolicy {
	out := p
	if out.TotalBudget <= 0 {
		out.TotalBudget = defaultCoverTotalBudget
	}
	if out.AttemptTimeout <= 0 {
		out.AttemptTimeout = defaultCoverAttemptTimeout
	}
	if out.StallTimeout <= 0 {
		out.StallTimeout = defaultCoverStallTimeout
	}
	if out.HedgeDelay <= 0 {
		out.HedgeDelay = defaultCoverHedgeDelay
	}
	return out
}

type coverHTTPError struct {
	statusCode int
	status     string
}

func (e coverHTTPError) Error() string {
	return fmt.Sprintf("cover request failed: %s", e.status)
}

// sizeUnavailable reports an explicit upstream 4xx (other than 408/429) that
// indicates this size/variant is not served, warranting fallback to smaller
// standard dimensions.
func (e coverHTTPError) sizeUnavailable() bool {
	return e.statusCode >= 400 && e.statusCode < 500 &&
		e.statusCode != http.StatusRequestTimeout &&
		e.statusCode != http.StatusTooManyRequests
}

type coverTimeoutError struct {
	size  string
	cause error
}

func (e coverTimeoutError) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("cover %s timed out: %v", e.size, e.cause)
	}
	return fmt.Sprintf("cover %s timed out", e.size)
}

func (e coverTimeoutError) Unwrap() []error {
	if e.cause != nil {
		return []error{ErrCoverTimeout, e.cause}
	}
	return []error{ErrCoverTimeout}
}

// NonRetryable prevents outer retryValue wrappers from multiplying FetchCover's
// bounded total budget across multiple outer attempts.
func (coverTimeoutError) NonRetryable() bool { return true }

// WrapCoverTimeout wraps a timeout/deadline cause in a non-retryable
// ErrCoverTimeout error so outer retry loops do not multiply the cover budget.
func WrapCoverTimeout(size string, cause error) error {
	if size == "" {
		size = "5000x5000"
	}
	return coverTimeoutError{size: size, cause: cause}
}

// FetchCover downloads the first artwork in artworkURLs that answers.
//
// Explicit 4xx responses (such as 404/403 when a requested resolution does not
// exist) fall back through smaller standard dimensions. Network timeouts, body
// stalls, and transient 5xx errors never silently downgrade resolution: instead
// they hedge onto an alternate CDN edge IP after HedgeDelay, retry the same
// requested resolution once on a fresh edge within TotalBudget, and return
// ErrCoverTimeout (NonRetryable) if the budget expires so callers can skip
// artwork instead of stalling audio tracks.
func (c *CatalogClient) FetchCover(ctx context.Context, artworkURLs []string, format, size string) ([]byte, error) {
	if format == "" {
		format = "jpg"
	}
	policy := c.coverPolicy.resolved()
	budgetCtx, cancelBudget := context.WithTimeout(ctx, policy.TotalBudget)
	defer cancelBudget()

	var lastErr, timeoutErr error
	for _, artworkURL := range artworkURLs {
		if artworkURL == "" {
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if budgetCtx.Err() != nil {
			break
		}
		for _, coverSize := range coverSizeFallbacks(size) {
			data, err := c.fetchCoverSize(budgetCtx, ctx, artworkURL, format, coverSize, policy)
			if err == nil && len(data) > 0 {
				return data, nil
			}
			lastErr = err
			if isCoverTransientTimeout(err) && timeoutErr == nil {
				timeoutErr = err
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var httpErr coverHTTPError
			if errors.As(err, &httpErr) && httpErr.sizeUnavailable() {
				// Upstream explicitly rejected this dimension (e.g. 404/403);
				// continue to the next smaller standard size.
				continue
			}
			// Transient network timeout/stall/5xx: do NOT walk down smaller
			// resolutions on a slow CDN edge. Move on to any alternate URL or
			// fail fast with ErrCoverTimeout.
			break
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if lastErr == nil && timeoutErr == nil {
		return nil, fmt.Errorf("no artwork url available")
	}
	if timeoutErr != nil || isCoverTransientTimeout(lastErr) || budgetCtx.Err() != nil {
		cause := timeoutErr
		if cause == nil {
			cause = lastErr
		}
		pref := size
		if pref == "" {
			pref = "5000x5000"
		}
		emitCoverEvent(ctx, CoverEvent{Kind: CoverEventTimeout, Size: pref, Err: cause})
		return nil, coverTimeoutError{size: pref, cause: cause}
	}
	return nil, lastErr
}

// fetchCoverSize fetches one (artworkURL, format, coverSize) using speculative
// alternate-edge hedging and at most one fresh-edge retry on transient failure,
// all bounded by budgetCtx.
func (c *CatalogClient) fetchCoverSize(
	budgetCtx, callerCtx context.Context,
	artworkURL, format, coverSize string,
	policy coverFetchPolicy,
) ([]byte, error) {
	data, failedIP, err := c.fetchCoverSizeHedged(budgetCtx, callerCtx, artworkURL, format, coverSize, policy)
	if err == nil && len(data) > 0 {
		return data, nil
	}
	if callerCtx.Err() != nil || budgetCtx.Err() != nil {
		return nil, err
	}
	var httpErr coverHTTPError
	if errors.As(err, &httpErr) && httpErr.sizeUnavailable() {
		return nil, err
	}
	// Primary (and any hedge) failed transiently and deprioritized their bad
	// edge IPs. If enough budget remains, try the same resolution once more on
	// a fresh connection avoiding the failed edge before giving up.
	if deadline, ok := budgetCtx.Deadline(); !ok || time.Until(deadline) > time.Second {
		emitCoverEvent(callerCtx, CoverEvent{Kind: CoverEventRetry, Size: coverSize, Err: err})
		retryCtx := withCoverHedgeDial(budgetCtx, failedIP)
		data2, err2 := c.fetchCoverAttempt(retryCtx, artworkURL, format, coverSize, policy, nil)
		if err2 == nil && len(data2) > 0 {
			return data2, nil
		}
		if err2 != nil {
			return nil, err2
		}
	}
	return nil, err
}

func (c *CatalogClient) fetchCoverSizeHedged(
	budgetCtx, callerCtx context.Context,
	artworkURL, format, coverSize string,
	policy coverFetchPolicy,
) ([]byte, string, error) {
	type attemptResult struct {
		data []byte
		err  error
	}

	raceCtx, cancelRace := context.WithCancelCause(budgetCtx)
	defer cancelRace(errCoverHedgeLost)

	var primaryPeer atomic.Pointer[string]
	primaryCh := make(chan attemptResult, 1)
	go func() {
		data, err := c.fetchCoverAttempt(raceCtx, artworkURL, format, coverSize, policy, &primaryPeer)
		primaryCh <- attemptResult{data: data, err: err}
	}()

	var hedgeTimer *time.Timer
	var hedgeFire <-chan time.Time
	if policy.HedgeDelay > 0 && policy.HedgeDelay < policy.AttemptTimeout {
		hedgeTimer = time.NewTimer(policy.HedgeDelay)
		defer hedgeTimer.Stop()
		hedgeFire = hedgeTimer.C
	}

	select {
	case res := <-primaryCh:
		return res.data, loadArtworkIP(&primaryPeer), res.err
	case <-hedgeFire:
		// Primary has not finished within HedgeDelay: launch one speculative
		// request on an alternate edge IP for the same resolution.
		emitCoverEvent(callerCtx, CoverEvent{Kind: CoverEventHedge, Size: coverSize})
		hedgeCtx := withCoverHedgeDial(raceCtx, loadArtworkIP(&primaryPeer))
		var hedgePeer atomic.Pointer[string]
		hedgeCh := make(chan attemptResult, 1)
		go func() {
			data, err := c.fetchCoverAttempt(hedgeCtx, artworkURL, format, coverSize, policy, &hedgePeer)
			hedgeCh <- attemptResult{data: data, err: err}
		}()

		var (
			transientErr     error
			unavailableErr   error
			unavailableCount int
		)
		recordFailure := func(err error) {
			if err == nil {
				err = errors.New("empty artwork response")
			}
			var httpErr coverHTTPError
			if errors.As(err, &httpErr) && httpErr.sizeUnavailable() {
				unavailableCount++
				if unavailableErr == nil {
					unavailableErr = err
				}
				return
			}
			if transientErr == nil {
				transientErr = err
			}
		}

		remaining := 2
		for remaining > 0 {
			select {
			case res := <-primaryCh:
				primaryCh = nil
				remaining--
				if res.err == nil && len(res.data) > 0 {
					cancelRace(errCoverHedgeLost)
					if remaining > 0 {
						<-hedgeCh
					}
					return res.data, "", nil
				}
				recordFailure(res.err)
			case res := <-hedgeCh:
				hedgeCh = nil
				remaining--
				if res.err == nil && len(res.data) > 0 {
					cancelRace(errCoverHedgeLost)
					if remaining > 0 {
						<-primaryCh
					}
					return res.data, "", nil
				}
				recordFailure(res.err)
			}
		}
		failedIP := loadArtworkIP(&primaryPeer)
		if failedIP == "" {
			failedIP = loadArtworkIP(&hedgePeer)
		}
		// Only report size-unavailable (allowing fallback to smaller dimensions)
		// when BOTH edges rejected the size; a single edge's 403/404 must not
		// cancel or override a peer that was delivering or transiently failed.
		if unavailableCount == 2 && unavailableErr != nil {
			return nil, failedIP, unavailableErr
		}
		if transientErr != nil {
			return nil, failedIP, transientErr
		}
		return nil, failedIP, unavailableErr
	}
}

func coverSizeFallbacks(preferred string) []string {
	defaults := []string{"5000x5000", "3000x3000", "1400x1400", "600x600", "300x300"}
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
	u := artworkURL
	if format != "" && format != "jpg" && strings.Contains(u, "bb.jpg") {
		u = strings.Replace(u, "bb.jpg", "bb."+format, 1)
	}
	u = strings.ReplaceAll(u, "{w}x{h}", size)
	u = strings.ReplaceAll(u, "{f}", format)
	return u
}

func (c *CatalogClient) coverHTTPClient() *http.Client {
	if c.http != nil {
		if _, isDefault := c.http.Transport.(*catalogTransport); !isDefault {
			// Tests (such as newTestClient) replace c.http.Transport directly.
			// Use a zero-Timeout shallow copy so our own per-attempt and stall
			// timers govern cancellation cleanly.
			cp := *c.http
			cp.Timeout = 0
			return &cp
		}
	}
	if c.artworkHTTP != nil {
		return c.artworkHTTP
	}
	if c.http != nil {
		cp := *c.http
		cp.Timeout = 0
		return &cp
	}
	return http.DefaultClient
}

func (c *CatalogClient) fetchCoverAttempt(
	ctx context.Context,
	artworkURL, format, size string,
	policy coverFetchPolicy,
	peerOut *atomic.Pointer[string],
) ([]byte, error) {
	if artworkURL == "" {
		return nil, fmt.Errorf("empty artwork url")
	}
	u := formatArtworkURL(artworkURL, format, size)

	attemptCtx, cancelAttempt := context.WithCancelCause(ctx)
	defer cancelAttempt(nil)

	var attemptTimer *time.Timer
	if policy.AttemptTimeout > 0 {
		attemptTimer = time.AfterFunc(policy.AttemptTimeout, func() {
			cancelAttempt(errCoverAttemptTimeout)
		})
		defer attemptTimer.Stop()
	}

	reqCtx := attemptCtx
	if peerOut != nil {
		reqCtx = httptrace.WithClientTrace(reqCtx, &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				if info.Conn != nil && info.Conn.RemoteAddr() != nil {
					if ip := remoteArtworkIP(info.Conn.RemoteAddr().String()); ip != "" {
						peerOut.Store(&ip)
					}
				}
			},
		})
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
	req.Header.Set("Referer", "https://music.apple.com/")

	resp, err := c.gate.DoWith429Retry(reqCtx, c.coverHTTPClient(), req, false, c.retryDelay)
	if err != nil {
		if cause := context.Cause(attemptCtx); errors.Is(cause, errCoverAttemptTimeout) {
			return nil, fmt.Errorf("cover %s exceeded %s: %w", size, policy.AttemptTimeout, errCoverAttemptTimeout)
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		if !isArtworkDegradedStatus(resp.StatusCode) {
			drainBody(resp.Body)
		}
		return nil, coverHTTPError{statusCode: resp.StatusCode, status: resp.Status}
	}
	return readCoverBodyWithStall(attemptCtx, cancelAttempt, resp.Body, maxArtworkBytes, policy.StallTimeout, policy.AttemptTimeout, size)
}

func readCoverBodyWithStall(
	attemptCtx context.Context,
	cancel context.CancelCauseFunc,
	body io.Reader,
	limit int64,
	stall, attemptTimeout time.Duration,
	size string,
) ([]byte, error) {
	var stallTimer *time.Timer
	var resetInterval time.Duration
	var lastReset time.Time
	if stall > 0 {
		stallTimer = time.AfterFunc(stall, func() {
			cancel(errCoverStalled)
		})
		defer stallTimer.Stop()
		resetInterval = min(stall/4, 500*time.Millisecond)
		lastReset = time.Now()
	}

	var buf bytes.Buffer
	chunk := make([]byte, coverReadBufferBytes)
	for {
		n, err := body.Read(chunk)
		if n > 0 {
			if int64(buf.Len()+n) > limit {
				return nil, fmt.Errorf("upstream response exceeded limit of %d bytes", limit)
			}
			buf.Write(chunk[:n])
			if stallTimer != nil {
				if now := time.Now(); resetInterval <= 0 || now.Sub(lastReset) >= resetInterval {
					stallTimer.Reset(stall)
					lastReset = now
				}
			}
		}
		if err == io.EOF {
			return buf.Bytes(), nil
		}
		if err != nil {
			cause := context.Cause(attemptCtx)
			switch {
			case errors.Is(cause, errCoverStalled):
				return nil, fmt.Errorf("cover %s stalled (no bytes for %s): %w", size, stall, errCoverStalled)
			case errors.Is(cause, errCoverAttemptTimeout):
				return nil, fmt.Errorf("cover %s body exceeded %s: %w", size, attemptTimeout, errCoverAttemptTimeout)
			default:
				return nil, err
			}
		}
	}
}

func isCoverTransientTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrCoverTimeout) ||
		errors.Is(err, errCoverStalled) ||
		errors.Is(err, errCoverAttemptTimeout) ||
		errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr interface{ Timeout() bool }
	return errors.As(err, &netErr) && netErr.Timeout()
}
