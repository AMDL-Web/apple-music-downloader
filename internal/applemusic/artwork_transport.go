package applemusic

import (
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const (
	artworkDialTimeout           = 3 * time.Second
	artworkTLSHandshakeTimeout   = 4 * time.Second
	artworkResponseHeaderTimeout = 8 * time.Second
	artworkBadIPTTL              = 2 * time.Minute

	defaultCoverMaxHedges     = 2
	constrainedCoverMaxHedges = 1
)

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
