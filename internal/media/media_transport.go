package media

import (
	"context"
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
	// mediaBadIPTTL is how long a CDN edge IP that sent HTTP/2 RST_STREAM
	// errors is deprioritized behind other resolved IPs for the same host.
	mediaBadIPTTL = 2 * time.Minute
	// mediaRotateCooldown bounds how frequently peer stream resets for a host
	// rotate the active http.Transport so concurrent tracks hitting a bad edge
	// together trigger one rotation instead of a storm of fresh pools.
	mediaRotateCooldown = 5 * time.Second
	maxTrackedBadIPs    = 64
)

type mediaTransportGen struct {
	transport *http.Transport
	active    atomic.Int64
	retired   atomic.Bool
	closeOnce sync.Once
}

func (g *mediaTransportGen) release() {
	if g.active.Add(-1) == 0 && g.retired.Load() {
		g.closeIdle()
	}
}

func (g *mediaTransportGen) retire() {
	g.retired.Store(true)
	if g.active.Load() == 0 {
		g.closeIdle()
	}
}

func (g *mediaTransportGen) closeIdle() {
	g.closeOnce.Do(func() {
		g.transport.CloseIdleConnections()
	})
}

type dialContextFunc func(ctx context.Context, network, addr string) (net.Conn, error)
type lookupIPAddrFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

// rotatingMediaTransport wraps *http.Transport so peer-initiated HTTP/2 stream
// resets (such as CDN edges repeatedly sending RST_STREAM INTERNAL_ERROR) do
// not pin every retry and concurrent track to the same broken HTTP/2 TCP
// connection. When a peer stream error is observed, the offending peer IP is
// deprioritized for that host and the active transport generation is rotated so
// subsequent requests and retries dial a fresh connection to a healthy edge.
// In-flight requests on the previous generation finish normally and close its
// idle connections once drained.
type rotatingMediaTransport struct {
	buildTransport func(dial dialContextFunc) *http.Transport
	baseDial       dialContextFunc
	lookupIPAddr   lookupIPAddrFunc
	now            func() time.Time
	badIPTTL       time.Duration
	rotateCooldown time.Duration

	mu         sync.Mutex
	current    *mediaTransportGen
	badIPs     map[string]time.Time // "host|ip" -> expiry
	lastRotate map[string]time.Time // host -> last rotation time
}

func newMediaTransport(maxParallel int) *rotatingMediaTransport {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	dialer := &net.Dialer{Timeout: transportDialTimeout, KeepAlive: 30 * time.Second}
	return newRotatingMediaTransport(
		func(dial dialContextFunc) *http.Transport {
			transport := http.DefaultTransport.(*http.Transport).Clone()
			transport.DialContext = dial
			transport.TLSHandshakeTimeout = transportTLSHandshakeTimeout
			transport.ResponseHeaderTimeout = transportResponseHeaderTimeout
			transport.MaxIdleConns = max(128, maxParallel*4)
			transport.MaxIdleConnsPerHost = max(32, maxParallel*2)
			transport.IdleConnTimeout = 90 * time.Second
			return transport
		},
		dialer.DialContext,
		net.DefaultResolver.LookupIPAddr,
	)
}

func newRotatingMediaTransport(
	build func(dial dialContextFunc) *http.Transport,
	baseDial dialContextFunc,
	lookup lookupIPAddrFunc,
) *rotatingMediaTransport {
	rt := &rotatingMediaTransport{
		buildTransport: build,
		baseDial:       baseDial,
		lookupIPAddr:   lookup,
		now:            time.Now,
		badIPTTL:       mediaBadIPTTL,
		rotateCooldown: mediaRotateCooldown,
		badIPs:         make(map[string]time.Time),
		lastRotate:     make(map[string]time.Time),
	}
	rt.current = &mediaTransportGen{transport: rt.buildTransport(rt.dialContext)}
	return rt
}

func (rt *rotatingMediaTransport) acquireGen() *mediaTransportGen {
	rt.mu.Lock()
	gen := rt.current
	gen.active.Add(1)
	rt.mu.Unlock()
	return gen
}

func (rt *rotatingMediaTransport) CloseIdleConnections() {
	rt.mu.Lock()
	gen := rt.current
	rt.mu.Unlock()
	gen.transport.CloseIdleConnections()
}

func (rt *rotatingMediaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	gen := rt.acquireGen()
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
	resp, err := gen.transport.RoundTrip(tracedReq)
	if err != nil {
		if req.Context().Err() == nil && isHTTP2PeerStreamError(err) {
			rt.onPeerStreamError(host, loadAtomicString(&peerIP), gen)
		}
		gen.release()
		return nil, err
	}
	if resp.Body == nil {
		gen.release()
		return resp, nil
	}
	resp.Body = &streamWatchingBody{
		ReadCloser: resp.Body,
		rt:         rt,
		gen:        gen,
		host:       host,
		peerIP:     loadAtomicString(&peerIP),
		reqCtx:     req.Context(),
	}
	return resp, nil
}

