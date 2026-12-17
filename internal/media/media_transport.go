package media

import (
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"amdl/internal/browsernet"
	"amdl/internal/config"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const mediaBadIPTTL = cdnhttp.DefaultBadIPTTL

// mediaTransport adapts amcore-hiro-go/cdnhttp.EdgeTransport to amdl's live
// download.media_cdn_ip config string, preserving fail-closed validation on
// invalid IP entries for Apple media CDN hosts.
type mediaTransport struct {
	edge      *cdnhttp.EdgeTransport
	browserRT http.RoundTripper
	cdnIP     func() string
}

func newMediaTransport(maxParallel int, cdnIP func() string) *mediaTransport {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	return newMediaTransportWithOptions(cdnhttp.EdgeTransportOptions{
		MaxParallel:           maxParallel,
		DialTimeout:           transportDialTimeout,
		TLSHandshakeTimeout:   transportTLSHandshakeTimeout,
		ResponseHeaderTimeout: transportResponseHeaderTimeout,
		BadIPTTL:              mediaBadIPTTL,
	}, cdnIP)
}

func newMediaTransportWithOptions(opts cdnhttp.EdgeTransportOptions, cdnIP func() string) *mediaTransport {
	if cdnIP != nil {
		opts.PinnedIPs = func() []netip.Addr {
			raw := strings.TrimSpace(cdnIP())
			if raw == "" {
				return nil
			}
			parsed, err := config.ParseMediaCDNIPs(raw)
			if err != nil {
				return nil
			}
			return parsed
		}
	}
	if len(opts.PinnedHosts) == 0 {
		opts.PinnedHosts = cdnhttp.DefaultMediaCDNHosts()
	}
	return &mediaTransport{
		edge:      cdnhttp.NewEdgeTransport(opts),
		browserRT: browsernet.MediaRoundTripper(),
		cdnIP:     cdnIP,
	}
}

func (mt *mediaTransport) CloseIdleConnections() {
	if mt == nil || mt.edge == nil {
		return
	}
	mt.edge.CloseIdleConnections()
}

func (mt *mediaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if mt.browserRT != nil {
		return mt.browserRT.RoundTrip(req)
	}
	if mt.cdnIP != nil && req != nil && req.URL != nil && isAppleMediaCDNHost(req.URL.Hostname()) {
		if raw := strings.TrimSpace(mt.cdnIP()); raw != "" {
			if _, err := config.ParseMediaCDNIPs(raw); err != nil {
				return nil, fmt.Errorf("invalid download.media_cdn_ip %q: %w", raw, err)
			}
		}
	}
	return mt.edge.RoundTrip(req)
}

func canonicalHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

// isAppleMediaCDNHost reports whether host is an Apple media CDN hostname
// eligible for download.media_cdn_ip pinning.
func isAppleMediaCDNHost(host string) bool {
	return slices.Contains(cdnhttp.DefaultMediaCDNHosts(), canonicalHost(host))
}
