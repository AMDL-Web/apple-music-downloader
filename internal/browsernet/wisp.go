// Package browsernet provides the zero-knowledge Wisp v1 TCP relay client and
// browser-side HTTP transport routing for running the full AMDL backend inside
// a js/wasm browser standalone app.
package browsernet

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultWispURL is the default public zero-knowledge Apple TCP relay.
	DefaultWispURL = "wss://wisp.amdl.dev/wisp/"

	wispPacketConnect  byte = 0x01
	wispPacketData     byte = 0x02
	wispPacketContinue byte = 0x03
	wispPacketClose    byte = 0x04

	wispStreamTCP byte = 0x01

	wispCloseVoluntary   byte = 0x02
	wispCloseUnexpected  byte = 0x03
	wispCloseInvalid     byte = 0x41
	wispCloseUnreachable byte = 0x42
	wispCloseTimeout     byte = 0x43
	wispCloseBlocked     byte = 0x47

	wispMaxChunkBytes         = 16 << 10
	wispMaxFramePayload       = wispMaxChunkBytes
	wispMaxHostBytes          = 253
	wispDefaultCredits        = 128
	wispIdleCloseDelay        = 15 * time.Second
	wispHandshakeTimout       = 15 * time.Second
	wispReusedTLSProbeTimeout = 5 * time.Second
	wispDialRetryDelay        = 100 * time.Millisecond
)

// WSConn is the minimal binary WebSocket connection interface required by
// WispClient, allowing deterministic unit testing without a browser runtime.
type WSConn interface {
	Send(data []byte) error
	Close() error
}

// WSDialer opens a binary WebSocket to url, delivering incoming binary frames
// to onMessage and terminal closure/error notifications to onClose.
type WSDialer func(ctx context.Context, url string, onMessage func([]byte), onClose func(error)) (WSConn, error)

// WispClient multiplexes outbound TCP connections over a single lazily-opened
// Wisp v1 WebSocket connection, reconnecting automatically on URL change or
// transport closure.
type WispClient struct {
	urlFn          func() string
	dialWS         WSDialer
	idleDelay      time.Duration
	hsTimeout      time.Duration
	reusedTLSProbe time.Duration
	dialRetryDelay time.Duration

	mu      sync.Mutex
	session *wispSession
	dialing chan struct{}
}

// NewWispClient creates a WispClient using urlFn to resolve the active relay
// WebSocket URL and dialWS to open underlying binary WebSockets.
func NewWispClient(urlFn func() string, dialWS WSDialer) *WispClient {
	return &WispClient{
		urlFn:          urlFn,
		dialWS:         dialWS,
		idleDelay:      wispIdleCloseDelay,
		hsTimeout:      wispHandshakeTimout,
		reusedTLSProbe: wispReusedTLSProbeTimeout,
		dialRetryDelay: wispDialRetryDelay,
	}
}

// Reset closes any active WebSocket session so subsequent dials reconnect.
func (c *WispClient) Reset() {
	c.mu.Lock()
	s := c.session
	c.session = nil
	c.mu.Unlock()
	if s != nil {
		s.shutdown(errors.New("wisp: relay reset"))
	}
}

// DialContext opens a multiplexed TCP stream through the Wisp relay to addr
// ("host:port") and returns it as a standard net.Conn.
func (c *WispClient) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, _, _, err := c.dialStream(ctx, network, addr)
	return conn, err
}

