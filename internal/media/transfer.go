package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"amdl/internal/browsernet"
	"amdl/internal/config"
	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const (
	// HLS playlists are text metadata, never media payloads. This is generous
	// for even very large variant/segment lists while bounding a bad upstream.
	maxPlaylistBytes int64 = 16 << 20
	// AAC-LC holds the encrypted track in memory before MP4 processing.
	// Bound both advertised and streamed sizes so a forged
	// Content-Length or endless response cannot exhaust the process. 512 MiB
	// still covers multi-hour AAC.
	maxInMemoryMediaBytes int64 = cdnhttp.DefaultMaxMemoryDownloadBytes

	// playlistRequestTimeout bounds one playlist or manifest request, body
	// included. Playlists are small, so a request still running after this is
	// stuck rather than slow.
	playlistRequestTimeout = 30 * time.Second
	// mediaStallTimeout ends an encrypted media transfer when no body byte has
	// arrived for this long. Media transfers have no whole-request deadline: a
	// 24-bit/192 kHz track is several hundred MB, and a slow but steady link must
	// be allowed to finish it. Waiting for the response itself is bounded by the
	// transport timeouts in newHTTPClient.
	mediaStallTimeout = cdnhttp.DefaultStallTimeout

	transportDialTimeout           = 30 * time.Second
	transportTLSHandshakeTimeout   = 15 * time.Second
	transportResponseHeaderTimeout = 30 * time.Second

	// transferBufferBytes sizes the body read chunk and checkpoint write buffer
	// so high-throughput media transfers avoid per-32 KiB syscall churn.
	transferBufferBytes = 256 << 10
	// maxDrainResponseBytes caps how much of an unread non-2xx response body is
	// drained before closing so HTTP/1.1 keep-alive connections can be reused
	// without spending unbounded time on a large error body.
	maxDrainResponseBytes int64 = 64 << 10

	// checkpointSyncBytes is how many bytes a checkpoint download appends between
	// fsyncs.
	checkpointSyncBytes int64 = cdnhttp.DefaultCheckpointSyncBytes
)

// playlistCooldownError preserves a Retry-After hint from a non-429/non-5xx
// CDN manifest response (such as a stale signed URL returning 403 with
// Retry-After) without misclassifying it as an AMP API user-token rejection or
// a non-retryable client error.
type playlistCooldownError struct {
	statusCode int
	retryAfter time.Duration
}

func (e playlistCooldownError) Error() string {
	return fmt.Sprintf("download playlist failed: %d %s", e.statusCode, http.StatusText(e.statusCode))
}

func (e playlistCooldownError) RetryDelay() time.Duration { return e.retryAfter }

// errTransferStalled is the cause of a media request cancelled because its
// body stopped arriving for longer than the stall timeout.
var errTransferStalled = cdnhttp.ErrTransferStalled

// ErrUnsafeMediaURL reports that a manifest, segment, asset, or redirect URL
// failed scheme, host, private-IP, or redirect safety validation.
var ErrUnsafeMediaURL = errors.New("media: unsafe media URL")

const (
	maxMediaRedirects         = 5
	mediaHappyEyeballsDelay   = 300 * time.Millisecond
	mediaMinPerAddrDialBudget = 2 * time.Second
)

type unsafeMediaURLError struct {
	reason string
}

func (e unsafeMediaURLError) Error() string {
	return fmt.Sprintf("%s: %s", ErrUnsafeMediaURL, e.reason)
}

func (e unsafeMediaURLError) Unwrap() error      { return ErrUnsafeMediaURL }
func (e unsafeMediaURLError) NonRetryable() bool { return true }

type mediaSSRFGuardedTransport interface {
	SSRFGuarded() bool
}

var defaultGuardedMediaClient = sync.OnceValue(newHTTPClient)

