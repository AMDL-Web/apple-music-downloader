package applemusic

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/account"
)

func TestCatalogTransportRoutesThroughHTTPProxyAndHotSwaps(t *testing.T) {
	t.Parallel()

	var directHits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("origin"))
	}))
	defer origin.Close()

	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("via-proxy"))
	}))
	defer proxy.Close()

	var currentProxy atomic.Value
	currentProxy.Store("")
	client := newCatalogHTTPClient(4, func() string { return currentProxy.Load().(string) })

	getBody := func(t *testing.T) string {
		t.Helper()
		resp, err := client.Get(origin.URL + "/v1/catalog/us/songs/1")
		if err != nil {
			t.Fatalf("GET failed: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		return string(body)
	}

	// 1. Empty proxy goes direct.
	if got := getBody(t); got != "origin" || directHits.Load() != 1 || proxyHits.Load() != 0 {
		t.Fatalf("direct step: body=%q direct=%d proxy=%d", got, directHits.Load(), proxyHits.Load())
	}

	// 2. Enabling HTTP proxy at runtime evicts idle direct sockets and routes through the proxy.
	currentProxy.Store(proxy.URL)
	if got := getBody(t); got != "via-proxy" || proxyHits.Load() != 1 {
		t.Fatalf("proxied step: body=%q direct=%d proxy=%d", got, directHits.Load(), proxyHits.Load())
	}

	// 3. Clearing catalog.proxy returns to direct immediately.
	currentProxy.Store("")
	if got := getBody(t); got != "origin" || directHits.Load() != 2 || proxyHits.Load() != 1 {
		t.Fatalf("reverted step: body=%q direct=%d proxy=%d", got, directHits.Load(), proxyHits.Load())
	}
}

// TestCatalogTransportRoutesThroughSOCKS5Proxy exercises the primary
// Cloudflare WARP deployment shape (socks5://127.0.0.1:<port>) end to end
// against a minimal RFC 1928 SOCKS5 listener.
func TestCatalogTransportRoutesThroughSOCKS5Proxy(t *testing.T) {
	t.Parallel()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("through-socks5"))
	}))
	defer origin.Close()

	var socksConnects atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveMinimalSOCKS5(conn, &socksConnects)
		}
	}()

	proxyAddr := "socks5://" + ln.Addr().String()
	client := newCatalogHTTPClient(4, func() string { return proxyAddr })

	resp, err := client.Get(origin.URL + "/v1/catalog/us/albums/1")
	if err != nil {
		t.Fatalf("SOCKS5 GET failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "through-socks5" || socksConnects.Load() != 1 {
		t.Fatalf("body=%q socksConnects=%d, want through-socks5 and 1", body, socksConnects.Load())
	}
}

func serveMinimalSOCKS5(clientConn net.Conn, connects *atomic.Int32) {
	defer clientConn.Close()
	// Greeting: VER, NMETHODS, METHODS...
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(clientConn, hdr); err != nil || hdr[0] != 5 {
		return
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(clientConn, methods); err != nil {
		return
	}
	// No auth required.
	if _, err := clientConn.Write([]byte{5, 0}); err != nil {
		return
	}
	// Request: VER, CMD(1=CONNECT), RSV, ATYP
	req := make([]byte, 4)
	if _, err := io.ReadFull(clientConn, req); err != nil || req[0] != 5 || req[1] != 1 {
		return
	}
	var host string
	switch req[3] {
	case 1: // IPv4
		addr := make([]byte, 4)
		if _, err := io.ReadFull(clientConn, addr); err != nil {
			return
		}
		host = net.IP(addr).String()
	case 3: // Domain
		lb := make([]byte, 1)
		if _, err := io.ReadFull(clientConn, lb); err != nil {
			return
		}
		name := make([]byte, int(lb[0]))
		if _, err := io.ReadFull(clientConn, name); err != nil {
			return
		}
		host = string(name)
	case 4: // IPv6
		addr := make([]byte, 16)
		if _, err := io.ReadFull(clientConn, addr); err != nil {
			return
		}
		host = net.IP(addr).String()
	default:
		return
	}
	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(clientConn, portBuf); err != nil {
		return
	}
	port := strconv.Itoa(int(binary.BigEndian.Uint16(portBuf)))
	target, err := net.Dial("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return
	}
	defer target.Close()
	connects.Add(1)
	// Reply: succeeded, bound 0.0.0.0:0.
	if _, err := clientConn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(target, clientConn)
	}()
	_, _ = io.Copy(clientConn, target)
}