// DialTLSContext opens a Wisp TCP stream and completes a client TLS handshake
// inside Go. When reusing a cached WebSocket session, the first handshake uses
// a bounded probe timeout so silently half-open sessions (such as after edge
// isolate eviction or background tab suspension) fail fast, tear down the dead
// session, and retry once over a fresh WebSocket. Fresh sessions also retry
// once on transient transport drops (never on certificate verification errors).
func (c *WispClient) DialTLSContext(ctx context.Context, network, addr string, baseTLS *tls.Config) (net.Conn, error) {
	host, _, err := parseWispTarget(network, addr)
	if err != nil {
		return nil, err
	}
	tlsCfg := cloneWispTLSConfig(baseTLS, host)

	raw, session, reused, err := c.dialStream(ctx, network, addr)
	if err != nil {
		return nil, err
	}

	hsCtx := ctx
	var cancelProbe context.CancelFunc
	if reused && c.reusedTLSProbe > 0 {
		hsCtx, cancelProbe = context.WithTimeout(ctx, c.reusedTLSProbe)
	}
	tlsConn, err := handshakeWispTLS(hsCtx, raw, tlsCfg)
	probeTimedOut := cancelProbe != nil && hsCtx.Err() != nil && ctx.Err() == nil
	if cancelProbe != nil {
		cancelProbe()
	}
	if err == nil {
		return tlsConn, nil
	}
	_ = raw.Close()

	if ctx.Err() != nil {
		return nil, err
	}
	if !(probeTimedOut || shouldRetryHalfOpenTLS(session, err)) {
		return nil, err
	}
	// The cached or newly opened WebSocket died silently or stalled; drop it
	// and reconnect once over a fresh session.
	session.shutdown(err)
	c.dropSession(session)

	raw2, _, _, err2 := c.dialStream(ctx, network, addr)
	if err2 != nil {
		return nil, err2
	}
	tlsConn2, err2 := handshakeWispTLS(ctx, raw2, tlsCfg)
	if err2 != nil {
		_ = raw2.Close()
		return nil, err2
	}
	return tlsConn2, nil
}

func cloneWispTLSConfig(base *tls.Config, host string) *tls.Config {
	var cfg *tls.Config
	if base != nil {
		cfg = base.Clone()
	} else {
		cfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	if len(cfg.NextProtos) == 0 {
		cfg.NextProtos = []string{"h2", "http/1.1"}
	}
	return cfg
}

func handshakeWispTLS(ctx context.Context, raw net.Conn, cfg *tls.Config) (*tls.Conn, error) {
	tc := tls.Client(raw, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	return tc, nil
}

func shouldRetryHalfOpenTLS(session *wispSession, err error) bool {
	if err == nil {
		return false
	}
	if session != nil && session.isClosed() {
		return true
	}
	var te timeoutErr
	if errors.As(err, &te) {
		return true
	}
	return errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, errWispSessionClosed) ||
		errors.Is(err, errWispStreamTimeout) ||
		errors.Is(err, errWispRemoteReset)
}

func parseWispTarget(network, addr string) (string, uint16, error) {
	switch network {
	case "tcp", "tcp4", "tcp6", "":
	default:
		return "", 0, fmt.Errorf("wisp: unsupported network %q", network)
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0, fmt.Errorf("wisp: invalid address %q: %w", addr, err)
	}
	portNum, err := strconv.Atoi(portStr)
	if err != nil || portNum <= 0 || portNum > 65535 {
		return "", 0, fmt.Errorf("wisp: invalid port in %q", addr)
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return "", 0, fmt.Errorf("wisp: empty host in %q", addr)
	}
	if len(host) > wispMaxHostBytes {
		return "", 0, fmt.Errorf("wisp: host too long in %q", addr)
	}
	return host, uint16(portNum), nil
}

func (c *WispClient) dialStream(ctx context.Context, network, addr string) (net.Conn, *wispSession, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, false, err
	}
	host, port, err := parseWispTarget(network, addr)
	if err != nil {
		return nil, nil, false, err
	}

	s, reused, err := c.acquireSession(ctx)
	if err != nil {
		// Retry once on transient initial WebSocket connect/handshake failures
		// (for example waking a background browser tab after an idle close).
		if ctx.Err() != nil || c.dialWS == nil {
			return nil, nil, false, err
		}
		if waitErr := sleepWispContext(ctx, c.dialRetryDelay); waitErr != nil {
			return nil, nil, false, waitErr
		}
		s, reused, err = c.acquireSession(ctx)
		if err != nil {
			return nil, nil, false, err
		}
	}
	conn, err := s.openStream(ctx, host, port)
	if err != nil {
		// If the cached WebSocket died mid-race, retry once on a fresh session.
		if errors.Is(err, errWispSessionClosed) && ctx.Err() == nil {
			c.dropSession(s)
			s2, reused2, err2 := c.acquireSession(ctx)
			if err2 != nil {
				return nil, nil, false, err2
			}
			conn2, err2 := s2.openStream(ctx, host, port)
			return conn2, s2, reused2, err2
		}
		return nil, nil, false, err
	}
	return conn, s, reused, nil
}

func sleepWispContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *WispClient) resolveURL() string {
	if c.urlFn != nil {
		if u := strings.TrimSpace(c.urlFn()); u != "" {
			return u
		}
	}
	return DefaultWispURL
}

func (c *WispClient) dropSession(target *wispSession) {
	c.mu.Lock()
	if c.session == target {
		c.session = nil
	}
	c.mu.Unlock()
}

func (c *WispClient) acquireSession(ctx context.Context) (*wispSession, bool, error) {
	targetURL := c.resolveURL()
	for {
		c.mu.Lock()
		if s := c.session; s != nil {
			if s.url == targetURL && !s.isClosed() {
				s.cancelIdleTimer()
				c.mu.Unlock()
				return s, true, nil
			}
			c.session = nil
			go s.shutdown(errors.New("wisp: relay url changed"))
		}
		if wait := c.dialing; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, false, ctx.Err()
			}
		}
		wait := make(chan struct{})
		c.dialing = wait
		c.mu.Unlock()

		s, err := c.dialSession(ctx, targetURL)

		c.mu.Lock()
		if err == nil {
			c.session = s
		}
		c.dialing = nil
		close(wait)
		c.mu.Unlock()

		if err != nil {
			return nil, false, err
		}
		return s, false, nil
	}
}

func (c *WispClient) dialSession(ctx context.Context, targetURL string) (*wispSession, error) {
	if c.dialWS == nil {
		return nil, errors.New("wisp: websocket dialer unavailable")
	}
	s := &wispSession{
		client:         c,
		url:            targetURL,
		readyCh:        make(chan struct{}),
		initialCredits: wispDefaultCredits,
		streams:        make(map[uint32]*wispStream),
		idleDelay:      c.idleDelay,
	}
	hsCtx := ctx
	var cancel context.CancelFunc
	if c.hsTimeout > 0 {
		hsCtx, cancel = context.WithTimeout(ctx, c.hsTimeout)
		defer cancel()
	}
	ws, err := c.dialWS(hsCtx, targetURL, s.onMessage, s.onClose)
	if err != nil {
		return nil, fmt.Errorf("wisp: connect %s: %w", targetURL, err)
	}
	s.ws = ws

	select {
	case <-s.readyCh:
		if s.isClosed() {
			return nil, fmt.Errorf("wisp: relay closed during handshake: %w", s.closeErr())
		}
		return s, nil
	case <-hsCtx.Done():
		s.shutdown(hsCtx.Err())
		return nil, fmt.Errorf("wisp: handshake timeout (%s): %w", targetURL, hsCtx.Err())
	}
}

var (
	errWispSessionClosed = errors.New("wisp: session closed")
	errWispStreamTimeout = errors.New("wisp: stream timed out at relay")
	errWispRemoteReset   = errors.New("wisp: remote connection reset")
)

type wispSession struct {
	client *WispClient
	url    string
	ws     WSConn

	nextID         atomic.Uint32
	initialCredits uint32
	readyOnce      sync.Once
	readyCh        chan struct{}

	sendMu sync.Mutex

	mu        sync.Mutex
	closed    bool
	err       error
	streams   map[uint32]*wispStream
	idleTimer *time.Timer
	idleDelay time.Duration
}

