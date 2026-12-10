package applemusic

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

var (
	indexJSPattern = regexp.MustCompile(`/assets/index[~-][^"'\s]+\.js`)
	jwtPattern     = regexp.MustCompile(`eyJ[A-Za-z0-9_\-=]+\.[A-Za-z0-9_\-=]+\.[A-Za-z0-9_\-=]+`)
)

// WebToken satisfies ampapi.DeveloperTokenProvider so an embedded
// *amcore.Manager shares this CatalogClient's scraped web-player JWT cache
// instead of scraping music.apple.com independently.
func (c *CatalogClient) WebToken(ctx context.Context, forceRefresh bool) (string, time.Time, error) {
	return c.webToken.getWithExpiry(ctx, forceRefresh)
}

// scrapeWebToken is webToken's fetch: it reads the web-player JWT out of
// music.apple.com's JS bundle, matching both index~ and index- bundle names,
// preferring WebPlayKid JWTs, and clamping cache TTL to the JWT's real exp.
func (c *CatalogClient) scrapeWebToken(ctx context.Context) (string, time.Duration, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://music.apple.com", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := c.doAppleRequest(ctx, req, false)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", 0, fmt.Errorf("fetch Apple Music web player failed: %s", resp.Status)
	}
	body, err := readLimited(resp.Body, maxWebPlayerPageBytes)
	if err != nil {
		return "", 0, err
	}
	jsPaths := uniqueStrings(indexJSPattern.FindAllString(string(body), -1))
	if len(jsPaths) == 0 {
		return "", 0, fmt.Errorf("cannot find Apple Music index js")
	}
	var fallbackToken string
	for _, jsPath := range jsPaths {
		req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "https://music.apple.com"+jsPath, nil)
		req.Header.Set("User-Agent", "Mozilla/5.0")
		jsResp, err := c.doAppleRequest(ctx, req, false)
		if err != nil {
			return "", 0, err
		}
		jsBody, readErr := readLimited(jsResp.Body, maxWebPlayerJSBytes)
		jsResp.Body.Close()
		if jsResp.StatusCode >= 300 {
			return "", 0, fmt.Errorf("fetch Apple Music web player script failed: %s", jsResp.Status)
		}
		if readErr != nil {
			return "", 0, readErr
		}
		candidates := jwtPattern.FindAllString(string(jsBody), -1)
		for _, tok := range candidates {
			if hasWebPlayKid(tok) {
				ttl := clampTokenTTL(tok, c.cfg.TokenTTL())
				c.logger.Debug("scraped Apple Music web token", "kid", "WebPlayKid", "ttl_s", int(ttl.Seconds()))
				return tok, ttl, nil
			}
			if fallbackToken == "" {
				fallbackToken = tok
			}
		}
	}
	if fallbackToken == "" {
		return "", 0, fmt.Errorf("cannot find Apple Music authorization token")
	}
	ttl := clampTokenTTL(fallbackToken, c.cfg.TokenTTL())
	c.logger.Debug("scraped Apple Music web token", "kid", "fallback", "ttl_s", int(ttl.Seconds()))
	return fallbackToken, ttl, nil
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func hasWebPlayKid(tok string) bool {
	head, _, ok := strings.Cut(tok, ".")
	if !ok {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(head)
	if err != nil {
		return false
	}
	var hdr struct {
		Kid string `json:"kid"`
	}
	return json.Unmarshal(raw, &hdr) == nil && hdr.Kid == "WebPlayKid"
}

func clampTokenTTL(tok string, fallback time.Duration) time.Duration {
	exp, ok := ampapi.ParseJWTExpiry(tok)
	if !ok {
		return fallback
	}
	remaining := time.Until(exp) - time.Hour
	if remaining <= 0 {
		return fallback
	}
	if fallback > 0 && fallback < remaining {
		return fallback
	}
	return remaining
}

// tokenRefreshCheckInterval bounds how often the background refresher run by
// RunTokenRefresher wakes to re-check the scraped-token caches. Each wake
// only compares timestamps under a lock; it scrapes Apple solely when a cached
// token is within tokenRefreshLead of its cached expiry.
const tokenRefreshCheckInterval = time.Minute

// tokenRefreshLead is how far before a scraped token's cached expiry the
// background refresher renews it, so a request never has to scrape inline and
// the token never lapses in the gap between two refresh checks. It stays
// comfortably below the smallest realistic effective TTL (half of the one-hour
// minimum token_cache_ttl) and above tokenRefreshCheckInterval.
const tokenRefreshLead = 5 * time.Minute

// RunTokenRefresher proactively re-scrapes the music.apple.com web tokens
// shortly before their cached validity lapses, so catalog and enhanced-HLS
// requests never pay the inline scrape latency and never hit a lapsed token. It
// only renews a token that has already been fetched at least once (a non-empty
// cache); it never scrapes a token nothing has used yet. It blocks until ctx is
// done and returns once a refresh in flight has stopped; run it once, on its
// own goroutine.
func (c *CatalogClient) RunTokenRefresher(ctx context.Context) {
	c.runTokenRefresher(ctx, tokenRefreshCheckInterval)
}

func (c *CatalogClient) runTokenRefresher(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.refreshExpiringWebToken(ctx)
		}
	}
}

