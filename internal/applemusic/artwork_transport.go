package applemusic

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/config"
)

const (
	artworkDialTimeout           = 8 * time.Second
	artworkTLSHandshakeTimeout   = 8 * time.Second
	artworkResponseHeaderTimeout = 8 * time.Second
	artworkBadIPTTL              = 2 * time.Minute
	maxArtworkBadIPs             = 64
)

// errCoverStalled is the cancel cause when an artwork response body stops
// producing bytes for longer than the cover stall window. artworkTransport
// treats it as a degraded CDN edge rather than a caller cancellation.
var errCoverStalled = errors.New("cover transfer stalled")

type artworkDialFunc func(ctx context.Context, network, addr string) (net.Conn, error)
type artworkLookupFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

type coverHedgeContextKey struct{}
type coverHedgeHint struct {
	avoidIP string
}

func withCoverHedgeDial(ctx context.Context, avoidIP string) context.Context {
	return context.WithValue(ctx, coverHedgeContextKey{}, coverHedgeHint{
		avoidIP: normalizeArtworkIP(avoidIP),
	})
}

func coverHedgeFromContext(ctx context.Context) (coverHedgeHint, bool) {
	if ctx == nil {
		return coverHedgeHint{}, false
	}
	hint, ok := ctx.Value(coverHedgeContextKey{}).(coverHedgeHint)
	return hint, ok
}

// artworkTransport wraps an HTTP/1.1 keep-alive *http.Transport dedicated to
// Apple artwork CDN fetches (e.g. is1-ssl.mzstatic.com).
//
// Staying on HTTP/1.1 keeps concurrent artwork fetches and speculative hedges
// from multiplexing onto one slow Fastly/Akamai TCP connection. Recently
// stalled or failed edge IPs are deprioritized behind healthy same-family IPs
// for artworkBadIPTTL, and speculative hedges dial through a non-keep-alive
// transport while avoiding the primary request's peer IP.
type artworkTransport struct {
	transport      *http.Transport
	hedgeTransport *http.Transport
	baseDial       artworkDialFunc
	lookupIPAddr   artworkLookupFunc
	proxyURL       func() string
	now            func() time.Time
	badIPTTL       time.Duration

	proxyMu  sync.Mutex
	inited   bool
	lastRaw  string
	parsed   *url.URL
	parseErr error

	ipMu   sync.Mutex
	badIPs map[string]time.Time // "host|ip" -> expiry
}

func newArtworkHTTPClient(maxParallel int, proxyURL func() string) *http.Client {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	dialer := &net.Dialer{Timeout: artworkDialTimeout, KeepAlive: 30 * time.Second}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	transport.TLSClientConfig = &tls.Config{NextProtos: []string{"http/1.1"}}
	transport.TLSHandshakeTimeout = artworkTLSHandshakeTimeout
	transport.ResponseHeaderTimeout = artworkResponseHeaderTimeout
	transport.MaxIdleConns = max(64, maxParallel*2)
	transport.MaxIdleConnsPerHost = max(16, maxParallel)
	transport.IdleConnTimeout = 90 * time.Second

	at := newArtworkTransportWith(transport, dialer.DialContext, net.DefaultResolver.LookupIPAddr, proxyURL)
	return &http.Client{
		Transport:     at,
		CheckRedirect: appleCheckRedirect,
	}
}

func newArtworkTransportWith(
	transport *http.Transport,
	baseDial artworkDialFunc,
	lookup artworkLookupFunc,
	proxyURL func() string,
) *artworkTransport {
	at := &artworkTransport{
		transport:    transport,
		baseDial:     baseDial,
		lookupIPAddr: lookup,
		proxyURL:     proxyURL,
		now:          time.Now,
		badIPTTL:     artworkBadIPTTL,
		badIPs:       make(map[string]time.Time),
	}
	transport.Proxy = at.proxyForRequest
	transport.DialContext = at.dialContext

	hedge := transport.Clone()
	hedge.DisableKeepAlives = true
	hedge.MaxIdleConns = 0
	hedge.MaxIdleConnsPerHost = 0
	hedge.Proxy = at.proxyForRequest
	hedge.DialContext = at.dialContext
	at.hedgeTransport = hedge
	return at
}

func (at *artworkTransport) CloseIdleConnections() {
	if at.transport != nil {
		at.transport.CloseIdleConnections()
	}
	if at.hedgeTransport != nil {
		at.hedgeTransport.CloseIdleConnections()
	}
}