func (s *wispSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *wispSession) closeErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	return errWispSessionClosed
}

func (s *wispSession) cancelIdleTimer() {
	s.mu.Lock()
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.mu.Unlock()
}

func (s *wispSession) scheduleIdleCloseLocked() {
	if s.closed || len(s.streams) > 0 || s.idleDelay <= 0 {
		return
	}
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	s.idleTimer = time.AfterFunc(s.idleDelay, func() {
		s.mu.Lock()
		empty := !s.closed && len(s.streams) == 0
		s.idleTimer = nil
		s.mu.Unlock()
		if empty {
			s.shutdown(errors.New("wisp: idle close"))
		}
	})
}

func (s *wispSession) sendFrame(typ byte, streamID uint32, payload []byte) error {
	if len(payload) > wispMaxFramePayload {
		return fmt.Errorf("wisp: frame payload too large (%d bytes)", len(payload))
	}
	frame := make([]byte, 5+len(payload))
	frame[0] = typ
	binary.LittleEndian.PutUint32(frame[1:5], streamID)
	copy(frame[5:], payload)

	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.isClosed() || s.ws == nil {
		return errWispSessionClosed
	}
	if err := s.ws.Send(frame); err != nil {
		go s.shutdown(err)
		return err
	}
	return nil
}

func (s *wispSession) openStream(ctx context.Context, host string, port uint16) (*wispStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(host) > wispMaxHostBytes {
		return nil, fmt.Errorf("wisp: host too long (%d bytes)", len(host))
	}
	id := s.nextID.Add(1)
	if id == 0 {
		id = s.nextID.Add(1)
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errWispSessionClosed
	}
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	initCredits := int(s.initialCredits)
	if initCredits <= 0 {
		initCredits = wispDefaultCredits
	}
	st := newWispStream(s, id, host, port, initCredits)
	s.streams[id] = st
	s.mu.Unlock()

	payload := make([]byte, 3+len(host))
	payload[0] = wispStreamTCP
	binary.LittleEndian.PutUint16(payload[1:3], port)
	copy(payload[3:], host)

	if err := s.sendFrame(wispPacketConnect, id, payload); err != nil {
		s.removeStream(id)
		return nil, err
	}
	return st, nil
}

func (s *wispSession) removeStream(id uint32) {
	s.mu.Lock()
	delete(s.streams, id)
	s.scheduleIdleCloseLocked()
	s.mu.Unlock()
}

func (s *wispSession) onMessage(raw []byte) {
	if len(raw) < 5 {
		return
	}
	typ := raw[0]
	streamID := binary.LittleEndian.Uint32(raw[1:5])
	payload := raw[5:]

	switch typ {
	case wispPacketContinue:
		if len(payload) < 4 {
			return
		}
		credits := binary.LittleEndian.Uint32(payload[:4])
		if streamID == 0 {
			if credits > 0 {
				s.initialCredits = credits
			}
			s.readyOnce.Do(func() { close(s.readyCh) })
			return
		}
		s.mu.Lock()
		st := s.streams[streamID]
		s.mu.Unlock()
		if st != nil {
			st.setCredits(int(credits))
		}
	case wispPacketData:
		if streamID == 0 || len(payload) == 0 {
			return
		}
		s.mu.Lock()
		st := s.streams[streamID]
		s.mu.Unlock()
		if st != nil {
			buf := make([]byte, len(payload))
			copy(buf, payload)
			st.pushData(buf)
		}
	case wispPacketClose:
		var reason byte
		if len(payload) > 0 {
			reason = payload[0]
		}
		if streamID == 0 {
			s.shutdown(fmt.Errorf("wisp: relay closed session (reason=0x%02x)", reason))
			return
		}
		s.mu.Lock()
		st := s.streams[streamID]
		delete(s.streams, streamID)
		s.scheduleIdleCloseLocked()
		s.mu.Unlock()
		if st != nil {
			st.remoteClose(reason)
		}
	}
}