// refreshExpiringWebToken renews the scraped token when it is within
// tokenRefreshLead of its cached expiry.
func (c *CatalogClient) refreshExpiringWebToken(ctx context.Context) {
	if err := c.webToken.refreshIfExpiring(ctx, tokenRefreshLead); err != nil {
		c.logger.Warn("proactive web token refresh failed; keeping cached token until it expires", "error", err)
	}
}

// WarmWebToken proactively populates the scraped web-player JWT cache when it
// is empty or expired, so the first catalog or search request does not block on
// scraping music.apple.com. Errors are logged and ignored so offline startup or
// transient failures never block the caller.
func (c *CatalogClient) WarmWebToken(ctx context.Context) {
	if _, err := c.webToken.get(ctx); err != nil && ctx.Err() == nil {
		c.logger.Warn("proactive web token warmup failed; first request will retry", "error", err)
	}
}

// appleRequest is an authorized Apple request as doWithWebAuth rebuilds it
// for its retry.
type appleRequest struct {
	method string
	url    string
	// body, when set, is sent as JSON. It stays bytes so the retry can send it
	// again.
	body []byte
	// mediaUserToken, when set, is sent in userTokenHeader (Media-User-Token
	// when that is empty) for requests that need the user's subscription
	// identity.
	mediaUserToken  string
	userTokenHeader string
}

// doWithWebAuth sends r with the scraped web-player JWT and the Origin header
// that token is scoped to. On a 401 it drops that token (only if it is still
// the cached one), fetches another and sends r once more; any other status, a
// second 401 included, goes back to the caller as-is.
func (c *CatalogClient) doWithWebAuth(ctx context.Context, r appleRequest) (*http.Response, error) {
	parsedURL, err := url.Parse(r.url)
	if err != nil {
		return nil, err
	}
	if err := validateAppleAuthURL(parsedURL); err != nil {
		return nil, err
	}
	send := func(token string) (*http.Response, error) {
		var body io.Reader
		if r.body != nil {
			body = bytes.NewReader(r.body)
		}
		req, err := http.NewRequestWithContext(ctx, r.method, r.url, body)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if r.body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if r.mediaUserToken != "" {
			header := r.userTokenHeader
			if header == "" {
				header = "Media-User-Token"
			}
			req.Header.Set(header, r.mediaUserToken)
		}
		req.Header.Set("Origin", "https://music.apple.com")
		req.Header.Set("User-Agent", "Mozilla/5.0")
		return c.doAppleRequest(ctx, req, true)
	}

	token, err := c.webToken.get(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := send(token)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	drainAndClose(resp.Body)

	c.webToken.invalidate(token)
	token, err = c.webToken.get(ctx)
	if err != nil {
		return nil, err
	}
	return send(token)
}