type streamWatchingBody struct {
	io.ReadCloser
	rt       *rotatingMediaTransport
	gen      *mediaTransportGen
	host     string
	peerIP   string
	reqCtx   context.Context
	reported bool
	closeEnd sync.Once
}

func (b *streamWatchingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && !b.reported {
		if b.reqCtx.Err() == nil && isHTTP2PeerStreamError(err) {
			b.reported = true
			b.rt.onPeerStreamError(b.host, b.peerIP, b.gen)
		}
	}
	return n, err
}

func (b *streamWatchingBody) Close() error {
	err := b.ReadCloser.Close()
	b.closeEnd.Do(b.gen.release)
	return err
}

func (rt *rotatingMediaTransport) onPeerStreamError(host, ip string, failedGen *mediaTransportGen) {
	now := rt.now()
	var retired *mediaTransportGen

	rt.mu.Lock()
	rt.pruneLocked(now)
	if host != "" && ip != "" {
		rt.badIPs[badIPKey(host, ip)] = now.Add(rt.badIPTTL)
	}
	if rt.current == failedGen {
		last := rt.lastRotate[host]
		if last.IsZero() || now.Sub(last) >= rt.rotateCooldown {
			retired = rt.current
			rt.current = &mediaTransportGen{transport: rt.buildTransport(rt.dialContext)}
			rt.lastRotate[host] = now
		}
	}
	rt.mu.Unlock()

	if retired != nil {
		retired.retire()
	}
}

func (rt *rotatingMediaTransport) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) != nil {
		return rt.baseDial(ctx, network, addr)
	}
	canonHost := canonicalHost(host)
	if !rt.hasBadIPForHost(canonHost) {
		// Fast path: no degraded edges known for host, preserve stdlib Happy
		// Eyeballs and default DNS resolution directly.
		return rt.baseDial(ctx, network, addr)
	}

	addrs, err := rt.lookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return rt.baseDial(ctx, network, addr)
	}
	ordered := rt.orderIPs(canonHost, network, addrs)
	if len(ordered) == 0 {
		return rt.baseDial(ctx, network, addr)
	}

	var lastErr error
	for _, ipAddr := range ordered {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		target := net.JoinHostPort(ipAddr.String(), port)
		conn, dialErr := rt.baseDial(ctx, network, target)
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func (rt *rotatingMediaTransport) hasBadIPForHost(host string) bool {
	now := rt.now()
	prefix := host + "|"
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for k, exp := range rt.badIPs {
		if !now.Before(exp) {
			delete(rt.badIPs, k)
			continue
		}
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func (rt *rotatingMediaTransport) orderIPs(host, network string, addrs []net.IPAddr) []net.IPAddr {
	now := rt.now()
	rt.mu.Lock()
	var healthy, degraded []net.IPAddr
	for _, a := range addrs {
		if !ipMatchesNetwork(network, a.IP) {
			continue
		}
		key := badIPKey(host, a.IP.String())
		if exp, bad := rt.badIPs[key]; bad && now.Before(exp) {
			degraded = append(degraded, a)
		} else {
			healthy = append(healthy, a)
		}
	}
	rt.mu.Unlock()
	return append(healthy, degraded...)
}

func (rt *rotatingMediaTransport) pruneLocked(now time.Time) {
	for k, exp := range rt.badIPs {
		if !now.Before(exp) {
			delete(rt.badIPs, k)
		}
	}
	if len(rt.badIPs) > maxTrackedBadIPs {
		clear(rt.badIPs)
	}
	for h, t := range rt.lastRotate {
		if now.Sub(t) > rt.badIPTTL {
			delete(rt.lastRotate, h)
		}
	}
}

// isHTTP2PeerStreamError reports whether err is a peer-initiated HTTP/2 stream
// reset (such as INTERNAL_ERROR, ENHANCE_YOUR_CALM, or REFUSED_STREAM). Go's
// bundled net/http HTTP/2 StreamError type is unexported, so we match its
// stable error format while excluding client-initiated CANCEL and NO_ERROR.
func isHTTP2PeerStreamError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := err.Error()
	if !strings.Contains(msg, "stream error:") {
		return false
	}
	if strings.Contains(msg, "; CANCEL") || strings.Contains(msg, "; NO_ERROR") {
		return false
	}
	return true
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