func (at *artworkTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxy, err := at.syncProxy()
	if err != nil {
		return nil, err
	}
	ctx := req.Context()
	if proxy != nil {
		ctx = context.WithValue(ctx, catalogProxyContextKey{}, proxy)
	}
	host := canonicalArtworkHost(req.URL.Hostname())
	var peerIP atomic.Pointer[string]
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn != nil && info.Conn.RemoteAddr() != nil {
				if ip := remoteArtworkIP(info.Conn.RemoteAddr().String()); ip != "" {
					peerIP.Store(&ip)
				}
			}
		},
	}
	tracedReq := req.WithContext(httptrace.WithClientTrace(ctx, trace))
	tr := at.transport
	if _, isHedge := coverHedgeFromContext(ctx); isHedge && at.hedgeTransport != nil {
		tr = at.hedgeTransport
	}
	resp, err := tr.RoundTrip(tracedReq)
	if err != nil {
		if proxy == nil && !isCoverCallerCanceled(ctx) {
			ip := loadArtworkIP(&peerIP)
			if ip == "" {
				ip = failedArtworkDialIP(err)
			}
			at.markBadIP(host, ip)
		}
		return nil, sanitizeProxyError(err, proxy)
	}
	peer := loadArtworkIP(&peerIP)
	degraded := proxy == nil && isArtworkDegradedStatus(resp.StatusCode)
	if degraded {
		at.markBadIP(host, peer)
	}
	if resp.Body == nil || proxy != nil {
		return resp, nil
	}
	resp.Body = &artworkWatchingBody{
		ReadCloser: resp.Body,
		at:         at,
		host:       host,
		peerIP:     peer,
		reqCtx:     ctx,
		degraded:   degraded,
	}
	return resp, nil
}

type artworkWatchingBody struct {
	io.ReadCloser
	at       *artworkTransport
	host     string
	peerIP   string
	reqCtx   context.Context
	degraded bool
	reported bool
}

func (b *artworkWatchingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && !b.reported {
		if !isCoverCallerCanceled(b.reqCtx) {
			b.reported = true
			b.at.markBadIP(b.host, b.peerIP)
		}
	}
	return n, err
}

func (b *artworkWatchingBody) Close() error {
	err := b.ReadCloser.Close()
	if (b.degraded || b.reported) && b.at != nil && b.at.transport != nil {
		// Evict any keep-alive connection that became idle when Close returned
		// (for example after a fast 503 with a drained body).
		b.at.transport.CloseIdleConnections()
	}
	return err
}

func isArtworkDegradedStatus(code int) bool {
	return code >= 500 || code == http.StatusRequestTimeout || code == http.StatusTooManyRequests
}

func (at *artworkTransport) syncProxy() (*url.URL, error) {
	var raw string
	if at.proxyURL != nil {
		raw = at.proxyURL()
	}
	at.proxyMu.Lock()
	changed := at.inited && raw != at.lastRaw
	if !at.inited || raw != at.lastRaw {
		at.parsed, at.parseErr = config.ParseCatalogProxy(raw)
		at.lastRaw = raw
		at.inited = true
	}
	parsed, parseErr := at.parsed, at.parseErr
	at.proxyMu.Unlock()
	if changed {
		at.CloseIdleConnections()
	}
	return parsed, parseErr
}

func (at *artworkTransport) proxyForRequest(req *http.Request) (*url.URL, error) {
	if req != nil {
		if proxy, ok := req.Context().Value(catalogProxyContextKey{}).(*url.URL); ok && proxy != nil {
			return proxy, nil
		}
	}
	return http.ProxyFromEnvironment(req)
}

func (at *artworkTransport) markBadIP(host, ip string) {
	if host == "" || ip == "" {
		return
	}
	now := at.now()
	at.ipMu.Lock()
	for k, exp := range at.badIPs {
		if !now.Before(exp) {
			delete(at.badIPs, k)
		}
	}
	if len(at.badIPs) >= maxArtworkBadIPs {
		clear(at.badIPs)
	}
	key := artworkBadIPKey(host, ip)
	exp, existed := at.badIPs[key]
	newlyDegraded := !existed || !now.Before(exp)
	at.badIPs[key] = now.Add(at.badIPTTL)
	at.ipMu.Unlock()
	if newlyDegraded && at.transport != nil {
		at.transport.CloseIdleConnections()
	}
}

