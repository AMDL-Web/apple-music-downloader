package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"amdl/internal/config"
)

func TestNetworkProbeHandlerValidationAndCredentialResolution(t *testing.T) {
	t.Parallel()

	const savedProxy = "socks5://alice:top-secret-pw@127.0.0.1:40000"
	cfg := config.Default()
	cfg.Catalog.Proxy = savedProxy
	srv := newServer(t, Deps{Config: config.NewStore(cfg)})

	var seenProxy string
	srv.probeCatalogProxy = func(_ context.Context, u *url.URL) NetworkTestResult {
		if u != nil {
			seenProxy = u.String()
		} else {
			seenProxy = ""
		}
		return NetworkTestResult{Succeeded: true, LatencyMS: 38, Detail: "amp-api.music.apple.com"}
	}
	var seenCDN string
	srv.probeMediaCDNIP = func(_ context.Context, ip string) NetworkTestResult {
		seenCDN = ip
		return NetworkTestResult{Succeeded: true, LatencyMS: 21, Detail: "17.253.85.134"}
	}
	routes := srv.Routes()

	// Redacted value resolves back to saved credentials without leaking them.
	redacted := config.RedactProxyURL(savedProxy)
	rec := requestJSON(t, routes, http.MethodPost, "/api/v1/config/test-network",
		`{"target":"catalog_proxy","value":"`+redacted+`"}`)
	if rec.Code != http.StatusOK || seenProxy != savedProxy {
		t.Fatalf("redacted probe = %d %s (seenProxy=%q)", rec.Code, rec.Body.String(), seenProxy)
	}
	if strings.Contains(rec.Body.String(), "top-secret-pw") {
		t.Fatalf("response leaked proxy password: %s", rec.Body.String())
	}

	// Empty proxy probes direct route.
	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/test-network",
		`{"target":"catalog_proxy","value":""}`)
	if rec.Code != http.StatusOK || seenProxy != "" {
		t.Fatalf("direct probe = %d %s (seenProxy=%q)", rec.Code, rec.Body.String(), seenProxy)
	}

	// Valid CDN IP probes the candidate IP.
	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/test-network",
		`{"target":"media_cdn_ip","value":"17.253.85.134"}`)
	if rec.Code != http.StatusOK || seenCDN != "17.253.85.134" {
		t.Fatalf("cdn probe = %d %s (seenCDN=%q)", rec.Code, rec.Body.String(), seenCDN)
	}

	// Invalid target -> 400.
	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/test-network", `{"target":"other","value":""}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid target = %d %s", rec.Code, rec.Body.String())
	}

	// Invalid proxy URL -> 422 without leaking password.
	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/test-network",
		`{"target":"catalog_proxy","value":"ftp://bob:leak-me@127.0.0.1:1080"}`)
	if rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), "leak-me") {
		t.Fatalf("invalid proxy = %d %s", rec.Code, rec.Body.String())
	}

	// Invalid CDN IP -> 422.
	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/test-network",
		`{"target":"media_cdn_ip","value":"not-an-ip"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid cdn ip = %d %s", rec.Code, rec.Body.String())
	}
}

func TestProbeCatalogProxyURLStatusesAndProxyRouting(t *testing.T) {
	t.Parallel()

	// 401 from Apple amp-api (unauthenticated HEAD) counts as reachable.
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer okSrv.Close()

	res := probeCatalogProxyURL(context.Background(), okSrv.URL, nil)
	if !res.Succeeded || res.Detail == "" {
		t.Fatalf("401 probe = %+v, want Succeeded=true", res)
	}

	// 503 Service Unavailable (datacenter IP block) counts as failure.
	blockedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer blockedSrv.Close()

	res = probeCatalogProxyURL(context.Background(), blockedSrv.URL, nil)
	if res.Succeeded || !strings.Contains(res.Error, "503") {
		t.Fatalf("503 probe = %+v, want Succeeded=false with 503", res)
	}

	// HTTP proxy path succeeds when proxy answers 401.
	proxyURL, err := url.Parse(okSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	res = probeCatalogProxyURL(context.Background(), "http://amp-api.music.apple.com/v1/catalog/us/storefronts", proxyURL)
	if !res.Succeeded || res.Detail != "amp-api.music.apple.com" {
		t.Fatalf("proxied probe = %+v, want Succeeded=true", res)
	}
}

func TestProbeMediaCDNTargetTLSHandshake(t *testing.T) {
	t.Parallel()

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	host, port, err := net.SplitHostPort(strings.TrimPrefix(ts.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	res := probeMediaCDNTarget(context.Background(), "example.com", port, host, &tls.Config{
		RootCAs:    ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		ServerName: "example.com",
		MinVersion: tls.VersionTLS12,
	})
	if !res.Succeeded || res.Detail != host {
		t.Fatalf("TLS probe = %+v, want Succeeded=true detail=%q", res, host)
	}

	// Strict hostname mismatch must fail closed.
	mismatch := probeMediaCDNTarget(context.Background(), "aod.itunes.apple.com", port, host, &tls.Config{
		RootCAs:    ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		ServerName: "aod.itunes.apple.com",
		MinVersion: tls.VersionTLS12,
	})
	if mismatch.Succeeded || mismatch.Error == "" {
		t.Fatalf("hostname mismatch probe = %+v, want Succeeded=false", mismatch)
	}

	// JSON shape matches OpenAPI NetworkTestResponse.
	raw, err := json.Marshal(res)
	if err != nil || !strings.Contains(string(raw), `"latency_ms"`) {
		t.Fatalf("marshal NetworkTestResult = %s, %v", raw, err)
	}
}
