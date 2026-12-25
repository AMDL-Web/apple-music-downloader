package applemusic

import (
	"time"

	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const (
	artworkDialTimeout           = 3 * time.Second
	artworkTLSHandshakeTimeout   = 4 * time.Second
	artworkResponseHeaderTimeout = 15 * time.Second
	artworkBadIPTTL              = 2 * time.Minute

	defaultCoverMaxParallel     = 16
	constrainedCoverMaxParallel = 8

	defaultCoverMaxHedges     = 2
	constrainedCoverMaxHedges = 1
)

func newCoverRequestGate(maxParallel int, constrained bool) *limits.RequestGate {
	limit := max(defaultCoverMaxParallel, maxParallel)
	if constrained {
		limit = min(limit, constrainedCoverMaxParallel)
	}
	// Cover requests pass rateLimited=false, so the token bucket stays full and
	// Saturated() only trips when the cover pool itself fills or the artwork CDN
	// host is in 429 cooldown — never because Catalog API or lyrics are busy.
	return limits.NewRequestGate(limit, limit, limit)
}

func newArtworkEdgeTransport(maxParallel int, proxyURL func() string) *cdnhttp.EdgeTransport {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	return cdnhttp.NewCoverEdgeTransport(cdnhttp.EdgeTransportOptions{
		MaxParallel:           max(16, maxParallel),
		ProxyURL:              proxyURL,
		DialTimeout:           artworkDialTimeout,
		TLSHandshakeTimeout:   artworkTLSHandshakeTimeout,
		ResponseHeaderTimeout: artworkResponseHeaderTimeout,
		BadIPTTL:              artworkBadIPTTL,
	}, cdnhttp.CoverIPPoolOptions{})
}

func coverHedgeSettings(constrained bool) (maxHedges int, budget *cdnhttp.CoverHedgeBudget) {
	if constrained {
		return constrainedCoverMaxHedges, cdnhttp.NewCoverHedgeBudget(constrainedCoverMaxHedges)
	}
	return defaultCoverMaxHedges, cdnhttp.NewCoverHedgeBudget(defaultCoverMaxHedges)
}
