package media

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

// EdgeTransport HTTP/1.1 negotiation, bad-IP deprioritization, TTL expiry, and
// hedge-dial IP ordering are tested in amcore-hiro-go/cdnhttp. These tests
// verify amdl's mediaTransport config adapter (download.media_cdn_ip pinning,
// host scoping, hot-reload, fail-closed invalid IP) and downloadText EOF retry.

func newDualProtoTLSServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func newHTTP1TestTransport() *http.Transport {
	return &http.Transport{
		ForceAttemptHTTP2: false,
		TLSNextProto:      map[string]func(string, *tls.Conn) http.RoundTripper{},
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
			NextProtos:         []string{"http/1.1"},
		},
	}
}

func newHostnameTLSServer(t *testing.T, dnsName string, handler http.Handler) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{dnsName},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		NextProtos:   []string{"http/1.1"},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pool
}

func TestMediaTransportCDNIPOverridePreservesSNIAndHost(t *testing.T) {
	t.Parallel()
	var gotHost, gotSNI string
	srv, pool := newHostnameTLSServer(t, "aod.itunes.apple.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		if r.TLS != nil {
			gotSNI = r.TLS.ServerName
		}
		_, _ = w.Write([]byte("pinned-media"))
	}))

	const pinnedIP = "17.253.85.134"
	var dialed []string
	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		if addr != pinnedIP+":443" {
			return nil, errors.New("expected pinned dial addr, got " + addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		t.Error("DNS lookup must not run when download.media_cdn_ip pins the host")
		return nil, errors.New("unexpected lookup")
	}

	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs: pool, // Real certificate verification against aod.itunes.apple.com!
		},
	}
	mt := newMediaTransportWithOptions(cdnhttp.EdgeTransportOptions{
		BaseTransport: tr,
		DialContext:   baseDial,
		LookupIPAddr:  lookup,
	}, func() string { return pinnedIP })
	client := &http.Client{Transport: mt}

	resp, err := client.Get("https://aod.itunes.apple.com/itunes-assets/test.m4a")
	if err != nil {
		t.Fatalf("GET via pinned CDN IP failed: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "pinned-media" {
		t.Fatalf("body = %q, err = %v", body, err)
	}
	if gotHost != "aod.itunes.apple.com" || gotSNI != "aod.itunes.apple.com" {
		t.Fatalf("Host=%q SNI=%q, want both aod.itunes.apple.com", gotHost, gotSNI)
	}
	if len(dialed) != 1 || dialed[0] != pinnedIP+":443" {
		t.Fatalf("dialed = %v, want [%s:443]", dialed, pinnedIP)
	}
}

func TestMediaTransportCDNIPScopesToAppleMediaHostsAndHotReloads(t *testing.T) {
	t.Parallel()
	var cdnIP atomic.Value
	cdnIP.Store("17.253.85.134")

	edgeA := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("edge-a"))
	}))
	edgeB := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("edge-b"))
	}))
	dnsEdge := newDualProtoTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("dns-edge"))
	}))

	baseDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch addr {
		case "17.253.85.134:443":
			return (&net.Dialer{}).DialContext(ctx, network, edgeA.Listener.Addr().String())
		case "[2403:300:a0a:f000::136]:443":
			return (&net.Dialer{}).DialContext(ctx, network, edgeB.Listener.Addr().String())
		case "aod.itunes.apple.com:443", "other.example.test:443":
			return (&net.Dialer{}).DialContext(ctx, network, dnsEdge.Listener.Addr().String())
		default:
			return nil, errors.New("unexpected addr " + addr)
		}
	}

	mt := newMediaTransportWithOptions(cdnhttp.EdgeTransportOptions{
		BaseTransport: newHTTP1TestTransport(),
		DialContext:   baseDial,
	}, func() string {
		return cdnIP.Load().(string)
	})
	client := &http.Client{Transport: mt}

	readBody := func(rawURL string) string {
		t.Helper()
		resp, err := client.Get(rawURL)
		if err != nil {
			t.Fatalf("GET %s: %v", rawURL, err)
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read %s: %v", rawURL, err)
		}
		return string(b)
	}

	// 1. Pinned IPv4 serves Apple media CDN hosts while unrelated hosts stay on DNS.
	if got := readBody("https://aod.itunes.apple.com/a"); got != "edge-a" {
		t.Fatalf("initial body = %q, want edge-a", got)
	}
	if got := readBody("https://other.example.test/a"); got != "dns-edge" {
		t.Fatalf("non-Apple host body = %q, want dns-edge", got)
	}

	// All documented Apple media CDN hosts match (case-insensitive, trailing dot).
	for _, host := range []string{
		"aod.itunes.apple.com", "AOD-SSL.itunes.apple.com.", "audio.itunes.apple.com",
		"audio-ssl.itunes.apple.com", "mvod.itunes.apple.com",
	} {
		if !isAppleMediaCDNHost(host) {
			t.Errorf("isAppleMediaCDNHost(%q) = false, want true", host)
		}
	}
	for _, host := range []string{"amp-api.music.apple.com", "music.apple.com", "proxy.local", "aod.itunes.apple.com.evil.test"} {
		if isAppleMediaCDNHost(host) {
			t.Errorf("isAppleMediaCDNHost(%q) = true, want false", host)
		}
	}

	// 2. Runtime hot-reload to an IPv6 edge evicts idle keep-alive sockets and switches immediately.
	cdnIP.Store("2403:300:a0a:f000::136")
	if got := readBody("https://aod.itunes.apple.com/b"); got != "edge-b" {
		t.Fatalf("after IPv6 hot-reload body = %q, want edge-b", got)
	}

	// 3. Clearing media_cdn_ip reverts to default DNS.
	cdnIP.Store("")
	if got := readBody("https://aod.itunes.apple.com/c"); got != "dns-edge" {
		t.Fatalf("after clearing CDN IP body = %q, want dns-edge", got)
	}

	// 4. An invalid IP fails closed instead of silently falling back to DNS.
	cdnIP.Store("not-an-ip")
	if _, err := client.Get("https://aod.itunes.apple.com/d"); err == nil || !strings.Contains(err.Error(), "download.media_cdn_ip") {
		t.Fatalf("invalid media_cdn_ip error = %v, want fail-closed download.media_cdn_ip error", err)
	}
}

func TestDownloadTextRetriesTransientEOFOnce(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				return nil, io.EOF
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("#EXTM3U\n")),
			}, nil
		}),
	}
	got, err := downloadText(context.Background(), client, "https://aod.itunes.apple.com/test.m3u8")
	if err != nil || got != "#EXTM3U\n" || attempts.Load() != 2 {
		t.Fatalf("downloadText EOF retry = (%q, %v, attempts=%d), want (#EXTM3U\\n, nil, 2)", got, err, attempts.Load())
	}
}