func isPublicMediaIP(addr netip.Addr) bool {
	if !config.IsPublicGlobalIP(addr) {
		return false
	}
	u := addr.Unmap()
	if u.Is6() {
		b := u.As16()
		// Reject IPv6 transition/translation prefixes (Teredo 2001::/32,
		// 6to4 2002::/16, SIIT ::ffff:0:0:0/96, local NAT64 64:ff9b:1::/48).
		if b[0] == 0x20 && b[1] == 0x01 && b[2] == 0x00 && b[3] == 0x00 {
			return false
		}
		if b[0] == 0x20 && b[1] == 0x02 {
			return false
		}
		if b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 &&
			b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 &&
			b[8] == 0xff && b[9] == 0xff && b[10] == 0 && b[11] == 0 {
			return false
		}
		if b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && b[4] == 0 && b[5] == 1 {
			return false
		}
	}
	return true
}

func isValidPublicMediaHostname(host string) bool {
	if host == "" || len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	if host == "localhost" ||
		host == "metadata.goog" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".localdomain") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".home.arpa") ||
		strings.HasSuffix(host, ".metadata.goog") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	tld := labels[len(labels)-1]
	if strings.HasPrefix(tld, "0x") {
		return false
	}
	allDigits := true
	for i := 0; i < len(tld); i++ {
		if tld[i] < '0' || tld[i] > '9' {
			allDigits = false
			break
		}
	}
	return !allDigits
}

