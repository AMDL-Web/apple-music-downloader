package media

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// mediaBadIPTTL is how long a CDN edge IP that failed a connection, stalled,
	// or dropped a transfer mid-body is deprioritized behind other resolved IPs
	// for the same host.
	mediaBadIPTTL    = 2 * time.Minute
	maxTrackedBadIPs = 64
)

type dialContextFunc func(ctx context.Context, network, addr string) (net.Conn, error)
type lookupIPAddrFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

// mediaTransport wraps an HTTP/1.1 keep-alive *http.Transport for Apple's media
// CDN and tracks recently-failed edge IPs per host.
//
// Large concurrent media transfers deliberately stay on HTTP/1.1 (matching
// internal/wrapperhost/ranges.go): HTTP/2 multiplexes every track and retry
// onto one TCP connection per host, exposing all parallel tracks to single-TCP
// head-of-line blocking and pinning retries to regional CDN edges that emit
// RST_STREAM INTERNAL_ERROR. With HTTP/1.1, each concurrent download uses its
// own keep-alive TCP connection, Go's Transport automatically discards any
// connection whose body read fails mid-stream, and retries immediately dial a
// fresh connection while deprioritizing recently-failed edge IPs.
type mediaTransport struct {
	transport    *http.Transport
	baseDial     dialContextFunc
	lookupIPAddr lookupIPAddrFunc
	now          func() time.Time
	badIPTTL     time.Duration

	mu     sync.Mutex
	badIPs map[string]time.Time // "host|ip" -> expiry
}

func newMediaTransport(maxParallel int) *mediaTransport {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	dialer := &net.Dialer{Timeout: transportDialTimeout, KeepAlive: 30 * time.Second}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Disable HTTP/2 while still offering http/1.1 in ALPN (matching
	// internal/wrapperhost/ranges.go) so every concurrent media transfer gets
	// its own pooled TCP keep-alive connection.
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	transport.TLSClientConfig = &tls.Config{NextProtos: []string{"http/1.1"}}
	transport.TLSHandshakeTimeout = transportTLSHandshakeTimeout
	transport.ResponseHeaderTimeout = transportResponseHeaderTimeout
	transport.MaxIdleConns = max(128, maxParallel*4)
	transport.MaxIdleConnsPerHost = max(32, maxParallel*2)
	transport.IdleConnTimeout = 90 * time.Second

	return newMediaTransportWith(transport, dialer.DialContext, net.DefaultResolver.LookupIPAddr)
}

func newMediaTransportWith(
	transport *http.Transport,
	baseDial dialContextFunc,
	lookup lookupIPAddrFunc,
) *mediaTransport {
	mt := &mediaTransport{
		transport:    transport,
		baseDial:     baseDial,
		lookupIPAddr: lookup,
		now:          time.Now,
		badIPTTL:     mediaBadIPTTL,
		badIPs:       make(map[string]time.Time),
	}
	mt.transport.DialContext = mt.dialContext
	return mt
}

func (mt *mediaTransport) CloseIdleConnections() {
	mt.transport.CloseIdleConnections()
}

func (mt *mediaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := canonicalHost(req.URL.Hostname())
	var peerIP atomic.Pointer[string]
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn != nil && info.Conn.RemoteAddr() != nil {
				if ip := remoteAddrIP(info.Conn.RemoteAddr().String()); ip != "" {
					peerIP.Store(&ip)
				}
			}
		},
	}
	tracedReq := req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	resp, err := mt.transport.RoundTrip(tracedReq)
	if err != nil {
		if !isCallerCanceled(req.Context()) {
			ip := loadAtomicString(&peerIP)
			if ip == "" {
				ip = failedDialIP(err)
			}
			mt.markBadIP(host, ip)
		}
		return nil, err
	}
	if resp.Body == nil {
		return resp, nil
	}
	resp.Body = &edgeWatchingBody{
		ReadCloser: resp.Body,
		mt:         mt,
		host:       host,
		peerIP:     loadAtomicString(&peerIP),
		reqCtx:     req.Context(),
	}
	return resp, nil
}

type edgeWatchingBody struct {
	io.ReadCloser
	mt       *mediaTransport
	host     string
	peerIP   string
	reqCtx   context.Context
	reported bool
}

