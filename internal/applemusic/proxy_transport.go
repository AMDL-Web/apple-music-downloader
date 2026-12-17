package applemusic

import (
	"net/http"

	"amdl/internal/browsernet"
	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/playback"
)

// CatalogOption configures optional runtime hooks on CatalogClient.
type CatalogOption func(*catalogOptions)

type catalogOptions struct {
	playbackHints    *playback.HintStore
	proxyURL         func() string
	gate             *limits.RequestGate
	devTokenProvider ampapi.DeveloperTokenProvider
}

// WithProxy configures a dynamic reader for catalog.proxy called on every
// catalog HTTP request. Returning an empty string falls back to the process
// environment proxy variables (http.ProxyFromEnvironment); returning a
// different URL evicts idle catalog connections before the request runs.
func WithProxy(proxyURL func() string) CatalogOption {
	return func(o *catalogOptions) {
		o.proxyURL = proxyURL
	}
}

func withRequestGate(gate *limits.RequestGate) CatalogOption {
	return func(o *catalogOptions) {
		o.gate = gate
	}
}

func withDeveloperTokenProvider(provider ampapi.DeveloperTokenProvider) CatalogOption {
	return func(o *catalogOptions) {
		o.devTokenProvider = provider
	}
}

// NewProxyHTTPClient builds an *http.Client that dynamically follows
// catalog.proxy (evicting idle connections on change and redacting embedded
// proxy passwords in errors) without AMP-only redirect restrictions.
//
// Embedded Apple Root CAs are applied strictly to Apple GSA provisioning hosts
// (gsa.apple.com / gsas.apple.com); all other hosts use the system trust store.
func NewProxyHTTPClient(maxParallel int, proxyURL func() string) *http.Client {
	return cdnhttp.NewProxyHTTPClient(proxyURL, cdnhttp.ProxyOptions{
		MaxParallel:   maxParallel,
		BaseTransport: browsernet.ControlTransport(maxParallel),
	})
}

func newCatalogTransport(base *http.Transport, proxyURL func() string) *cdnhttp.ProxyTransport {
	if ct := browsernet.ControlTransport(0); ct != nil {
		base = ct
	}
	return cdnhttp.NewProxyTransport(proxyURL, cdnhttp.ProxyOptions{
		BaseTransport:        base,
		DisableAppleGSARoots: true,
	})
}