func (s *wispSession) onClose(err error) {
	if err == nil {
		err = errWispSessionClosed
	}
	s.shutdown(err)
}

func (s *wispSession) shutdown(err error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if err == nil {
		err = errWispSessionClosed
	}
	s.err = err
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	streams := make([]*wispStream, 0, len(s.streams))
	for id, st := range s.streams {
		streams = append(streams, st)
		delete(s.streams, id)
	}
	ws := s.ws
	s.mu.Unlock()

	s.readyOnce.Do(func() { close(s.readyCh) })
	if s.client != nil {
		s.client.dropSession(s)
	}
	if ws != nil {
		_ = ws.Close()
	}
	for _, st := range streams {
		st.transportClosed(err)
	}
}

type wispAddr string

func (a wispAddr) Network() string { return "tcp" }
func (a wispAddr) String() string  { return string(a) }

type wispStream struct {
	session *wispSession
	id      uint32
	remote  wispAddr

	mu            sync.Mutex
	readBuf       [][]byte
	readClosed    bool
	readErr       error
	readNotify    chan struct{}
	writeClosed   bool
	writeErr      error
	credits       int
	creditNotify  chan struct{}
	readDeadline  time.Time
	writeDeadline time.Time
	deadlineBump  chan struct{}
	closeSent     bool
}

func newWispStream(s *wispSession, id uint32, host string, port uint16, initialCredits int) *wispStream {
	return &wispStream{
		session:      s,
		id:           id,
		remote:       wispAddr(net.JoinHostPort(host, strconv.Itoa(int(port)))),
		readNotify:   make(chan struct{}, 1),
		credits:      initialCredits,
		creditNotify: make(chan struct{}, 1),
		deadlineBump: make(chan struct{}, 1),
	}
}

func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (st *wispStream) pushData(chunk []byte) {
	st.mu.Lock()
	if !st.readClosed {
		st.readBuf = append(st.readBuf, chunk)
		notify(st.readNotify)
	}
	st.mu.Unlock()
}

func (st *wispStream) setCredits(credits int) {
	st.mu.Lock()
	st.credits = credits
	notify(st.creditNotify)
	st.mu.Unlock()
}

func (st *wispStream) remoteClose(reason byte) {
	st.mu.Lock()
	if !st.readClosed {
		st.readClosed = true
		st.readErr = closeReasonErr(reason)
		notify(st.readNotify)
	}
	if !st.writeClosed {
		st.writeClosed = true
		if reason != wispCloseVoluntary {
			st.writeErr = closeReasonErr(reason)
		} else {
			st.writeErr = net.ErrClosed
		}
		notify(st.creditNotify)
	}
	st.closeSent = true
	st.mu.Unlock()
}

func (st *wispStream) transportClosed(err error) {
	st.mu.Lock()
	if !st.readClosed {
		st.readClosed = true
		if err != nil {
			st.readErr = err
		} else {
			st.readErr = io.EOF
		}
		notify(st.readNotify)
	}
	if !st.writeClosed {
		st.writeClosed = true
		if err != nil {
			st.writeErr = err
		} else {
			st.writeErr = net.ErrClosed
		}
		notify(st.creditNotify)
	}
	st.closeSent = true
	st.mu.Unlock()
}

func closeReasonErr(reason byte) error {
	switch reason {
	case 0, wispCloseVoluntary:
		return io.EOF
	case wispCloseBlocked:
		return errors.New("wisp: destination blocked or rate limited by relay")
	case wispCloseUnreachable:
		return errors.New("wisp: destination unreachable")
	case wispCloseTimeout:
		return errWispStreamTimeout
	case wispCloseInvalid:
		return errors.New("wisp: invalid stream request")
	case wispCloseUnexpected:
		return errWispRemoteReset
	default:
		return fmt.Errorf("wisp: stream closed (reason=0x%02x)", reason)
	}
}