func isAppleMediaRedirectHost(host string) bool {
	h := canonicalHost(host)
	if !isValidPublicMediaHostname(h) {
		return false
	}
	for _, suffix := range []string{
		".apple.com",
		".cdn-apple.com",
		".mzstatic.com",
		".aaplimg.com",
		".akamaized.net",
		".akadns.net",
	} {
		if len(h) > len(suffix) && strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}

func validateMediaURLSyntax(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.ContainsFunc(trimmed, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return nil, unsafeMediaURLError{reason: "invalid URL syntax"}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, unsafeMediaURLError{reason: "malformed URL"}
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return nil, unsafeMediaURLError{reason: "scheme must be http or https with a host"}
	}
	if u.User != nil {
		return nil, unsafeMediaURLError{reason: "embedded credentials are not allowed"}
	}
	if strings.Contains(u.Host, `\`) || strings.HasSuffix(u.Host, ":") {
		return nil, unsafeMediaURLError{reason: "invalid host or port"}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, unsafeMediaURLError{reason: "invalid port"}
		}
	}
	return u, nil
}

func validatePublicMediaURL(rawURL string) (*url.URL, error) {
	u, err := validateMediaURLSyntax(rawURL)
	if err != nil {
		return nil, err
	}
	host := canonicalHost(u.Hostname())
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !isPublicMediaIP(ip) {
			return nil, unsafeMediaURLError{reason: fmt.Sprintf("non-public IP %s", ip.Unmap())}
		}
		return u, nil
	}
	if !isValidPublicMediaHostname(host) {
		return nil, unsafeMediaURLError{reason: fmt.Sprintf("disallowed host %q", host)}
	}
	return u, nil
}

func effectiveMediaPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func sameMediaOriginOrUpgrade(prev, next *url.URL) bool {
	if canonicalHost(prev.Hostname()) != canonicalHost(next.Hostname()) {
		return false
	}
	if effectiveMediaPort(prev) == effectiveMediaPort(next) {
		return true
	}
	return strings.EqualFold(prev.Scheme, "http") && effectiveMediaPort(prev) == "80" &&
		strings.EqualFold(next.Scheme, "https") && effectiveMediaPort(next) == "443"
}

func isStandardMediaPort(u *url.URL) bool {
	p := u.Port()
	return p == "" || p == "80" || p == "443"
}

func checkMediaRedirect(requirePublic, dialGuarded bool) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxMediaRedirects {
			return unsafeMediaURLError{reason: "too many redirects"}
		}
		if req == nil || req.URL == nil {
			return unsafeMediaURLError{reason: "missing redirect URL"}
		}
		if requirePublic {
			if _, err := validatePublicMediaURL(req.URL.String()); err != nil {
				return err
			}
			if !dialGuarded {
				if err := precheckDirectMediaDNS(req.Context(), req); err != nil {
					return err
				}
			}
		} else {
			if _, err := validateMediaURLSyntax(req.URL.String()); err != nil {
				return err
			}
		}
		if len(via) == 0 || via[len(via)-1] == nil || via[len(via)-1].URL == nil {
			return nil
		}
		prev := via[len(via)-1].URL
		if strings.EqualFold(prev.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
			return unsafeMediaURLError{reason: "HTTPS to HTTP redirect downgrade blocked"}
		}
		if !sameMediaOriginOrUpgrade(prev, req.URL) {
			if !isAppleMediaRedirectHost(prev.Hostname()) || !isAppleMediaRedirectHost(req.URL.Hostname()) || !isStandardMediaPort(req.URL) {
				return unsafeMediaURLError{reason: fmt.Sprintf("cross-host redirect from %s to %s blocked", prev.Host, req.URL.Host)}
			}
			if _, err := validatePublicMediaURL(req.URL.String()); err != nil {
				return err
			}
		}
		if canonicalHost(prev.Hostname()) != canonicalHost(req.URL.Hostname()) ||
			effectiveMediaPort(prev) != effectiveMediaPort(req.URL) ||
			!strings.EqualFold(prev.Scheme, req.URL.Scheme) {
			for _, h := range []string{
				"Authorization",
				"Cookie",
				"Proxy-Authorization",
				"Media-User-Token",
				"X-Apple-Music-User-Token",
				"Referer",
			} {
				req.Header.Del(h)
			}
		}
		return nil
	}
}

func isGuardedMediaClient(client *http.Client) (guarded bool, dialGuarded bool) {
	if client == nil || client == http.DefaultClient {
		return true, true
	}
	if client.Transport == nil {
		return false, false
	}
	if g, ok := client.Transport.(mediaSSRFGuardedTransport); ok && g.SSRFGuarded() {
		return true, true
	}
	switch client.Transport.(type) {
	case *mediaTransport:
		return true, true
	case *cdnhttp.EdgeTransport, *cdnhttp.ProxyTransport:
		return true, false
	default:
		return false, false
	}
}

func validateMediaURLForClient(rawURL string, client *http.Client) error {
	if requirePublic, _ := isGuardedMediaClient(client); requirePublic {
		_, err := validatePublicMediaURL(rawURL)
		return err
	}
	_, err := validateMediaURLSyntax(rawURL)
	return err
}

func guardMediaClient(client *http.Client) (*http.Client, bool, bool) {
	if client == nil || client == http.DefaultClient {
		return defaultGuardedMediaClient(), true, true
	}
	requirePublic, dialGuarded := isGuardedMediaClient(client)
	check := checkMediaRedirect(requirePublic, dialGuarded)
	orig := client.CheckRedirect
	cp := *client
	if orig == nil {
		cp.CheckRedirect = check
	} else {
		cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if err := check(req, via); err != nil {
				return err
			}
			return orig(req, via)
		}
	}
	return &cp, requirePublic, dialGuarded
}

func precheckDirectMediaDNS(ctx context.Context, req *http.Request) error {
	if req == nil || req.URL == nil {
		return nil
	}
	host := canonicalHost(req.URL.Hostname())
	if _, parseErr := netip.ParseAddr(host); parseErr == nil {
		return nil
	}
	proxyURL, perr := http.ProxyFromEnvironment(req)
	if perr != nil {
		return perr
	}
	if proxyURL != nil {
		return nil
	}
	ips, derr := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if derr != nil {
		return derr
	}
	if len(ips) == 0 {
		return fmt.Errorf("media: no IP addresses resolved for %q", host)
	}
	for _, ip := range ips {
		if !isPublicMediaIP(ip) {
			return unsafeMediaURLError{reason: fmt.Sprintf("host %q resolved to non-public IP %s", host, ip.Unmap())}
		}
	}
	return nil
}

func precheckMediaRequestURL(ctx context.Context, uri string, requirePublic, dialGuarded bool) (string, error) {
	var (
		parsed *url.URL
		err    error
	)
	if requirePublic {
		parsed, err = validatePublicMediaURL(uri)
	} else {
		parsed, err = validateMediaURLSyntax(uri)
	}
	if err != nil {
		return "", err
	}
	if requirePublic && !dialGuarded {
		if err := precheckDirectMediaDNS(ctx, &http.Request{URL: parsed}); err != nil {
			return "", err
		}
	}
	return parsed.String(), nil
}

func isConfiguredEnvProxyAddr(addr string) bool {
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(key))
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			continue
		}
		port := u.Port()
		if port == "" {
			switch strings.ToLower(u.Scheme) {
			case "https":
				port = "443"
			case "socks5", "socks5h":
				port = "1080"
			default:
				port = "80"
			}
		}
		if strings.EqualFold(net.JoinHostPort(u.Hostname(), port), addr) {
			return true
		}
	}
	return false
}

func guardedMediaDialContext(timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return newGuardedMediaDialContext(timeout, mediaHappyEyeballsDelay, nil, nil)
}

func newGuardedMediaDialContext(
	timeout time.Duration,
	fallbackDelay time.Duration,
	lookupFn func(ctx context.Context, host string) ([]netip.Addr, error),
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if timeout <= 0 {
		timeout = transportDialTimeout
	}
	if fallbackDelay <= 0 {
		fallbackDelay = mediaHappyEyeballsDelay
	}
	if lookupFn == nil {
		lookupFn = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if dialFn == nil {
		baseDialer := &net.Dialer{
			Timeout:   timeout,
			KeepAlive: 30 * time.Second,
		}
		dialFn = baseDialer.DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if isConfiguredEnvProxyAddr(addr) {
			return dialFn(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			if !isPublicMediaIP(ip) {
				return nil, unsafeMediaURLError{reason: fmt.Sprintf("non-public IP %s", ip.Unmap())}
			}
			dialCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			return dialFn(dialCtx, network, net.JoinHostPort(ip.Unmap().String(), port))
		}
		canon := canonicalHost(host)
		if !isValidPublicMediaHostname(canon) {
			return nil, unsafeMediaURLError{reason: fmt.Sprintf("disallowed host %q", canon)}
		}
		dialCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		ips, err := lookupFn(dialCtx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("media: no IP addresses resolved for %q", canon)
		}
		allowed := make([]netip.Addr, 0, len(ips))
		for _, ip := range ips {
			if !isPublicMediaIP(ip) {
				return nil, unsafeMediaURLError{reason: fmt.Sprintf("host %q resolved to non-public IP %s", canon, ip.Unmap())}
			}
			allowed = append(allowed, ip.Unmap())
		}
		return dialPublicMediaIPs(dialCtx, network, port, allowed, fallbackDelay, dialFn)
	}
}

func dialPublicMediaIPs(
	ctx context.Context,
	network, port string,
	addrs []netip.Addr,
	fallbackDelay time.Duration,
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) (net.Conn, error) {
	filtered := filterMediaIPsForNetwork(network, addrs)
	if len(filtered) == 0 {
		return nil, fmt.Errorf("media: no suitable IP addresses for network %q", network)
	}
	primaryIsV6 := filtered[0].Is6()
	var primaries, fallbacks []netip.Addr
	for _, ip := range filtered {
		if ip.Is6() == primaryIsV6 {
			primaries = append(primaries, ip)
		} else {
			fallbacks = append(fallbacks, ip)
		}
	}
	if len(fallbacks) == 0 || fallbackDelay <= 0 {
		return dialMediaSerial(ctx, network, port, primaries, dialFn)
	}

	raceCtx, raceCancel := context.WithCancel(ctx)
	defer raceCancel()
	returned := make(chan struct{})
	defer close(returned)

	type dialResult struct {
		conn    net.Conn
		err     error
		primary bool
	}
	results := make(chan dialResult)
	primaryFailed := make(chan struct{})

	startRacer := func(primary bool) {
		var list []netip.Addr
		if primary {
			list = primaries
		} else {
			list = fallbacks
		}
		conn, err := dialMediaSerial(raceCtx, network, port, list, dialFn)
		select {
		case results <- dialResult{conn: conn, err: err, primary: primary}:
		case <-returned:
			if conn != nil {
				_ = conn.Close()
			}
		}
	}

	go startRacer(true)
	go func() {
		timer := time.NewTimer(fallbackDelay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-primaryFailed:
		case <-raceCtx.Done():
			select {
			case results <- dialResult{err: raceCtx.Err(), primary: false}:
			case <-returned:
			}
			return
		}
		startRacer(false)
	}()

	var primaryErr, fallbackErr error
	for range 2 {
		res := <-results
		if res.err == nil {
			raceCancel()
			return res.conn, nil
		}
		if res.primary {
			primaryErr = res.err
			close(primaryFailed)
		} else {
			fallbackErr = res.err
		}
	}
	if primaryErr != nil {
		return nil, primaryErr
	}
	return nil, fallbackErr
}

func filterMediaIPsForNetwork(network string, addrs []netip.Addr) []netip.Addr {
	out := make([]netip.Addr, 0, len(addrs))
	for _, ip := range addrs {
		ip = ip.Unmap()
		switch network {
		case "tcp4":
			if !ip.Is4() {
				continue
			}
		case "tcp6":
			if !ip.Is6() {
				continue
			}
		}
		out = append(out, ip)
	}
	return out
}

func dialMediaSerial(
	ctx context.Context,
	network, port string,
	addrs []netip.Addr,
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) (net.Conn, error) {
	var lastErr error
	for i, ip := range addrs {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, err
		}
		attemptCtx := ctx
		var cancel context.CancelFunc
		if dl, ok := ctx.Deadline(); ok && len(addrs)-i > 1 {
			rem := time.Until(dl)
			if rem <= 0 {
				if lastErr != nil {
					return nil, lastErr
				}
				return nil, context.DeadlineExceeded
			}
			share := rem / time.Duration(len(addrs)-i)
			if share < mediaMinPerAddrDialBudget {
				share = min(rem, mediaMinPerAddrDialBudget)
			}
			attemptCtx, cancel = context.WithTimeout(ctx, share)
		}
		conn, err := dialFn(attemptCtx, network, net.JoinHostPort(ip.String(), port))
		if cancel != nil {
			cancel()
		}
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func lookupPublicMediaIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	canon := canonicalHost(host)
	if !isValidPublicMediaHostname(canon) {
		return nil, unsafeMediaURLError{reason: fmt.Sprintf("disallowed host %q", canon)}
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		ip, ok := netip.AddrFromSlice(a.IP)
		if !ok || !isPublicMediaIP(ip) {
			return nil, unsafeMediaURLError{reason: fmt.Sprintf("host %q resolved to non-public IP %s", canon, a.IP)}
		}
	}
	return addrs, nil
}

func newGuardedMediaTransport(maxParallel int, cdnIP func() string) *mediaTransport {
	if browsernet.MediaRoundTripper() != nil {
		return newMediaTransport(maxParallel, cdnIP)
	}
	if maxParallel <= 0 {
		maxParallel = 1
	}
	return newMediaTransportWithOptions(cdnhttp.EdgeTransportOptions{
		MaxParallel:           maxParallel,
		DialTimeout:           transportDialTimeout,
		TLSHandshakeTimeout:   transportTLSHandshakeTimeout,
		ResponseHeaderTimeout: transportResponseHeaderTimeout,
		BadIPTTL:              mediaBadIPTTL,
		DialContext:           guardedMediaDialContext(transportDialTimeout),
		LookupIPAddr:          lookupPublicMediaIPAddr,
	}, cdnIP)
}

// newHTTPClient returns the client for Apple's media CDN with default pool sizing.
func newHTTPClient() *http.Client {
	return newHTTPClientFor(16, nil)
}

// newHTTPClientFor returns the HTTP/1.1 keep-alive client for Apple's media
// CDN, sizing the idle connection pool for maxParallel concurrent downloads and
// deprioritizing edge IPs that drop or stall transfers (or pinning Apple's
// media CDN hostnames to cdnIP when configured). It has no
// Client.Timeout, which would also bound reading the body: connecting, the TLS
// handshake and waiting for response headers are bounded by the transport, a
// stalled body by mediaStallTimeout, and playlist requests by
// playlistRequestTimeout (see downloadText).
func newHTTPClientFor(maxParallel int, cdnIP func() string) *http.Client {
	return &http.Client{
		Transport:     newGuardedMediaTransport(maxParallel, cdnIP),
		CheckRedirect: checkMediaRedirect(true, true),
	}
}

func drainResponseBody(body io.Reader) {
	if body == nil {
		return
	}
	_, _ = io.CopyN(io.Discard, body, maxDrainResponseBytes)
}

// downloadText fetches a playlist or manifest. The whole request, body
// included, is bounded by playlistRequestTimeout on a copy of client, so the
// clock starts only once the request gate has admitted the request.
// Idempotent GETs that fail with a transient edge EOF (e.g. a peer closing a
// reused keep-alive connection) are retried once so mediaTransport can dial a
// fresh connection or rotate to another healthy edge IP.
func downloadText(ctx context.Context, client *http.Client, uri string, gates ...*limits.RequestGate) (string, error) {
	safeClient, requirePublic, dialGuarded := guardMediaClient(client)
	cleanURI, err := precheckMediaRequestURL(ctx, uri, requirePublic, dialGuarded)
	if err != nil {
		return "", err
	}
	bounded := *safeClient
	if bounded.Timeout <= 0 || bounded.Timeout > playlistRequestTimeout {
		bounded.Timeout = playlistRequestTimeout
	}
	for attempt := range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cleanURI, nil)
		if err != nil {
			return "", err
		}
		var resp *http.Response
		if len(gates) > 0 && gates[0] != nil {
			resp, err = gates[0].DoWith429Retry(ctx, &bounded, req, false, limits.DefaultRetryDelay)
		} else {
			resp, err = bounded.Do(req)
		}
		if err != nil {
			if attempt == 0 && ctx.Err() == nil && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
				continue
			}
			return "", err
		}
		if resp.StatusCode >= 300 {
			drainResponseBody(resp.Body)
			_ = resp.Body.Close()
			// Preserve the gate's cooldown across source selection and host
			// retries. Only 429 and 5xx carry AMP/CDN cooldown semantics on
			// ampapi.RequestError; a 401/403 CDN response (e.g. stale signed
			// URL) must never surface as UserTokenRejected or NonRetryable.
			if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.Header.Get("Retry-After") != "") {
				return "", ampapi.RequestError{StatusCode: resp.StatusCode, RetryAfter: limits.DefaultRetryDelay(resp.Header)}
			}
			if resp.Header.Get("Retry-After") != "" {
				return "", playlistCooldownError{statusCode: resp.StatusCode, retryAfter: limits.DefaultRetryDelay(resp.Header)}
			}
			return "", fmt.Errorf("download playlist failed: %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
		}
		raw, readErr := readAllLimited(resp.Body, maxPlaylistBytes)
		_ = resp.Body.Close()
		if readErr != nil {
			if attempt == 0 && ctx.Err() == nil && (errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF)) {
				continue
			}
			return "", readErr
		}
		return string(raw), nil
	}
	return "", io.ErrUnexpectedEOF
}

func readAllLimited(r io.Reader, limit int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("response exceeded limit of %d bytes", limit)
	}
	return raw, nil
}

// transferProgress is told how many bytes of a download are held and how many
// the response announced; total is 0 while the size is unknown.
type transferProgress func(done, total int64)

// downloadBytes fetches uri into memory in one request, without an internal
// reconnect. AAC-LC uses this path and leaves retry/backoff to its caller.
func downloadBytes(ctx context.Context, client *http.Client, uri string, onProgress transferProgress) ([]byte, error) {
	return downloadToMemory(ctx, client, uri, mediaStallTimeout, onProgress)
}

func downloadToMemory(ctx context.Context, client *http.Client, uri string, stall time.Duration, onProgress transferProgress) ([]byte, error) {
	safeClient, requirePublic, dialGuarded := guardMediaClient(client)
	cleanURI, err := precheckMediaRequestURL(ctx, uri, requirePublic, dialGuarded)
	if err != nil {
		return nil, err
	}
	stallOpt := stall
	if stallOpt <= 0 {
		stallOpt = -1
	}
	dl := cdnhttp.NewSegmentedDownloader(cdnhttp.SegmentedOptions{
		Client:       safeClient,
		PerTrack:     1,
		StallTimeout: stallOpt,
	})
	return dl.DownloadToMemory(ctx, cleanURI, maxInMemoryMediaBytes, cdnhttp.ProgressFunc(onProgress))
}

// downloadToFile streams uri into a stable checkpoint under dir, delegating
// resumable Range/If-Range transfer and adaptive segmentation to
// amcore-hiro-go/cdnhttp.SegmentedDownloader.
func downloadToFile(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, onProgress transferProgress) (string, error) {
	return downloadToCheckpointWithSegments(ctx, client, uri, dir, owner, resumeKey, mediaStallTimeout, defaultSegmentConfig(nil), onProgress)
}

func downloadToCheckpoint(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, onProgress transferProgress) (string, error) {
	return downloadToCheckpointWithSegments(ctx, client, uri, dir, owner, resumeKey, stall, defaultSegmentConfig(nil), onProgress)
}

// checkpointStreamHook is called by downloadToCheckpointWithOverlap once the
// response headers have been validated and the checkpoint file is open, before
// the first body byte is written. Returning a non-nil live session attaches
// live overlapped decryption to the checkpoint as bytes flush to disk.
type checkpointStreamHook func(stream *checkpointStream) *liveDecryptSession

func downloadToCheckpointWithSegments(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, segments *segmentConfig, onProgress transferProgress) (string, error) {
	path, _, err := downloadToCheckpointWithOverlap(ctx, client, uri, dir, owner, resumeKey, stall, segments, onProgress, nil)
	return path, err
}

func downloadToCheckpointWithOverlap(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, segments *segmentConfig, onProgress transferProgress, onStreamReady checkpointStreamHook) (string, *liveDecryptSession, error) {
	path, live, _, err := downloadToCheckpointWithStats(ctx, client, uri, dir, owner, resumeKey, stall, segments, onProgress, onStreamReady)
	return path, live, err
}

func downloadToCheckpointWithStats(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, segments *segmentConfig, onProgress transferProgress, onStreamReady checkpointStreamHook) (string, *liveDecryptSession, cdnhttp.DownloadResult, error) {
	safeClient, requirePublic, dialGuarded := guardMediaClient(client)
	cleanURI, err := precheckMediaRequestURL(ctx, uri, requirePublic, dialGuarded)
	if err != nil {
		return "", nil, cdnhttp.DownloadResult{}, err
	}
	path, metadataPath := resumableDownloadPaths(dir, owner, resumeKey)
	dl := cdnhttp.NewSegmentedDownloader(segments.toSegmentedOptions(safeClient, stall))

	var res cdnhttp.DownloadResult
	if segments != nil {
		if gate := segments.pool.controller(); gate != nil {
			gate.begin()
			defer func() {
				retries := res.ChunkRetries
				stalled := errors.Is(err, errTransferStalled)
				if ctx.Err() != nil {
					retries = 0
					stalled = false
				}
				gate.end(retries, stalled)
			}()
			onProgress = gate.progress(onProgress)
		}
	}

	var currentLive *liveDecryptSession
	dlOpts := cdnhttp.DownloadOptions{
		MetaPath:   metadataPath,
		OnProgress: cdnhttp.ProgressFunc(onProgress),
	}
	if onStreamReady != nil {
		dlOpts.OnStreamReady = func(stream *cdnhttp.CheckpointStream) {
			if currentLive != nil {
				currentLive.abort()
				currentLive = nil
			}
			if total := stream.TotalBytes(); total > 0 && total < minLiveDecryptBytes {
				return
			}
			currentLive = onStreamReady(stream)
		}
	}

	res, err = dl.DownloadToFile(ctx, cleanURI, path, dlOpts)
	if err != nil {
		if currentLive != nil {
			currentLive.abort()
		}
		return "", nil, res, err
	}
	if currentLive != nil {
		currentLive.notifyDownloadDone()
	}
	return path, currentLive, res, nil
}
