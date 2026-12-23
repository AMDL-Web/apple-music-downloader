package browsernet

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeWispServer struct {
	mu       sync.Mutex
	onClient func([]byte)
	onClose  func(error)
	received [][]byte
	closed   bool
	onFrame  func(typ byte, streamID uint32, payload []byte, reply func(byte, uint32, []byte))
}

func (f *fakeWispServer) sendToClient(typ byte, streamID uint32, payload []byte) {
	frame := make([]byte, 5+len(payload))
	frame[0] = typ
	binary.LittleEndian.PutUint32(frame[1:5], streamID)
	copy(frame[5:], payload)
	f.onClient(frame)
}

func (f *fakeWispServer) Send(data []byte) error {
	cp := append([]byte(nil), data...)
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return io.ErrClosedPipe
	}
	f.received = append(f.received, cp)
	handler := f.onFrame
	f.mu.Unlock()

	if handler != nil && len(cp) >= 5 {
		typ := cp[0]
		streamID := binary.LittleEndian.Uint32(cp[1:5])
		handler(typ, streamID, cp[5:], f.sendToClient)
	}
	return nil
}

func (f *fakeWispServer) Close() error {
	f.mu.Lock()
	if !f.closed {
		f.closed = true
		cb := f.onClose
		f.mu.Unlock()
		if cb != nil {
			cb(io.EOF)
		}
		return nil
	}
	f.mu.Unlock()
	return nil
}

func TestWispReadReleasesConsumedFrames(t *testing.T) {
	t.Parallel()
	st := newWispStream(nil, 1, "example.invalid", 443, 1)
	st.pushData([]byte("abc"))
	st.pushData([]byte("def"))
	// A long-lived stream keeps this backing array even after reslicing.
	frames := st.readBuf
	st.remoteClose(wispCloseVoluntary)
	var prefix [2]byte
	if _, err := io.ReadFull(st, prefix[:]); err != nil || string(prefix[:]) != "ab" {
		t.Fatalf("partial read: %q, %v", prefix, err)
	}
	if b, err := io.ReadAll(st); err != nil || string(b) != "cdef" {
		t.Fatalf("drain after remote close: %q, %v", b, err)
	}
	for i, frame := range frames {
		if frame != nil {
			t.Fatalf("read queue still pins consumed frame %d", i)
		}
	}
}

func TestWispClientMultiplexAndFlowControl(t *testing.T) {
	t.Parallel()

	var (
		mu          sync.Mutex
		connectHost string
		connectPort uint16
	)
	srv := &fakeWispServer{
		onFrame: func(typ byte, streamID uint32, payload []byte, reply func(byte, uint32, []byte)) {
			switch typ {
			case wispPacketConnect:
				mu.Lock()
				connectPort = binary.LittleEndian.Uint16(payload[1:3])
				connectHost = string(payload[3:])
				mu.Unlock()
			case wispPacketData:
				// Echo back and replenish credits.
				reply(wispPacketData, streamID, payload)
				var c [4]byte
				binary.LittleEndian.PutUint32(c[:], 2)
				reply(wispPacketContinue, streamID, c[:])
			}
		},
	}

	client := NewWispClient(
		func() string { return "wss://wisp.test/wisp/" },
		func(_ context.Context, _ string, onMsg func([]byte), onClose func(error)) (WSConn, error) {
			srv.onClient = onMsg
			srv.onClose = onClose
			// Emit initial server CONTINUE frame with small credit window (2) to exercise flow control.
			go func() {
				var c [4]byte
				binary.LittleEndian.PutUint32(c[:], 2)
				srv.sendToClient(wispPacketContinue, 0, c[:])
			}()
			return srv, nil
		},
	)
	client.idleDelay = 5 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := client.DialContext(ctx, "tcp", "amp-api.music.apple.com:443")
	if err != nil {
		t.Fatalf("DialContext: %v", err)
	}
	defer conn.Close()

	// Send 40 KiB (> 2 chunks of 16 KiB) to verify chunking + CONTINUE replenishment.
	want := bytes.Repeat([]byte("AMDL-WISP-DATA!!"), 2560)
	errCh := make(chan error, 1)
	go func() {
		_, werr := conn.Write(want)
		errCh <- werr
	}()

	got := make([]byte, len(want))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("ReadFull: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("echoed payload mismatch")
	}

	mu.Lock()
	gotHost, gotPort := connectHost, connectPort
	mu.Unlock()
	if gotHost != "amp-api.music.apple.com" || gotPort != 443 {
		t.Fatalf("connect target = %s:%d, want amp-api.music.apple.com:443", gotHost, gotPort)
	}
}

func TestWispClientBlockedCloseReturnsError(t *testing.T) {
	t.Parallel()

	srv := &fakeWispServer{
		onFrame: func(typ byte, streamID uint32, _ []byte, reply func(byte, uint32, []byte)) {
			if typ == wispPacketConnect {
				reply(wispPacketClose, streamID, []byte{wispCloseBlocked})
			}
		},
	}
	client := NewWispClient(
		func() string { return "wss://wisp.test/wisp/" },
		func(_ context.Context, _ string, onMsg func([]byte), onClose func(error)) (WSConn, error) {
			srv.onClient = onMsg
			srv.onClose = onClose
			go func() {
				var c [4]byte
				binary.LittleEndian.PutUint32(c[:], 16)
				srv.sendToClient(wispPacketContinue, 0, c[:])
			}()
			return srv, nil
		},
	)
	conn, err := client.DialContext(context.Background(), "tcp", "blocked.example:443")
	if err != nil {
		t.Fatalf("DialContext: %v", err)
	}
	defer conn.Close()

	var buf [16]byte
	if _, err := conn.Read(buf[:]); err == nil || err == io.EOF {
		t.Fatalf("Read err = %v, want non-EOF blocked error", err)
	}
}

func TestWispBoundsRejectOversizedHostAndPayload(t *testing.T) {
	t.Parallel()

	client := NewWispClient(
		func() string { return "wss://wisp.test/wisp/" },
		func(_ context.Context, _ string, _ func([]byte), _ func(error)) (WSConn, error) {
			t.Fatal("dialWS should not be called for invalid oversized host")
			return nil, nil
		},
	)
	longHost := strings.Repeat("a", wispMaxHostBytes+1)
	if _, err := client.DialContext(context.Background(), "tcp", longHost+":443"); err == nil {
		t.Fatal("DialContext accepted oversized host, want error")
	}

	s := &wispSession{ws: &fakeWispServer{}}
	if err := s.sendFrame(wispPacketData, 1, make([]byte, wispMaxFramePayload+1)); err == nil {
		t.Fatal("sendFrame accepted oversized payload, want error")
	}
}