func TestCatalogTransportInvalidProxyFailsClosedWithoutLeakingCredentials(t *testing.T) {
	t.Parallel()

	var originHits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer origin.Close()

	client := newCatalogHTTPClient(2, func() string { return "ftp://alice:top-secret-pw@127.0.0.1:1080" })
	_, err := client.Get(origin.URL)
	if err == nil || !strings.Contains(err.Error(), "catalog.proxy") {
		t.Fatalf("GET with invalid proxy error = %v, want fail-closed catalog.proxy error", err)
	}
	if strings.Contains(err.Error(), "top-secret-pw") {
		t.Fatalf("error leaked proxy password: %v", err)
	}
	if originHits.Load() != 0 {
		t.Fatalf("origin was contacted %d times despite invalid catalog.proxy", originHits.Load())
	}
}

func TestSanitizeProxyErrorRedactsPasswordAndPreservesChain(t *testing.T) {
	t.Parallel()

	proxyURL, err := url.Parse("socks5://alice:s3cr3t!@127.0.0.1:1080")
	if err != nil {
		t.Fatal(err)
	}
	sentinel := context.DeadlineExceeded
	leaking := errors.Join(errors.New("dial socks5://alice:s3cr3t!@127.0.0.1:1080 failed"), sentinel)
	got := sanitizeProxyError(leaking, proxyURL)
	if strings.Contains(got.Error(), "s3cr3t!") {
		t.Fatalf("sanitizeProxyError left password in error: %v", got)
	}
	if !strings.Contains(got.Error(), "...") {
		t.Fatalf("sanitizeProxyError did not redact password: %v", got)
	}
	if !errors.Is(got, sentinel) {
		t.Fatalf("sanitizeProxyError broke errors.Is chain: %v", got)
	}
}

func TestNewProxyHTTPClientScopesAppleRootCAsToGSAHosts(t *testing.T) {
	t.Parallel()

	proxyAddr := "http://127.0.0.1:18080"
	client := NewProxyHTTPClient(4, func() string { return proxyAddr })
	ct, ok := client.Transport.(*catalogTransport)
	if !ok || ct.transport == nil || ct.transport.TLSClientConfig == nil {
		t.Fatalf("expected *catalogTransport with configured TLSClientConfig")
	}
	if ct.transport.TLSClientConfig.RootCAs != nil {
		t.Fatalf("default transport should use system roots only, got non-nil RootCAs")
	}
	if ct.gsaTransport == nil || ct.gsaTransport.TLSClientConfig == nil {
		t.Fatalf("expected dedicated gsaTransport with TLSClientConfig")
	}
	if ct.gsaTransport.TLSClientConfig.RootCAs != account.SystemAndAppleRootCAs() {
		t.Fatalf("gsaTransport RootCAs does not include embedded Apple Root CAs")
	}

	// Verify host scoping: only Apple GSA hosts route to gsaTransport.
	for _, raw := range []string{
		"https://gsa.apple.com/grandslam/GsService2/lookup",
		"https://GSA.APPLE.COM./grandslam/MidService/startMachineProvisioning",
		"https://gsas.apple.com/grandslam",
		"https://p01.gsa.apple.com/grandslam",
	} {
		req, _ := http.NewRequest(http.MethodGet, raw, nil)
		if got := ct.transportForRequest(req); got != ct.gsaTransport {
			t.Errorf("transportForRequest(%q) did not select gsaTransport", raw)
		}
	}
	for _, raw := range []string{
		"https://auth.itunes.apple.com/auth/v1/native",
		"https://init.itunes.apple.com/bag.xml?ix=6",
		"https://amp-api.music.apple.com/v1/catalog/us/songs/1",
		"https://gsa.apple.com.evil.com/",
		"https://example.com/",
	} {
		req, _ := http.NewRequest(http.MethodGet, raw, nil)
		if got := ct.transportForRequest(req); got != ct.transport {
			t.Errorf("transportForRequest(%q) unexpectedly used gsaTransport", raw)
		}
	}

	// Verify gsaTransport shares dynamic catalog.proxy resolution.
	parsedProxy, err := url.Parse(proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	gsaReq, _ := http.NewRequest(http.MethodGet, "https://gsa.apple.com/grandslam/GsService2/lookup", nil)
	gsaReq = gsaReq.WithContext(context.WithValue(gsaReq.Context(), catalogProxyContextKey{}, parsedProxy))
	gotProxy, err := ct.gsaTransport.Proxy(gsaReq)
	if err != nil || gotProxy == nil || gotProxy.String() != proxyAddr {
		t.Fatalf("gsaTransport.Proxy = (%v, %v), want %s", gotProxy, err, proxyAddr)
	}

	// Verify catalog-only client never constructs a GSA transport.
	catClient := newCatalogHTTPClient(4, nil)
	catCT := catClient.Transport.(*catalogTransport)
	if catCT.gsaTransport != nil {
		t.Fatalf("newCatalogHTTPClient should not configure gsaTransport")
	}
	if catCT.transport.TLSClientConfig != nil && catCT.transport.TLSClientConfig.RootCAs != nil {
		t.Fatalf("newCatalogHTTPClient should use system roots only")
	}
}
