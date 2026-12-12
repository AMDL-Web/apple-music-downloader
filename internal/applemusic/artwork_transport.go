package applemusic

import (
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const (
	artworkDialTimeout           = 8 * time.Second
	artworkTLSHandshakeTimeout   = 8 * time.Second
	artworkResponseHeaderTimeout = 8 * time.Second
	artworkBadIPTTL              = 2 * time.Minute
)

func newArtworkEdgeTransport(maxParallel int, proxyURL func() string) *cdnhttp.EdgeTransport {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	return cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{
		MaxParallel:           max(16, maxParallel),
		ProxyURL:              proxyURL,
		DialTimeout:           artworkDialTimeout,
		TLSHandshakeTimeout:   artworkTLSHandshakeTimeout,
		ResponseHeaderTimeout: artworkResponseHeaderTimeout,
		BadIPTTL:              artworkBadIPTTL,
	})
}
