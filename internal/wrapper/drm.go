package wrapper

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"amdl/internal/config"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	amwrapper "github.com/SyngUp/amcore-hiro-go/wrapper"
)

const (
	drmHTTPTimeout               = 30 * time.Second
	drmHTTPDialTimeout           = 30 * time.Second
	drmHTTPTLSHandshakeTimeout   = 15 * time.Second
	drmHTTPResponseHeaderTimeout = 30 * time.Second
	drmHappyEyeballsDelay        = 300 * time.Millisecond
	drmMinPerAddrDialBudget      = 2 * time.Second
	maxDRMRedirects              = 5
)

// ErrUnsafeRemoteURL reports that a remote wrapper returned or redirected to a
// disallowed URL (non-HTTP(S), private/loopback IP, or unsafe redirect).
var ErrUnsafeRemoteURL = errors.New("wrapper: unsafe remote media URL")

type drmProxyAddrKey struct{}

type drmGuardedTransport struct {
	base *http.Transport
}

func (t *drmGuardedTransport) SSRFGuarded() bool { return true }

func (t *drmGuardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("%w: missing request URL", ErrUnsafeRemoteURL)
	}
	if _, err := validatePublicDRMURL(req.URL.String()); err != nil {
		return nil, err
	}
	if proxyURL, err := http.ProxyFromEnvironment(req); err != nil {
		return nil, err
	} else if proxyURL != nil {
		if proxyAddr := normalizedDRMProxyHostPort(proxyURL); proxyAddr != "" {
			req = req.WithContext(context.WithValue(req.Context(), drmProxyAddrKey{}, proxyAddr))
		}
	}
	return t.base.RoundTrip(req)
}

var defaultDRMHTTPClient = newDefaultDRMHTTPClient()

func newGuardedDRMDialContext(
	timeout time.Duration,
	fallbackDelay time.Duration,
	lookupFn func(ctx context.Context, host string) ([]netip.Addr, error),
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if timeout <= 0 {
		timeout = drmHTTPDialTimeout
	}
	if fallbackDelay <= 0 {
		fallbackDelay = drmHappyEyeballsDelay
	}
	if lookupFn == nil {
		lookupFn = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if dialFn == nil {
		d := &net.Dialer{
			Timeout:   timeout,
			KeepAlive: 30 * time.Second,
		}
		dialFn = d.DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if proxyAddr, ok := ctx.Value(drmProxyAddrKey{}).(string); ok && proxyAddr != "" && strings.EqualFold(addr, proxyAddr) {
			return dialFn(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			if !isPublicDRMIP(ip) {
				return nil, fmt.Errorf("%w: non-public IP %s", ErrUnsafeRemoteURL, ip.Unmap())
			}
			dialCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			return dialFn(dialCtx, network, net.JoinHostPort(ip.Unmap().String(), port))
		}
		canon := canonicalDRMHost(host)
		if !isValidPublicDRMHostname(canon) {
			return nil, fmt.Errorf("%w: disallowed host %q", ErrUnsafeRemoteURL, canon)
		}
		dialCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		ips, err := lookupFn(dialCtx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("wrapper: no IP addresses resolved for %q", canon)
		}
		allowed := make([]netip.Addr, 0, len(ips))
		for _, ip := range ips {
			if !isPublicDRMIP(ip) {
				return nil, fmt.Errorf("%w: %s resolved to non-public IP %s", ErrUnsafeRemoteURL, canon, ip.Unmap())
			}
			allowed = append(allowed, ip.Unmap())
		}
		return dialPublicDRMIPs(dialCtx, network, port, allowed, fallbackDelay, dialFn)
	}
}

func dialPublicDRMIPs(
	ctx context.Context,
	network, port string,
	addrs []netip.Addr,
	fallbackDelay time.Duration,
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) (net.Conn, error) {
	filtered := filterDRMIPsForNetwork(network, addrs)
	if len(filtered) == 0 {
		return nil, fmt.Errorf("wrapper: no suitable IP addresses for network %q", network)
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
		return dialDRMSerial(ctx, network, port, primaries, dialFn)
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
		conn, err := dialDRMSerial(raceCtx, network, port, list, dialFn)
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

func filterDRMIPsForNetwork(network string, addrs []netip.Addr) []netip.Addr {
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

func dialDRMSerial(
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
			if share < drmMinPerAddrDialBudget {
				share = min(rem, drmMinPerAddrDialBudget)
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

func newDefaultDRMHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           newGuardedDRMDialContext(drmHTTPDialTimeout, drmHappyEyeballsDelay, nil, nil),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   drmHTTPTLSHandshakeTimeout,
		ResponseHeaderTimeout: drmHTTPResponseHeaderTimeout,
	}
	return &http.Client{
		Timeout:       drmHTTPTimeout,
		Transport:     &drmGuardedTransport{base: tr},
		CheckRedirect: checkDRMRedirect,
	}
}

func normalizedDRMProxyHostPort(u *url.URL) string {
	if u == nil || u.Hostname() == "" {
		return ""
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
	return net.JoinHostPort(u.Hostname(), port)
}

func canonicalDRMHost(host string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
}

func isPublicDRMIP(addr netip.Addr) bool {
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

func isValidPublicDRMHostname(host string) bool {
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

func isAppleDRMCDNHost(host string) bool {
	h := canonicalDRMHost(host)
	if !isValidPublicDRMHostname(h) {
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

func validateDRMURLSyntax(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.ContainsFunc(trimmed, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return nil, fmt.Errorf("%w: invalid URL syntax", ErrUnsafeRemoteURL)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed URL", ErrUnsafeRemoteURL)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("%w: scheme must be http or https with a host", ErrUnsafeRemoteURL)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: embedded credentials are not allowed", ErrUnsafeRemoteURL)
	}
	if strings.Contains(u.Host, `\`) || strings.HasSuffix(u.Host, ":") {
		return nil, fmt.Errorf("%w: invalid host or port", ErrUnsafeRemoteURL)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("%w: invalid port", ErrUnsafeRemoteURL)
		}
	}
	return u, nil
}

func validatePublicDRMURL(rawURL string) (*url.URL, error) {
	u, err := validateDRMURLSyntax(rawURL)
	if err != nil {
		return nil, err
	}
	host := canonicalDRMHost(u.Hostname())
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !isPublicDRMIP(ip) {
			return nil, fmt.Errorf("%w: non-public IP %s", ErrUnsafeRemoteURL, ip.Unmap())
		}
		return u, nil
	}
	if !isValidPublicDRMHostname(host) {
		return nil, fmt.Errorf("%w: disallowed host %q", ErrUnsafeRemoteURL, host)
	}
	return u, nil
}

func effectiveDRMPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func sameDRMOriginOrUpgrade(prev, next *url.URL) bool {
	if canonicalDRMHost(prev.Hostname()) != canonicalDRMHost(next.Hostname()) {
		return false
	}
	if effectiveDRMPort(prev) == effectiveDRMPort(next) {
		return true
	}
	return strings.EqualFold(prev.Scheme, "http") && effectiveDRMPort(prev) == "80" &&
		strings.EqualFold(next.Scheme, "https") && effectiveDRMPort(next) == "443"
}

func isStandardDRMPort(u *url.URL) bool {
	p := u.Port()
	return p == "" || p == "80" || p == "443"
}

func checkDRMRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxDRMRedirects {
		return fmt.Errorf("%w: too many redirects", ErrUnsafeRemoteURL)
	}
	if req == nil || req.URL == nil {
		return fmt.Errorf("%w: missing redirect URL", ErrUnsafeRemoteURL)
	}
	if _, err := validatePublicDRMURL(req.URL.String()); err != nil {
		return err
	}
	if len(via) == 0 || via[len(via)-1] == nil || via[len(via)-1].URL == nil {
		return nil
	}
	prev := via[len(via)-1].URL
	if strings.EqualFold(prev.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
		return fmt.Errorf("%w: HTTPS to HTTP redirect downgrade blocked", ErrUnsafeRemoteURL)
	}
	if !sameDRMOriginOrUpgrade(prev, req.URL) {
		if !isAppleDRMCDNHost(prev.Hostname()) || !isAppleDRMCDNHost(req.URL.Hostname()) || !isStandardDRMPort(req.URL) {
			return fmt.Errorf("%w: cross-host redirect from %s to %s blocked", ErrUnsafeRemoteURL, prev.Host, req.URL.Host)
		}
	}
	if canonicalDRMHost(prev.Hostname()) != canonicalDRMHost(req.URL.Hostname()) ||
		effectiveDRMPort(prev) != effectiveDRMPort(req.URL) ||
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

func (c *Client) enforcesPublicRemoteURLs() bool {
	if c == nil || c.httpClient == nil || c.httpClient == http.DefaultClient {
		return true
	}
	if g, ok := c.httpClient.Transport.(interface{ SSRFGuarded() bool }); ok && g.SSRFGuarded() {
		return true
	}
	switch c.httpClient.Transport.(type) {
	case *drmGuardedTransport, *cdnhttp.ProxyTransport, *cdnhttp.EdgeTransport:
		return true
	default:
		return false
	}
}

func (c *Client) validateRemoteWebPlaybackVideo(vid ampapi.WebPlaybackVideo) error {
	check := validateDRMURLSyntax
	if c.enforcesPublicRemoteURLs() {
		check = validatePublicDRMURL
	}
	if _, err := check(vid.HLSPlaylistURL); err != nil {
		return fmt.Errorf("remote webPlayback m3u8: %w", err)
	}
	if strings.TrimSpace(vid.KeyServerURL) != "" {
		if _, err := check(vid.KeyServerURL); err != nil {
			return fmt.Errorf("remote webPlayback keyServer: %w", err)
		}
	}
	if strings.TrimSpace(vid.KeyCertURL) != "" {
		if _, err := check(vid.KeyCertURL); err != nil {
			return fmt.Errorf("remote webPlayback keyCert: %w", err)
		}
	}
	return nil
}

func drmTypeForKeySystem(keySystem string) string {
	switch strings.ToLower(strings.TrimSpace(keySystem)) {
	case "":
		return ""
	case "wv", ampapi.KeySystemWidevine:
		return "wv"
	case "pr", ampapi.KeySystemPlayReady:
		return "pr"
	default:
		return strings.ToLower(strings.TrimSpace(keySystem))
	}
}

// routeRemoteForCapability decides whether an extended MV/DRM/Classic call
// should route to the active remote decryption backend, fall back to local
// accounts (in hybrid mode when remote lacks the capability), or fail closed
// (in pure-remote mode with zero unauthorized HTTP requests).
func (c *Client) routeRemoteForCapability(
	ctx context.Context,
	need func(amwrapper.Capabilities) bool,
) (rc *amwrapper.Client, callCtx context.Context, useRemote bool, failClosed bool) {
	if c == nil {
		return nil, ctx, false, false
	}
	_, curRC := c.remoteSnapshot()
	if curRC == nil {
		return nil, ctx, false, false
	}
	sel, regionOnly := selectorFromContext(ctx)
	if sel != "" {
		if !ampapi.ValidStorefront(strings.ToLower(sel)) {
			return nil, ctx, false, false
		}
		if !regionOnly {
			if _, explicit := c.localCandidates(sel); explicit {
				return nil, ctx, false, false
			}
		}
		if c.HasReadyLocalAccount(sel) {
			return nil, ctx, false, false
		}
	}
	c.ensureRemoteStatus(ctx)
	rc, wantRemote := c.routeRemote(ctx)
	if !wantRemote || rc == nil {
		return nil, ctx, false, false
	}
	if caps, ready := c.remoteCapabilitiesFor(rc); ready && need != nil && need(caps) {
		reg := strings.ToLower(strings.TrimSpace(amwrapper.RegionFromContext(ctx)))
		if reg == "" {
			reg = strings.ToLower(strings.TrimSpace(amcore.RegionFromContext(ctx)))
		}
		outCtx := ctx
		if reg != "" && ampapi.ValidStorefront(reg) {
			outCtx = amwrapper.WithRegion(outCtx, reg)
		}
		return rc, outCtx, true, false
	}
	// Hybrid setups fall back locally when the remote lacks this capability;
	// pure-remote setups fail closed without hitting unsupported endpoints.
	if len(c.localAccounts()) > 0 {
		return nil, ctx, false, false
	}
	return nil, ctx, false, true
}

// HasReadyAccount reports whether the in-process engine has a ready local
// account or the active remote decryption backend advertises WebPlayback with
// FairPlay MV or DRM license support.
func (c *Client) HasReadyAccount() bool {
	if c == nil {
		return false
	}
	if (c.mgr != nil || c.localAccountsFn != nil) && c.HasReadyLocalAccount("") {
		return true
	}
	_, caps, _, ok := c.activeRemoteCaps()
	return ok && caps.WebPlayback && (caps.MVFairPlayKey || caps.SupportsLicense(""))
}

// SupportsDRMLicense reports whether a ready local account or active remote
// decryption backend can acquire PlayReady/Widevine licenses for keySystem
// (empty string queries whether any license type is supported).
func (c *Client) SupportsDRMLicense(keySystem string) bool {
	if c == nil {
		return false
	}
	if (c.mgr != nil || c.localAccountsFn != nil) && c.HasReadyLocalAccount("") {
		return true
	}
	_, caps, _, ok := c.activeRemoteCaps()
	return ok && caps.WebPlayback && caps.SupportsLicense(drmTypeForKeySystem(keySystem))
}

// SupportsFairPlayMV reports whether a ready local account or active remote
// decryption backend can acquire built-in FairPlay music-video keys.
func (c *Client) SupportsFairPlayMV() bool {
	if c == nil {
		return false
	}
	if (c.mgr != nil || c.localAccountsFn != nil) && c.HasReadyLocalAccount("") {
		return true
	}
	_, caps, _, ok := c.activeRemoteCaps()
	return ok && caps.WebPlayback && caps.MVFairPlayKey
}

// SupportsClassic reports whether a ready local account or active remote
// decryption backend can resolve Classic (.m4p / .m4v) dispatches.
func (c *Client) SupportsClassic() bool {
	if c == nil {
		return false
	}
	if (c.mgr != nil || c.localAccountsFn != nil) && c.HasReadyLocalAccount("") {
		return true
	}
	_, caps, _, ok := c.activeRemoteCaps()
	return ok && caps.Classic
}

// ProbeAccount pins both playback and verification to the selected account.
// An unavailable default must not silently turn into a different storefront.
func (c *Client) ProbeAccount(ctx context.Context) (context.Context, string) {
	accounts := c.orderedLocalAccounts()
	if len(accounts) == 0 {
		sel, regionOnly := selectorFromContext(ctx)
		reqSF := ""
		if sel != "" {
			normSel := normalizeStorefront(sel)
			if !ampapi.ValidStorefront(normSel) {
				// Explicit non-storefront local account selector must never redirect to remote.
				return ctx, ""
			}
			if !regionOnly {
				// Account selector matching a valid storefront code still honors that storefront.
				reqSF = normSel
			} else {
				reqSF = normSel
			}
		}
		c.ensureRemoteStatus(ctx)
		if _, caps, regions, ok := c.activeRemoteCaps(); ok && caps.WebPlayback && caps.SupportsLicense("") {
			if reqSF != "" {
				for _, r := range regions {
					if normalizeStorefront(r) == reqSF {
						return amwrapper.WithRegion(amcore.WithRegion(ctx, reqSF), reqSF), reqSF
					}
				}
				return ctx, ""
			}
			for _, r := range regions {
				if sf := normalizeStorefront(r); sf != "" && ampapi.ValidStorefront(sf) {
					return amwrapper.WithRegion(amcore.WithRegion(ctx, sf), sf), sf
				}
			}
		}
		return ctx, ""
	}
	id := accounts[0].ID
	if sel, _ := selectorFromContext(ctx); sel != "" {
		_, _, ids, _ := c.localCandidatesForContext(ctx)
		if len(ids) == 0 {
			return ctx, ""
		}
		id = ids[0]
	}
	for _, a := range accounts {
		if a.ID == id && a.Ready && !c.isSchedulingExcluded(id) && !c.health.State(id).Degraded(c.now()) {
			return amcore.WithAccount(ctx, id), strings.ToLower(strings.TrimSpace(a.Region))
		}
	}
	return ctx, ""
}

// WebPlaybackMusicVideo resolves the multi-DRM HLS master playlist metadata for
// catalog music video adamID via an active capable remote backend or
// amcore.Manager's pooled routing, health observation, bounded LRU cache, and
// singleflight.
func (c *Client) WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
	if c == nil {
		return ampapi.WebPlaybackVideo{}, ErrUnavailable
	}
	if rc, callCtx, useRemote, failClosed := c.routeRemoteForCapability(ctx, func(caps amwrapper.Capabilities) bool {
		return caps.WebPlayback
	}); useRemote {
		vid, err := rc.WebPlayback(callCtx, adamID)
		if err != nil {
			c.syncRemoteCapsFromClient(rc)
			return ampapi.WebPlaybackVideo{}, mapError(err)
		}
		if err := c.validateRemoteWebPlaybackVideo(vid); err != nil {
			return ampapi.WebPlaybackVideo{}, err
		}
		return vid, nil
	} else if failClosed {
		return ampapi.WebPlaybackVideo{}, ErrNoToken
	}
	if c.mgr == nil && c.nativeWebPlaybackMVFn == nil {
		return ampapi.WebPlaybackVideo{}, ErrUnavailable
	}
	var (
		vid ampapi.WebPlaybackVideo
		err error
	)
	if c.nativeWebPlaybackMVFn != nil {
		vid, err = c.nativeWebPlaybackMVFn(ctx, adamID)
	} else {
		vid, err = c.mgr.WebPlaybackMusicVideo(ctx, adamID)
	}
	if err != nil {
		return ampapi.WebPlaybackVideo{}, mapError(err)
	}
	return vid, nil
}

// InvalidateWebPlaybackMusicVideo evicts cached music-video webPlayback
// metadata for adamID on both the active remote backend and amcore.Manager.
func (c *Client) InvalidateWebPlaybackMusicVideo(ctx context.Context, adamID string) {
	if c == nil {
		return
	}
	if _, rc := c.remoteSnapshot(); rc != nil {
		rc.InvalidateWebPlayback(adamID)
	}
	if c.mgr != nil {
		c.mgr.InvalidateWebPlaybackMusicVideo(ctx, adamID)
	}
}

// AcquireDRMLicense exchanges a PlayReady or Widevine license challenge against
// Apple's acquireWebPlaybackLicense endpoint via an active capable remote
// backend or amcore.Manager's account pool.
func (c *Client) AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error) {
	if c == nil {
		return nil, ErrUnavailable
	}
	drmType := drmTypeForKeySystem(keySystem)
	if rc, callCtx, useRemote, failClosed := c.routeRemoteForCapability(ctx, func(caps amwrapper.Capabilities) bool {
		return caps.WebPlayback && caps.SupportsLicense(drmType)
	}); useRemote {
		raw, err := rc.AcquireLicense(callCtx, adamID, keySystem, keyURI, challenge)
		if err != nil {
			c.syncRemoteCapsFromClient(rc)
			return nil, mapError(err)
		}
		return raw, nil
	} else if failClosed {
		return nil, ErrNoToken
	}
	if c.mgr == nil && c.nativeAcquireDRMLicenseFn == nil {
		return nil, ErrUnavailable
	}
	var (
		raw []byte
		err error
	)
	if c.nativeAcquireDRMLicenseFn != nil {
		raw, err = c.nativeAcquireDRMLicenseFn(ctx, adamID, keySystem, keyURI, challenge)
	} else {
		raw, err = c.mgr.AcquireDRMLicense(ctx, adamID, keySystem, keyURI, challenge)
	}
	if err != nil {
		return nil, mapError(err)
	}
	return raw, nil
}

// AcquireFairPlayMusicVideoKey acquires and unwraps a built-in FairPlay content
// key (including out-of-band ContentIV when present) for an enhanced-HLS music
// video track via an active capable remote backend or amcore.Manager.
func (c *Client) AcquireFairPlayMusicVideoKey(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
	if c == nil {
		return nil, ErrUnavailable
	}
	if rc, callCtx, useRemote, failClosed := c.routeRemoteForCapability(ctx, func(caps amwrapper.Capabilities) bool {
		return caps.WebPlayback && caps.MVFairPlayKey
	}); useRemote {
		k, err := rc.MVFairPlayKey(callCtx, adamID, keyURI, amwrapper.MVKeyOptions{
			KeyServerURL: opts.KeyServerURL,
			KeyCertURL:   opts.KeyCertURL,
		})
		if err != nil {
			return nil, mapError(err)
		}
		return &amcore.KeyMaterial{
			Key:       k,
			KeyURI:    strings.TrimSpace(keyURI),
			ContentIV: k.IVBytes(),
		}, nil
	} else if failClosed {
		return nil, ErrNoToken
	}
	if c.mgr == nil && c.nativeAcquireFairPlayMVKeyFn == nil {
		return nil, ErrUnavailable
	}
	var (
		km  *amcore.KeyMaterial
		err error
	)
	if c.nativeAcquireFairPlayMVKeyFn != nil {
		km, err = c.nativeAcquireFairPlayMVKeyFn(ctx, adamID, keyURI, opts)
	} else {
		km, err = c.mgr.AcquireFairPlayMusicVideoKey(ctx, adamID, keyURI, opts)
	}
	if err != nil {
		return nil, mapError(err)
	}
	return km, nil
}

// InvalidateMusicVideoKey evicts keyURI from both the active remote backend
// and amcore.Manager's in-memory music-video FairPlay key cache.
func (c *Client) InvalidateMusicVideoKey(keyURI string) {
	if c == nil {
		return
	}
	if _, rc := c.remoteSnapshot(); rc != nil {
		rc.InvalidateMVKey(keyURI)
	}
	if c.mgr != nil {
		c.mgr.InvalidateMusicVideoKey(keyURI)
	}
}

// HTTPClient returns a bounded HTTP client suitable for fetching Apple HLS
// manifests during read-only DRM verification and MV downloads.
func (c *Client) HTTPClient() *http.Client {
	if c != nil && c.httpClient != nil {
		return c.httpClient
	}
	return defaultDRMHTTPClient
}