func (st *wispStream) Read(p []byte) (int, error) {
	for {
		st.mu.Lock()
		if len(st.readBuf) > 0 {
			head := st.readBuf[0]
			n := copy(p, head)
			if n == len(head) {
				st.readBuf[0] = nil // Don't pin consumed frames in the queue's backing array.
				st.readBuf = st.readBuf[1:]
			} else {
				st.readBuf[0] = head[n:]
			}
			st.mu.Unlock()
			return n, nil
		}
		if st.readClosed {
			err := st.readErr
			st.mu.Unlock()
			if err == nil {
				return 0, io.EOF
			}
			return 0, err
		}
		dl := st.readDeadline
		st.mu.Unlock()

		var timer *time.Timer
		var timerCh <-chan time.Time
		if !dl.IsZero() {
			wait := time.Until(dl)
			if wait <= 0 {
				return 0, timeoutErr{}
			}
			timer = time.NewTimer(wait)
			timerCh = timer.C
		}
		select {
		case <-st.readNotify:
		case <-st.deadlineBump:
		case <-timerCh:
			return 0, timeoutErr{}
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (st *wispStream) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > wispMaxChunkBytes {
			chunk = p[:wispMaxChunkBytes]
		}
		if err := st.consumeCredit(); err != nil {
			return written, err
		}
		if err := st.session.sendFrame(wispPacketData, st.id, chunk); err != nil {
			return written, err
		}
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

func (st *wispStream) consumeCredit() error {
	for {
		st.mu.Lock()
		if st.writeClosed {
			err := st.writeErr
			st.mu.Unlock()
			if err == nil {
				return net.ErrClosed
			}
			return err
		}
		if st.credits > 0 {
			st.credits--
			st.mu.Unlock()
			return nil
		}
		dl := st.writeDeadline
		st.mu.Unlock()

		var timer *time.Timer
		var timerCh <-chan time.Time
		if !dl.IsZero() {
			wait := time.Until(dl)
			if wait <= 0 {
				return timeoutErr{}
			}
			timer = time.NewTimer(wait)
			timerCh = timer.C
		}
		select {
		case <-st.creditNotify:
		case <-st.deadlineBump:
		case <-timerCh:
			return timeoutErr{}
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (st *wispStream) Close() error {
	st.mu.Lock()
	sendClose := !st.closeSent
	st.closeSent = true
	if !st.readClosed {
		st.readClosed = true
		st.readErr = net.ErrClosed
		notify(st.readNotify)
	}
	if !st.writeClosed {
		st.writeClosed = true
		st.writeErr = net.ErrClosed
		notify(st.creditNotify)
	}
	st.mu.Unlock()

	st.session.removeStream(st.id)
	if sendClose {
		_ = st.session.sendFrame(wispPacketClose, st.id, []byte{wispCloseVoluntary})
	}
	return nil
}

func (st *wispStream) LocalAddr() net.Addr  { return wispAddr("browser:0") }
func (st *wispStream) RemoteAddr() net.Addr { return st.remote }

func (st *wispStream) SetDeadline(t time.Time) error {
	st.mu.Lock()
	st.readDeadline = t
	st.writeDeadline = t
	notify(st.deadlineBump)
	st.mu.Unlock()
	return nil
}

func (st *wispStream) SetReadDeadline(t time.Time) error {
	st.mu.Lock()
	st.readDeadline = t
	notify(st.deadlineBump)
	st.mu.Unlock()
	return nil
}

func (st *wispStream) SetWriteDeadline(t time.Time) error {
	st.mu.Lock()
	st.writeDeadline = t
	notify(st.deadlineBump)
	st.mu.Unlock()
	return nil
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "wisp: i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }
