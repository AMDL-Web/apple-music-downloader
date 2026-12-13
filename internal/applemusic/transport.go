package applemusic

import (
	"errors"
	"net/http"
	"time"

	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

const maxArtworkBytes int64 = 64 << 20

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
