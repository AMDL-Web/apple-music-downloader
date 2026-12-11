package applemusic

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

const (
	maxAppleRedirects       = 5
	maxArtworkBytes   int64 = 64 << 20
)

var allowedAppleAuthHosts = func() map[string]struct{} {
	m := make(map[string]struct{}, len(ampapi.DefaultAllowedAPIHosts))
	for _, h := range ampapi.DefaultAllowedAPIHosts {
		m[strings.ToLower(h)] = struct{}{}
	}
	return m
}()

var sensitiveAppleHeaders = []string{
	"Authorization",
	"Media-User-Token",
	"Music-User-Token",
	"X-Apple-Music-User-Token",
}

func validateAppleAuthURL(u *url.URL) error {
	if u == nil || !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("%w: authenticated Apple request requires https", ampapi.ErrDisallowedURL)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if _, ok := allowedAppleAuthHosts[host]; !ok {
		return fmt.Errorf("%w: host %q is not an allowed Apple API host", ampapi.ErrDisallowedURL, host)
	}
	return nil
}

func appleCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxAppleRedirects {
		return fmt.Errorf("stopped after %d redirects", maxAppleRedirects)
	}
	hasAuth := false
	for _, h := range sensitiveAppleHeaders {
		if req.Header.Get(h) != "" || (len(via) > 0 && via[0].Header.Get(h) != "") {
			hasAuth = true
			break
		}
	}
	if !hasAuth {
		return nil
	}
	if err := validateAppleAuthURL(req.URL); err != nil {
		for _, h := range sensitiveAppleHeaders {
			req.Header.Del(h)
		}
		return err
	}
	return nil
}

// IsNotFound reports whether err, or an error it wraps, is Apple answering
// 404 for a catalog resource: the id does not exist in that storefront.
func IsNotFound(err error) bool {
	return ampapi.IsNotFound(err)
}

// IsUserTokenRejected reports whether err, or an error it wraps, is Apple
// refusing the media-user-token a SongLyrics or account request carried.
func IsUserTokenRejected(err error) bool {
	return ampapi.IsUserTokenRejected(err)
}

// IsRateLimited reports whether err, or an error it wraps, is Apple answering
// 429 Too Many Requests, along with any Retry-After delay Apple sent.
func IsRateLimited(err error) (time.Duration, bool) {
	var reqErr *ampapi.RequestError
	if errors.As(err, &reqErr) && reqErr.StatusCode == http.StatusTooManyRequests {
		return reqErr.RetryAfter, true
	}
	var marker interface {
		RateLimited() bool
		RetryDelay() time.Duration
	}
	if errors.As(err, &marker) && marker.RateLimited() {
		return marker.RetryDelay(), true
	}
	return 0, false
}

// cleanAMPAPIError clears parsed upstream Title/Detail suffixes on
// *ampapi.RequestError so Error() keeps the concise sentence format persisted
// in jobs and matched by console UI helpers (for example
// "Apple Music has no album 123 in storefront us (404)"), while preserving the
// bounded raw response excerpt on UpstreamBody() for structured logs.
func cleanAMPAPIError(err error) error {
	if err == nil {
		return nil
	}
	var reqErr *ampapi.RequestError
	if errors.As(err, &reqErr) && reqErr != nil {
		reqErr.Detail = ""
		reqErr.Title = ""
	}
	return err
}

func defaultRetryDelay(header http.Header) time.Duration {
	return limits.DefaultRetryDelay(header)
}
