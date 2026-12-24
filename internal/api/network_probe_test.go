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

func TestProbeMediaCDNTargetHTTPViaPoolAndServerErrors(t *testing.T) {
	t.Parallel()

	// 1. 403 Forbidden with Apple Via header counts as reachable and extracts PoP.
	appleEdge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("probe method = %s, want HEAD", r.Method)
		}
		w.Header().Set("Via", "http/1.1 hkhkg1-edge-fx-014.ts.apple.com (acdn/29.17865)")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer appleEdge.Close()

	host, port, err := net.SplitHostPort(strings.TrimPrefix(appleEdge.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	tlsCfg := &tls.Config{
		RootCAs:    appleEdge.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		ServerName: "example.com",
		MinVersion: tls.VersionTLS12,
	}
	res := probeMediaCDNTarget(context.Background(), "example.com", port, host, tlsCfg)
	if !res.Succeeded || res.Detail != host+" (hkhkg1)" {
		t.Fatalf("Apple Via probe = %+v, want Succeeded=true detail=%q", res, host+" (hkhkg1)")
	}

	// 2. 503 edge response counts as failure.
	badEdge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer badEdge.Close()
	badHost, badPort, err := net.SplitHostPort(strings.TrimPrefix(badEdge.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	badRes := probeMediaCDNTarget(context.Background(), "example.com", badPort, badHost, &tls.Config{
		RootCAs:    badEdge.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		ServerName: "example.com",
		MinVersion: tls.VersionTLS12,
	})
	if badRes.Succeeded || !strings.Contains(badRes.Error, "503") {
		t.Fatalf("503 edge probe = %+v, want Succeeded=false with 503", badRes)
	}

	// 3. Multi-IP pool probes every IP concurrently; full success reports best
	// latency and PoP summary, while partial failure reports both ok detail and
	// the failing IP.
	poolAddrs, err := config.ParseMediaCDNIPs("17.253.85.134, 17.253.85.138")
	if err != nil {
		t.Fatal(err)
	}
	allOK := probeMediaCDNPoolWith(poolAddrs, func(ip string) NetworkTestResult {
		if ip == "17.253.85.134" {
			return NetworkTestResult{Succeeded: true, LatencyMS: 65, Detail: ip + " (hkhkg1)"}
		}
		return NetworkTestResult{Succeeded: true, LatencyMS: 28, Detail: ip + " (cn7444)"}
	})
	if !allOK.Succeeded || allOK.LatencyMS != 28 || !strings.Contains(allOK.Detail, "2/2 ok") || !strings.Contains(allOK.Detail, "(28ms, cn7444)") {
		t.Fatalf("all-ok pool probe = %+v, want Succeeded=true best=28ms with 2/2 ok and (28ms, cn7444)", allOK)
	}

	partial := probeMediaCDNPoolWith(poolAddrs, func(ip string) NetworkTestResult {
		if ip == "17.253.85.134" {
			return NetworkTestResult{Succeeded: true, LatencyMS: 42, Detail: ip + " (hkhkg1)"}
		}
		return NetworkTestResult{Succeeded: false, LatencyMS: 500, Error: "connection refused"}
	})
	if partial.Succeeded || partial.LatencyMS != 42 || !strings.Contains(partial.Detail, "1/2 ok") || !strings.Contains(partial.Error, "17.253.85.138") {
		t.Fatalf("partial pool probe = %+v, want Succeeded=false with 1/2 ok and 17.253.85.138 error", partial)
	}

	// 4. Via PoP extraction covers Apple, ISP cache, 3rd-party origin, and Alibaba CDN formats.
	for _, tc := range []struct {
		via  string
		want string
	}{
		{"http/1.1 hkhkg1-edge-fx-014.ts.apple.com (acdn/29.17865)", "hkhkg1"},
		{"http/1.1 hkbn-hkhkg1a-fe-002.ec.edge.apple (acdn/302)", "hkbn-hkhkg1a"},
		{"http/1.1 jptyo12-3p-pfe-012.ts.apple.com (acdn/29.17865)", "jptyo12-3p-pfe"},
		{"ens-cache14.cn7444[,403666]", "cn7444"},
		{"", ""},
	} {
		if got := extractMediaEdgePoP(tc.via); got != tc.want {
			t.Errorf("extractMediaEdgePoP(%q) = %q, want %q", tc.via, got, tc.want)
		}
	}
}

func TestNetworkProbeRemoteWrapperPrefersNewEmbeddedTokenOverSavedToken(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Wrapper.Address = "https://old.wrapper.example.com"
	cfg.Wrapper.Token = "old-saved-token"
	var probed config.WrapperConfig
	srv := newServer(t, Deps{Config: config.NewStore(cfg)})
	srv.probeRemoteWrapper = func(_ context.Context, w config.WrapperConfig) NetworkTestResult {
		probed = w
		return NetworkTestResult{Succeeded: true, LatencyMS: 12}
	}

	// Client sends a newly pasted URL with embedded token while token box still holds the old saved token.
	rec := requestJSON(t, srv.Routes(), http.MethodPost, "/api/v1/config/test-network",
		`{"target":"remote_wrapper","value":"https://new-url-token@new.wrapper.example.com","token":"old-saved-token"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe status = %d %s", rec.Code, rec.Body.String())
	}
	if probed.Address != "https://new.wrapper.example.com" || probed.Token != "new-url-token" {
		t.Fatalf("probed = (%q, %q), want (https://new.wrapper.example.com, new-url-token)", probed.Address, probed.Token)
	}

	// Explicit unsaved token in token box overrides the URL's embedded token.
	rec2 := requestJSON(t, srv.Routes(), http.MethodPost, "/api/v1/config/test-network",
		`{"target":"remote_wrapper","value":"https://new-url-token@new.wrapper.example.com","token":"typed-override-token"}`)
	if rec2.Code != http.StatusOK {
		t.Fatalf("probe explicit status = %d %s", rec2.Code, rec2.Body.String())
	}
	if probed.Address != "https://new.wrapper.example.com" || probed.Token != "typed-override-token" {
		t.Fatalf("probed explicit = (%q, %q), want (https://new.wrapper.example.com, typed-override-token)", probed.Address, probed.Token)
	}

	// When wrapper.token is locked by an override, probing an embedded-userinfo URL keeps the locked token.
	deps := fillDeps(t, Deps{})
	envEntries, _, err := config.LoadEnv([]string{"AMDL_WRAPPER_TOKEN=locked-env-token"})
	if err != nil {
		t.Fatal(err)
	}
	live, err := config.ApplyOverrideEntries(config.Default(), envEntries)
	if err != nil {
		t.Fatal(err)
	}
	deps.Config = config.NewLayeredStore(live, config.LayeredStoreOptions{
		Backend:      deps.Store,
		DBBaseline:   config.Default(),
		EnvOverrides: envEntries,
	})
	lockedSrv := newServer(t, deps)
	var lockedProbed config.WrapperConfig
	lockedSrv.probeRemoteWrapper = func(_ context.Context, w config.WrapperConfig) NetworkTestResult {
		lockedProbed = w
		return NetworkTestResult{Succeeded: true, LatencyMS: 9}
	}
	rec3 := requestJSON(t, lockedSrv.Routes(), http.MethodPost, "/api/v1/config/test-network",
		`{"target":"remote_wrapper","value":"https://embedded-ignored@new.wrapper.example.com","token":"locked-env-token"}`)
	if rec3.Code != http.StatusOK {
		t.Fatalf("probe locked status = %d %s", rec3.Code, rec3.Body.String())
	}
	if lockedProbed.Address != "https://new.wrapper.example.com" || lockedProbed.Token != "locked-env-token" {
		t.Fatalf("probed locked = (%q, %q), want (https://new.wrapper.example.com, locked-env-token)", lockedProbed.Address, lockedProbed.Token)
	}
}

func TestDefaultProbeRemoteWrapperSurfacesCapabilitiesAndWording(t *testing.T) {
	t.Parallel()

	fullSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"msg":  "SUCCESS",
			"data": map[string]any{
				"ready":   true,
				"regions": []string{"jp", "us"},
				"capabilities": map[string]any{
					"key":             true,
					"keyFormats":      []string{"aes128cbc"},
					"webPlayback":     true,
					"license":         true,
					"licenseDrmTypes": []string{"wv", "pr"},
					"mvFairPlayKey":   true,
					"classic":         true,
				},
				"limits": map[string]any{
					"maxConcurrency":       8,
					"maxRequestsPerSecond": 10,
					"tier":                 "user",
				},
			},
		})
	}))
	defer fullSrv.Close()

	res := defaultProbeRemoteWrapper(context.Background(), config.WrapperConfig{Enabled: true, Address: fullSrv.URL})
	if !res.Succeeded {
		t.Fatalf("full probe = %+v, want Succeeded=true", res)
	}
	for _, want := range []string{"aes128cbc", "webPlayback", "mvFairPlay", "license(wv,pr)", "classic", "8 concurrent", "10 req/s", "user"} {
		if !strings.Contains(res.Detail, want) {
			t.Fatalf("probe detail %q missing %q", res.Detail, want)
		}
	}

	unreadySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"msg":  "SUCCESS",
			"data": map[string]any{"ready": false, "regions": []string{"jp"}},
		})
	}))
	defer unreadySrv.Close()

	unready := defaultProbeRemoteWrapper(context.Background(), config.WrapperConfig{Enabled: true, Address: unreadySrv.URL})
	if unready.Succeeded || !strings.Contains(unready.Error, "remote decryption backend") || strings.Contains(strings.ToLower(unready.Error), "wrapper") {
		t.Fatalf("unready probe = %+v, want remote decryption backend wording", unready)
	}
}