func TestWispClientDialTLSRetriesHalfOpenSession(t *testing.T) {
	t.Parallel()

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer tlsSrv.Close()

	pool := x509.NewCertPool()
	pool.AddCert(tlsSrv.Certificate())
	tlsAddr := strings.TrimPrefix(tlsSrv.URL, "https://")

	var wsDials atomic.Int32
	var firstConnStreams atomic.Int32

	bridgeStream := func(srv *fakeWispServer, streamID uint32, targetAddr string) net.Conn {
		raw, err := net.Dial("tcp", targetAddr)
		if err != nil {
			srv.sendToClient(wispPacketClose, streamID, []byte{wispCloseUnreachable})
			return nil
		}
		go func() {
			defer raw.Close()
			buf := make([]byte, 8192)
			for {
				n, rerr := raw.Read(buf)
				if n > 0 {
					srv.sendToClient(wispPacketData, streamID, buf[:n])
				}
				if rerr != nil {
					srv.sendToClient(wispPacketClose, streamID, []byte{wispCloseVoluntary})
					return
				}
			}
		}()
		return raw
	}

	client := NewWispClient(
		func() string { return "wss://wisp.test/wisp/" },
		func(_ context.Context, _ string, onMsg func([]byte), onClose func(error)) (WSConn, error) {
			dialNum := wsDials.Add(1)
			var (
				mu     sync.Mutex
				upConn = map[uint32]net.Conn{}
			)
			var srv *fakeWispServer
			srv = &fakeWispServer{
				onClient: onMsg,
				onClose:  onClose,
				onFrame: func(typ byte, streamID uint32, payload []byte, _ func(byte, uint32, []byte)) {
					switch typ {
					case wispPacketConnect:
						// First WebSocket works for stream 1, then silently dies when reused for stream 2
						// (modeling an edge isolate eviction of an idle WebSocket).
						if dialNum == 1 && firstConnStreams.Add(1) == 2 {
							go srv.Close()
							return
						}
						if raw := bridgeStream(srv, streamID, tlsAddr); raw != nil {
							mu.Lock()
							upConn[streamID] = raw
							mu.Unlock()
						}
					case wispPacketData:
						mu.Lock()
						raw := upConn[streamID]
						mu.Unlock()
						if raw != nil {
							_, _ = raw.Write(payload)
						}
					case wispPacketClose:
						mu.Lock()
						raw := upConn[streamID]
						delete(upConn, streamID)
						mu.Unlock()
						if raw != nil {
							_ = raw.Close()
						}
					}
				},
			}
			go func() {
				var c [4]byte
				binary.LittleEndian.PutUint32(c[:], 32)
				srv.sendToClient(wispPacketContinue, 0, c[:])
			}()
			return srv, nil
		},
	)
	client.idleDelay = 5 * time.Second

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	baseTLS := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}

	// Stream 1 warms and caches WebSocket session #1.
	c1, err := client.DialTLSContext(ctx, "tcp", tlsAddr, baseTLS)
	if err != nil {
		t.Fatalf("first DialTLSContext: %v", err)
	}
	_ = c1.Close()
	if got := wsDials.Load(); got != 1 {
		t.Fatalf("wsDials after first dial = %d, want 1", got)
	}

	// Stream 2 reuses session #1, hits half-open closure during TLS handshake,
	// and must transparently reconnect on session #2 and succeed.
	c2, err := client.DialTLSContext(ctx, "tcp", tlsAddr, baseTLS)
	if err != nil {
		t.Fatalf("second DialTLSContext after half-open session: %v", err)
	}
	_ = c2.Close()
	if got := wsDials.Load(); got != 2 {
		t.Fatalf("wsDials after half-open retry = %d, want 2", got)
	}

	// Real certificate verification errors on a live session must not trigger a retry.
	badTLS := &tls.Config{RootCAs: x509.NewCertPool(), MinVersion: tls.VersionTLS12}
	if _, err := client.DialTLSContext(ctx, "tcp", tlsAddr, badTLS); err == nil {
		t.Fatal("expected certificate verification error")
	}
	if got := wsDials.Load(); got != 2 {
		t.Fatalf("wsDials after cert error = %d, want 2 (no retry)", got)
	}
}