func (b *edgeWatchingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && !b.reported {
		if !isCallerCanceled(b.reqCtx) {
			b.reported = true
			b.mt.markBadIP(b.host, b.peerIP)
		}
	}
	return n, err
}

func (mt *mediaTransport) markBadIP(host, ip string) {
	if host == "" || ip == "" {
		return
	}
	now := mt.now()
	mt.mu.Lock()
	for k, exp := range mt.badIPs {
		if !now.Before(exp) {
			delete(mt.badIPs, k)
		}
	}
	if len(mt.badIPs) >= maxTrackedBadIPs {
		clear(mt.badIPs)
	}
	key := badIPKey(host, ip)
	exp, existed := mt.badIPs[key]
	newlyDegraded := !existed || !now.Before(exp)
	mt.badIPs[key] = now.Add(mt.badIPTTL)
	mt.mu.Unlock()
	if newlyDegraded && mt.transport != nil {
		// Evict any idle keep-alive sockets still pointing at the newly
		// degraded edge so retries dial fresh through dialContext.
		mt.transport.CloseIdleConnections()
	}
}

func (mt *mediaTransport) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) != nil {
		return mt.baseDial(ctx, network, addr)
	}
	canonHost := canonicalHost(host)
	if !mt.hasBadIPForHost(canonHost) {
		// Fast path: no degraded edges known for host, preserve stdlib Happy
		// Eyeballs and default DNS resolution directly.
		return mt.baseDial(ctx, network, addr)
	}

	addrs, err := mt.lookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return mt.baseDial(ctx, network, addr)
	}
	ordered := mt.orderIPs(canonHost, network, addrs)
	if len(ordered) == 0 {
		return mt.baseDial(ctx, network, addr)
	}

	var lastErr error
	for _, ipAddr := range ordered {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		target := net.JoinHostPort(ipAddr.String(), port)
		conn, dialErr := mt.baseDial(ctx, network, target)
		if dialErr == nil {
			return conn, nil
		}
		if !isCallerCanceled(ctx) {
			mt.markBadIP(canonHost, ipAddr.IP.String())
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func (mt *mediaTransport) hasBadIPForHost(host string) bool {
	now := mt.now()
	prefix := host + "|"
	mt.mu.Lock()
	defer mt.mu.Unlock()
	for k, exp := range mt.badIPs {
		if !now.Before(exp) {
			delete(mt.badIPs, k)
			continue
		}
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func (mt *mediaTransport) orderIPs(host, network string, addrs []net.IPAddr) []net.IPAddr {
	now := mt.now()
	mt.mu.Lock()
	var healthy, degraded []net.IPAddr
	for _, a := range addrs {
		if !ipMatchesNetwork(network, a.IP) {
			continue
		}
		key := badIPKey(host, a.IP.String())
		if exp, bad := mt.badIPs[key]; bad && now.Before(exp) {
			degraded = append(degraded, a)
		} else {
			healthy = append(healthy, a)
		}
	}
	mt.mu.Unlock()
	return append(healthy, degraded...)
}

// isCallerCanceled reports whether ctx ended due to caller cancellation or
// deadline rather than our own transfer-stall watchdog. A stalled edge should
// still be deprioritized; a user-cancelled job should not penalize a healthy IP.
func isCallerCanceled(ctx context.Context) bool {
	if ctx == nil || ctx.Err() == nil {
		return false
	}
	return !errors.Is(context.Cause(ctx), errTransferStalled)
}

func failedDialIP(err error) string {
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Addr != nil {
		return remoteAddrIP(opErr.Addr.String())
	}
	return ""
}

func canonicalHost(host string) string {
	return strings.ToLower(strings.TrimSpace(host))
}

func badIPKey(host, ip string) string {
	if parsed := net.ParseIP(ip); parsed != nil {
		ip = parsed.String()
	}
	return host + "|" + ip
}

func remoteAddrIP(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	if parsed := net.ParseIP(host); parsed != nil {
		return parsed.String()
	}
	return host
}

func ipMatchesNetwork(network string, ip net.IP) bool {
	switch network {
	case "tcp4":
		return ip.To4() != nil
	case "tcp6":
		return ip.To4() == nil
	default:
		return true
	}
}

func loadAtomicString(p *atomic.Pointer[string]) string {
	if s := p.Load(); s != nil {
		return *s
	}
	return ""
}
