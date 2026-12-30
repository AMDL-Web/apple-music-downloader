package appleurl

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestSuffixPoliciesAndLoopbackHostValidation(t *testing.T) {
	t.Parallel()

	mediaPol := Policy{AllowedSuffixes: MediaHostSuffixes, RequireAppleHost: true}
	drmPol := Policy{AllowedSuffixes: DRMHostSuffixes, RequireAppleHost: true}

	// Media policy accepts the 6 strict media CDN suffixes and rejects iCloud/Shazam.
	for _, host := range []string{
		"aod.itunes.apple.com",
		"edge.cdn-apple.com",
		"is1-ssl.mzstatic.com",
		"audio.aaplimg.com",
		"mvod.akamaized.net",
		"edge.akadns.net",
	} {
		if !mediaPol.IsAllowedHost(host) || !drmPol.IsAllowedHost(host) {
			t.Errorf("host %q should be allowed by both media and DRM policies", host)
		}
	}
	for _, host := range []string{"setup.icloud.com", "amp.shazam.com"} {
		if mediaPol.IsAllowedHost(host) {
			t.Errorf("media policy allowed DRM-only host %q", host)
		}
		if !drmPol.IsAllowedHost(host) {
			t.Errorf("DRM policy rejected host %q", host)
		}
	}
	for _, host := range []string{
		"apple.com", // bare apex without subdomain
		"evilapple.com",
		"evil.example",
		"127.0.0.1",
		"::1",
		"10.0.0.1",
		"a.0x7f",
		"-bad.apple.com",
	} {
		if mediaPol.IsAllowedHost(host) || drmPol.IsAllowedHost(host) {
			t.Errorf("disallowed host %q was accepted", host)
		}
	}

	// IsExplicitLoopbackHost accepts only localhost, 127.0.0.1, ::1 and rejects ::ffff:127.0.0.1 and 127.0.0.2.
	for _, okHost := range []string{"localhost", "LOCALHOST", "127.0.0.1", "::1"} {
		if !IsExplicitLoopbackHost(okHost) {
			t.Errorf("IsExplicitLoopbackHost(%q) = false, want true", okHost)
		}
	}
	for _, badHost := range []string{
		"127.0.0.2",
		"::ffff:127.0.0.1",
		"::ffff:7f00:1",
		"fe80::1%lo0",
		"::1%lo0",
		"0.0.0.0",
		"169.254.169.254",
		"localhost.localdomain",
		"aod.itunes.apple.com",
	} {
		if IsExplicitLoopbackHost(badHost) {
			t.Errorf("IsExplicitLoopbackHost(%q) = true, want false", badHost)
		}
	}
}

func TestPolicySentinelWrappingAndNonRetryable(t *testing.T) {
	t.Parallel()
	customSentinel := errors.New("custom: unsafe URL")
	p := Policy{
		AllowedSuffixes:  MediaHostSuffixes,
		ErrUnsafe:        customSentinel,
		RequireAppleHost: true,
	}

	_, err := p.ValidateURL("http://[::ffff:127.0.0.1]/secret", true)
	if !errors.Is(err, customSentinel) || !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("ValidateURL err = %v, want both customSentinel and ErrUnsafeURL", err)
	}
	var nr interface{ NonRetryable() bool }
	if !errors.As(err, &nr) || !nr.NonRetryable() {
		t.Fatalf("ValidateURL err = %v, want NonRetryable() == true", err)
	}
}