func TestWispClientDialTLSRetriesSilentlyStalledHalfOpenSession(t *testing.T) {
	t.Parallel()

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer tlsSrv.Close()

	pool := x509.NewCertPool()
	pool.AddCert(tlsSrv.Certificate())
	tlsAddr := strings.TrimPrefix(tlsSrv.URL, "https://")

	var wsDials atomic.Int32
	var firstConnStreams atomic.Int32
	var firstClosed atomic.Bool

	client := NewWispClient(
		func() string { return "wss://wisp.test/wisp/" },
		func(_ context.Context, _ string, onMsg func([]byte), onClose func(error)) (WSConn, error) {
			dialNum := wsDials.Add(1)
			var (
				mu     sync.Mutex
				upConn = map[uint32]net.Conn{}
			)
			var srv *fakeWispServer
			srv = &fakeWispServer{
				onClient: onMsg,
				onClose: func(err error) {
					if dialNum == 1 {
						firstClosed.Store(true)
					}
					onClose(err)
				},
				onFrame: func(typ byte, streamID uint32, payload []byte, _ func(byte, uint32, []byte)) {
					switch typ {
					case wispPacketConnect:
						// Model a silently blackholed half-open WebSocket: stream 2
						// receives neither ServerHello nor a WebSocket close event.
						if dialNum == 1 && firstConnStreams.Add(1) == 2 {
							return
						}
						raw, err := net.Dial("tcp", tlsAddr)
						if err != nil {
							srv.sendToClient(wispPacketClose, streamID, []byte{wispCloseUnreachable})
							return
						}
						mu.Lock()
						upConn[streamID] = raw
						mu.Unlock()
						go func() {
							defer raw.Close()
							buf := make([]byte, 8192)
							for {
								n, rerr := raw.Read(buf)
								if n > 0 {
									srv.sendToClient(wispPacketData, streamID, buf[:n])
								}
								if rerr != nil {
									srv.sendToClient(wispPacketClose, streamID, []byte{wispCloseVoluntary})
									return
								}
							}
						}()
					case wispPacketData:
						mu.Lock()
						raw := upConn[streamID]
						mu.Unlock()
						if raw != nil {
							_, _ = raw.Write(payload)
						}
					case wispPacketClose:
						mu.Lock()
						raw := upConn[streamID]
						delete(upConn, streamID)
						mu.Unlock()
						if raw != nil {
							_ = raw.Close()
						}
					}
				},
			}
			go func() {
				var c [4]byte
				binary.LittleEndian.PutUint32(c[:], 32)
				srv.sendToClient(wispPacketContinue, 0, c[:])
			}()
			return srv, nil
		},
	)
	client.idleDelay = 5 * time.Second
	client.reusedTLSProbe = 80 * time.Millisecond
	client.dialRetryDelay = time.Millisecond

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	baseTLS := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	c1, err := client.DialTLSContext(ctx, "tcp", tlsAddr, baseTLS)
	if err != nil {
		t.Fatalf("first DialTLSContext: %v", err)
	}
	_ = c1.Close()

	// Stream 2 reuses session #1, stalls silently past reusedTLSProbe, must evict
	// session #1, and succeed on session #2 well before parent ctx expires.
	c2, err := client.DialTLSContext(ctx, "tcp", tlsAddr, baseTLS)
	if err != nil {
		t.Fatalf("second DialTLSContext after silent stall: %v", err)
	}
	_ = c2.Close()

	if got := wsDials.Load(); got != 2 {
		t.Fatalf("wsDials = %d, want 2", got)
	}
	if !firstClosed.Load() {
		t.Fatal("stalled half-open session #1 was not closed and evicted")
	}
}

func TestWispClientRetriesTransientInitialConnectError(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	client := NewWispClient(
		func() string { return "wss://wisp.test/wisp/" },
		func(_ context.Context, _ string, onMsg func([]byte), onClose func(error)) (WSConn, error) {
			if dials.Add(1) == 1 {
				return nil, io.ErrUnexpectedEOF
			}
			srv := &fakeWispServer{onClient: onMsg, onClose: onClose}
			go func() {
				var c [4]byte
				binary.LittleEndian.PutUint32(c[:], 16)
				srv.sendToClient(wispPacketContinue, 0, c[:])
			}()
			return srv, nil
		},
	)
	client.dialRetryDelay = time.Millisecond

	conn, err := client.DialContext(t.Context(), "tcp", "amp-api.music.apple.com:443")
	if err != nil {
		t.Fatalf("DialContext after transient first connect error: %v", err)
	}
	_ = conn.Close()
	if got := dials.Load(); got != 2 {
		t.Fatalf("dials = %d, want 2", got)
	}
}
