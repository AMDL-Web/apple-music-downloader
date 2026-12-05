package wrapper

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"
)

// wrapperLiteThreads is the HTTP thread pool of wrapper-lite
// (CPPHTTPLIB_THREAD_POOL_COUNT in its lite_main.cpp).
const wrapperLiteThreads = 8

// threadListener serves connections the way wrapper-lite does: a fixed number
// of threads, each holding one connection until the client closes it or it
// idles out, so a connection beyond them is not accepted, and its request not
// read, until a thread is free.
type threadListener struct {
	net.Listener
	threads chan struct{}
	done    chan struct{}
	close   sync.Once
	open    atomic.Int32
	peak    atomic.Int32
}

func newThreadListener(t *testing.T, threads int) *threadListener {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return &threadListener{Listener: inner, threads: make(chan struct{}, threads), done: make(chan struct{})}
}

func (l *threadListener) Accept() (net.Conn, error) {
	select {
	case l.threads <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.threads
		return nil, err
	}
	n := l.open.Add(1)
	for {
		p := l.peak.Load()
		if n <= p || l.peak.CompareAndSwap(p, n) {
			break
		}
	}
	return &threadConn{Conn: conn, release: sync.OnceFunc(func() {
		l.open.Add(-1)
		<-l.threads
	})}, nil
}

func (l *threadListener) Close() error {
	l.close.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type threadConn struct {
	net.Conn
	release func()
}

func (c *threadConn) Close() error {
	c.release()
	return c.Conn.Close()
}

func newThreadedClient(t *testing.T, threads int, handler http.Handler) (*Client, *threadListener) {
	t.Helper()
	listener := newThreadListener(t, threads)
	srv := httptest.NewUnstartedServer(handler)
	srv.Listener = listener
	srv.Config.IdleTimeout = 30 * time.Second
	srv.Start()
	t.Cleanup(srv.Close)
	c, err := NewClient(config.WrapperConfig{Address: srv.URL, TimeoutSeconds: 3}, WithTemplateParser(parseXOR))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, listener
}

// An album's tracks ask for their lyrics at once. Every connection the client
// opens holds one of wrapper-lite's threads until it idles out, so a client
// that opened one per request would leave the requests past the eighth unread
// until their timeout.
func TestLyricsBurstFitsWrapperLiteThreads(t *testing.T) {
	t.Parallel()
	c, listener := newThreadedClient(t, wrapperLiteThreads, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		writeReply(w, 0, "SUCCESS", map[string]any{"lyrics": "doc " + r.URL.Query().Get("adamId")})
	}))

	start := time.Now()
	var tracks sync.WaitGroup
	for i := range 13 {
		tracks.Go(func() {
			id := fmt.Sprint(i)
			got, err := c.Lyrics(context.Background(), id, LyricsRequestOptions{Syllable: true})
			if err != nil {
				t.Errorf("track %s: %v", id, err)
			} else if got != "doc "+id {
				t.Errorf("track %s lyrics = %q", id, got)
			}
		})
	}
	tracks.Wait()
	if peak := listener.peak.Load(); peak >= wrapperLiteThreads {
		t.Errorf("client held %d connections at once; wrapper-lite reads only %d, so none is left for another client", peak, wrapperLiteThreads)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("13 lyrics requests took %s", elapsed)
	}
}
