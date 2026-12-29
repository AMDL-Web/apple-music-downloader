package applemusic

import (
	"errors"
	"net/http"
	"strings"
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

type conciseAMPError struct {
	err error
}

func (e conciseAMPError) Error() string {
	var reqErr ampapi.RequestError
	if !errors.As(e.err, &reqErr) || (reqErr.Detail == "" && reqErr.Title == "") {
		return e.err.Error()
	}
	orig := reqErr.Error()
	reqErr.Detail = ""
	reqErr.Title = ""
	concise := reqErr.Error()
	full := e.err.Error()
	if full == orig {
		return concise
	}
	if replaced := strings.Replace(full, orig, concise, 1); replaced != full {
		return replaced
	}
	return full
}

func (e conciseAMPError) Unwrap() error { return e.err }

// cleanAMPAPIError wraps errors carrying an *ampapi.RequestError with parsed
// upstream Title/Detail suffixes so Error() keeps the concise sentence format
// persisted in jobs and matched by console UI helpers (for example
// "Apple Music has no album 123 in storefront us (404)"), without mutating the
// underlying RequestError and while preserving UpstreamBody(), errors.Is, and
// errors.As.
func cleanAMPAPIError(err error) error {
	if err == nil {
		return nil
	}
	var already conciseAMPError
	if errors.As(err, &already) {
		return err
	}
	var reqErr ampapi.RequestError
	if !errors.As(err, &reqErr) || (reqErr.Detail == "" && reqErr.Title == "") {
		return err
	}
	return conciseAMPError{err: err}
}

func defaultRetryDelay(header http.Header) time.Duration {
	return limits.DefaultRetryDelay(header)
}
