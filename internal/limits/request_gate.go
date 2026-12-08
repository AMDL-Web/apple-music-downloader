package limits

import (
	"net/http"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// RequestGate combines a shared request-concurrency limit, a token bucket for
// rate-limited endpoints, and host-scoped 429 cooldowns. Aliasing
// ampapi.RequestGate lets AMDL's CatalogClient, media pipeline, and amcore's
// ampapi.Client share one exact gate instance.
type RequestGate = ampapi.RequestGate

// NewRequestGate returns a gate admitting maxParallel concurrent requests and,
// for rate-limited ones, requestsPerSecond with the given burst.
func NewRequestGate(maxParallel, requestsPerSecond, burst int) *RequestGate {
	return ampapi.NewRequestGate(maxParallel, requestsPerSecond, burst)
}

// DefaultRetryDelay parses Retry-After as either delta-seconds or an HTTP date,
// falling back to 1s + [0, 250ms) jitter.
func DefaultRetryDelay(header http.Header) time.Duration {
	return ampapi.DefaultRetryDelay(header)
}
