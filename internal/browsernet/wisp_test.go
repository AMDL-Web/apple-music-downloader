package browsernet

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"strings"
	"sync"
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