func (at *artworkTransport) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if proxy, ok := ctx.Value(catalogProxyContextKey{}).(*url.URL); ok && proxy != nil {
		return at.baseDial(ctx, network, addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) != nil {
		return at.baseDial(ctx, network, addr)
	}
	canonHost := canonicalArtworkHost(host)
	hint, isHedge := coverHedgeFromContext(ctx)
	if !isHedge && hint.avoidIP == "" && !at.hasBadIPForHost(canonHost) {
		return at.baseDial(ctx, network, addr)
	}
	addrs, err := at.lookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return at.baseDial(ctx, network, addr)
	}
	ordered := at.orderIPs(canonHost, network, addrs, hint.avoidIP, isHedge)
	if len(ordered) == 0 {
		return at.baseDial(ctx, network, addr)
	}
	var lastErr error
	for _, ipAddr := range ordered {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		target := net.JoinHostPort(ipAddr.String(), port)
		conn, dialErr := at.baseDial(ctx, network, target)
		if dialErr == nil {
			return conn, nil
		}
		if !isCoverCallerCanceled(ctx) {
			at.markBadIP(canonHost, ipAddr.IP.String())
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func (at *artworkTransport) hasBadIPForHost(host string) bool {
	now := at.now()
	prefix := host + "|"
	at.ipMu.Lock()
	defer at.ipMu.Unlock()
	for k, exp := range at.badIPs {
		if !now.Before(exp) {
			delete(at.badIPs, k)
			continue
		}
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func (at *artworkTransport) orderIPs(host, network string, addrs []net.IPAddr, avoidIP string, rotateIfNoAvoid bool) []net.IPAddr {
	now := at.now()
	avoidIP = normalizeArtworkIP(avoidIP)
	avoidParsed := net.ParseIP(avoidIP)
	hasAvoidFamily := avoidParsed != nil
	avoidIsV4 := hasAvoidFamily && avoidParsed.To4() != nil

	at.ipMu.Lock()
	var preferred, avoided, otherFamily, degraded []net.IPAddr
	for _, a := range addrs {
		if !artworkIPMatchesNetwork(network, a.IP) {
			continue
		}
		ipStr := normalizeArtworkIP(a.IP.String())
		if exp, bad := at.badIPs[artworkBadIPKey(host, ipStr)]; bad && now.Before(exp) {
			degraded = append(degraded, a)
			continue
		}
		if avoidIP == "" {
			preferred = append(preferred, a)
			continue
		}
		if ipStr == avoidIP {
			avoided = append(avoided, a)
			continue
		}
		if !hasAvoidFamily || (a.IP.To4() != nil) == avoidIsV4 {
			preferred = append(preferred, a)
		} else {
			otherFamily = append(otherFamily, a)
		}
	}
	at.ipMu.Unlock()

	// If a speculative hedge fires while the primary is still stuck in TCP/TLS
	// connect (before GotConn reported its peer IP), rotate preferred IPs so
	// the hedge tries a different edge first instead of duplicating addrs[0].
	if rotateIfNoAvoid && avoidIP == "" && len(preferred) > 1 {
		preferred = append(preferred[1:], preferred[0])
	}

	out := make([]net.IPAddr, 0, len(preferred)+len(avoided)+len(otherFamily)+len(degraded))
	out = append(out, preferred...)
	out = append(out, avoided...)
	out = append(out, otherFamily...)
	out = append(out, degraded...)
	return out
}

func isCoverCallerCanceled(ctx context.Context) bool {
	if ctx == nil || ctx.Err() == nil {
		return false
	}
	cause := context.Cause(ctx)
	if errors.Is(cause, errCoverStalled) || errors.Is(cause, errCoverAttemptTimeout) {
		return false
	}
	// A hedge loser is canceled with errCoverHedgeLost; do not penalize a healthy IP.
	if errors.Is(cause, errCoverHedgeLost) {
		return true
	}
	return true
}

func failedArtworkDialIP(err error) string {
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Addr != nil {
		return remoteArtworkIP(opErr.Addr.String())
	}
	return ""
}

func canonicalArtworkHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func normalizeArtworkIP(ip string) string {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return ""
	}
	if parsed := net.ParseIP(ip); parsed != nil {
		return parsed.String()
	}
	return ip
}

func artworkBadIPKey(host, ip string) string {
	return host + "|" + normalizeArtworkIP(ip)
}

func remoteArtworkIP(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	if parsed := net.ParseIP(host); parsed != nil {
		return parsed.String()
	}
	return host
}

func artworkIPMatchesNetwork(network string, ip net.IP) bool {
	switch network {
	case "tcp4":
		return ip.To4() != nil
	case "tcp6":
		return ip.To4() == nil
	default:
		return true
	}
}

func loadArtworkIP(p *atomic.Pointer[string]) string {
	if s := p.Load(); s != nil {
		return *s
	}
	return ""
}