func TestCheckRedirectAndHeaderStripping(t *testing.T) {
	t.Parallel()
	p := Policy{
		AllowedSuffixes:   MediaHostSuffixes,
		MaxRedirects:      3,
		ErrUnsafe:         ErrUnsafeURL,
		RequireAppleHost:  true,
		AllowLoopbackFunc: AllowsLoopback,
	}
	makeReq := func(ctx context.Context, raw string) *http.Request {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			t.Fatalf("NewRequest(%q): %v", raw, err)
		}
		return req
	}

	// Cross-host Apple CDN redirect succeeds and strips all 6 sensitive headers.
	next := makeReq(t.Context(), "https://edge.cdn-apple.com/track.m4a")
	for _, h := range sensitiveRedirectHeaders {
		next.Header.Set(h, "secret")
	}
	next.Header.Set("Range", "bytes=0-10")
	if err := p.CheckRedirect(next, []*http.Request{makeReq(t.Context(), "https://aod.itunes.apple.com/track.m4a")}); err != nil {
		t.Fatalf("Apple CDN cross-host redirect failed: %v", err)
	}
	for _, h := range sensitiveRedirectHeaders {
		if next.Header.Get(h) != "" {
			t.Errorf("header %s leaked across cross-host redirect", h)
		}
	}
	if next.Header.Get("Range") != "bytes=0-10" {
		t.Errorf("Range header unexpectedly stripped: %q", next.Header.Get("Range"))
	}

	// Same-host loopback redirect is allowed under WithAllowLoopback, but cross-host pivot from loopback is blocked.
	loopCtx := WithAllowLoopback(t.Context())
	if err := p.CheckRedirect(
		makeReq(loopCtx, "http://127.0.0.1:8080/b.m3u8"),
		[]*http.Request{makeReq(loopCtx, "http://127.0.0.1:8080/a.m3u8")},
	); err != nil {
		t.Fatalf("same-origin loopback redirect failed: %v", err)
	}
	if err := p.CheckRedirect(
		makeReq(loopCtx, "http://127.0.0.1:9090/other"),
		[]*http.Request{makeReq(loopCtx, "http://127.0.0.1:8080/a.m3u8")},
	); !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("cross-port loopback redirect err = %v, want ErrUnsafeURL", err)
	}

	// Downgrade, non-Apple host, non-standard port cross-host, and hop limit are blocked.
	for _, tc := range []struct {
		name string
		prev string
		next string
		hops int
	}{
		{"downgrade", "https://aod.itunes.apple.com/a", "http://aod.itunes.apple.com/a", 1},
		{"non_apple", "https://aod.itunes.apple.com/a", "https://evil.example/b", 1},
		{"non_standard_port", "https://aod.itunes.apple.com/a", "https://edge.cdn-apple.com:8443/b", 1},
		{"too_many_hops", "https://aod.itunes.apple.com/a", "https://aod.itunes.apple.com/b", 3},
	} {
		via := make([]*http.Request, tc.hops)
		for i := range via {
			via[i] = makeReq(t.Context(), tc.prev)
		}
		if err := p.CheckRedirect(makeReq(t.Context(), tc.next), via); !errors.Is(err, ErrUnsafeURL) {
			t.Errorf("%s: err = %v, want ErrUnsafeURL", tc.name, err)
		}
	}
}

func TestNewGuardedProxyHTTPClientAllowsFakeIPDialAndEnforcesHostPolicy(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("ok:" + r.Host))
	}))
	defer backend.Close()

	baseDialer := &net.Dialer{Timeout: 2 * time.Second}
	baseTr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return baseDialer.DialContext(ctx, network, backend.Listener.Addr().String())
		},
	}
	hc := NewGuardedProxyHTTPClient(2, func() string { return "" }, baseTr)
	if !IsGuardedClient(hc) {
		t.Fatal("IsGuardedClient(NewGuardedProxyHTTPClient) = false, want true")
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://setup.icloud.com/time", nil)
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatalf("Apple host dial via Fake-IP failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "ok:setup.icloud.com" {
		t.Fatalf("body = %q, want ok:setup.icloud.com", body)
	}

	// Disallowed hosts never dial.
	for _, bad := range []string{
		"https://evil.example/a",
		"http://127.0.0.1:18080/a",
		"http://[::ffff:127.0.0.1]/a",
		"http://169.254.169.254/latest/meta-data/",
	} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, bad, nil)
		if err != nil {
			continue
		}
		if resp, err := hc.Do(r); !errors.Is(err, ErrUnsafeURL) {
			if resp != nil {
				_ = resp.Body.Close()
			}
			t.Errorf("hc.Do(%q) err = %v, want ErrUnsafeURL", bad, err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("backend hits = %d, want 1", hits.Load())
	}
}
