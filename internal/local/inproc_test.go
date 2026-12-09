package local

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"amdl/internal/client"
)

func TestInprocTransportRequestNormalizationAndHeaderIsolation(t *testing.T) {
	t.Parallel()

	rt := &inprocTransport{}
	var gotRemote, gotHost, gotURI string
	var gotNonNilBody bool
	rt.set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRemote = r.RemoteAddr
		gotHost = r.Host
		gotURI = r.RequestURI
		gotNonNilBody = r.Body != nil
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read nil body: %v", err)
		}
		if len(raw) != 0 {
			t.Errorf("unexpected body %q", raw)
		}
		w.Header().Set("X-Test", "before")
		w.WriteHeader(http.StatusCreated)
		// Mutating headers after WriteHeader must not race with or alter the
		// snapshot returned to the client.
		w.Header().Set("X-Test", "after")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://inproc.invalid/api/v1/test?a=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated || string(body) != `{"ok":true}` {
		t.Fatalf("response = %d %q, want 201 {\"ok\":true}", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Test") != "before" {
		t.Fatalf("X-Test = %q, want before", resp.Header.Get("X-Test"))
	}
	if !gotNonNilBody || gotRemote != "127.0.0.1:0" || gotHost != "inproc.invalid" || gotURI != "/api/v1/test?a=1" {
		t.Fatalf("server saw body=%v remote=%q host=%q uri=%q", gotNonNilBody, gotRemote, gotHost, gotURI)
	}
}

func TestInprocTransportBodyCloseCancelsStreamImmediately(t *testing.T) {
	t.Parallel()

	rt := &inprocTransport{}
	handlerExited := make(chan error, 1)
	rt.set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		rc := http.NewResponseController(w)
		if err := rc.Flush(); err != nil {
			handlerExited <- err
			return
		}
		<-r.Context().Done()
		// FlushError must also report the disconnection after body close.
		handlerExited <- rc.Flush()
	}))

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://inproc.invalid/api/v1/downloads/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case flushErr := <-handlerExited:
		if flushErr == nil {
			t.Fatal("FlushError returned nil after client closed body")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not observe cancellation promptly after resp.Body.Close")
	}
}

func TestInprocTransportPanicIsolation(t *testing.T) {
	t.Parallel()

	t.Run("before WriteHeader", func(t *testing.T) {
		t.Parallel()
		rt := &inprocTransport{}
		rt.set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			panic("boom before header")
		}))
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://inproc.invalid/api/v1/health", nil)
		resp, err := rt.RoundTrip(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected error from panicking handler before WriteHeader")
		}
		if !strings.Contains(err.Error(), "boom before header") {
			t.Fatalf("err = %v, want panic message", err)
		}
	})

	t.Run("ErrAbortHandler before WriteHeader", func(t *testing.T) {
		t.Parallel()
		rt := &inprocTransport{}
		rt.set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			panic(http.ErrAbortHandler)
		}))
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://inproc.invalid/api/v1/health", nil)
		resp, err := rt.RoundTrip(req)
		if !errors.Is(err, http.ErrAbortHandler) {
			if resp != nil {
				_ = resp.Body.Close()
			}
			t.Fatalf("err = %v, want http.ErrAbortHandler", err)
		}
	})

	t.Run("after WriteHeader surfaces read error", func(t *testing.T) {
		t.Parallel()
		rt := &inprocTransport{}
		rt.set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("partial"))
			panic("boom mid-stream")
		}))
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://inproc.invalid/api/v1/downloads/events", nil)
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip = %v, want 200 response before stream panic", err)
		}
		defer resp.Body.Close()
		_, readErr := io.ReadAll(resp.Body)
		if readErr == nil || !strings.Contains(readErr.Error(), "boom mid-stream") {
			t.Fatalf("ReadAll err = %v, want panic error rather than clean EOF", readErr)
		}
	})
}

func TestInprocTransportClosedSlotAndConcurrentSwaps(t *testing.T) {
	t.Parallel()

	rt := &inprocTransport{}
	bodyClosed := false
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://inproc.invalid/api/v1/test", closeSpy{onClose: func() { bodyClosed = true }})
	if _, err := rt.RoundTrip(req); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("nil slot err = %v, want net.ErrClosed", err)
	}
	if !bodyClosed {
		t.Fatal("RoundTrip did not close request body when slot was nil")
	}

	h1 := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("one")) })
	h2 := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("two")) })
	rt.set(h1)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 40 {
				r, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://inproc.invalid/api/v1/ping", nil)
				resp, err := rt.RoundTrip(r)
				if err != nil {
					if !errors.Is(err, net.ErrClosed) {
						t.Errorf("unexpected error: %v", err)
					}
					continue
				}
				_, _ = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}
		}()
	}
	for i := range 30 {
		switch i % 3 {
		case 0:
			rt.set(nil)
		case 1:
			rt.set(h1)
		case 2:
			rt.set(h2)
		}
	}
	rt.set(h2)
	wg.Wait()

	req2, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://inproc.invalid/api/v1/ping", nil)
	resp, err := rt.RoundTrip(req2)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(raw) != "two" {
		t.Fatalf("body after swap = %q, want two", raw)
	}
}

type closeSpy struct {
	onClose func()
}

func (closeSpy) Read([]byte) (int, error) { return 0, io.EOF }
func (c closeSpy) Close() error {
	c.onClose()
	return nil
}

func TestRunningTransportWorksAcrossRestartAndSharesLoopback(t *testing.T) {
	t.Parallel()

	d := tempDirs(t)
	r, err := Backend{Dirs: d}.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := r.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
	}()

	// External clients still discover and reach the loopback TCP listener.
	if u, ok := Find(context.Background(), d); !ok || u != r.Base {
		t.Fatalf("Find = %q, %v; want %s", u, ok, r.Base)
	}

	// Using an unresolvable host proves every call stays in-process (zero TCP).
	c, err := client.NewWith("http://inproc.invalid", r.Transport())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	h, err := c.Health(ctx)
	if err != nil || h.Status != "ok" {
		t.Fatalf("Health via inproc = %+v, %v", h, err)
	}

	// Open an in-process SSE stream so we verify restart ends it promptly.
	streamOpened := make(chan struct{})
	streamDone := make(chan error, 1)
	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	go func() {
		_, err := c.Stream(streamCtx, "/api/v1/downloads/events", "0", func() {
			close(streamOpened)
		}, func(client.Event) {})
		streamDone <- err
	}()
	select {
	case <-streamOpened:
	case err := <-streamDone:
		t.Fatalf("SSE stream ended before opening: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("in-process SSE stream did not open")
	}

	// Save a restart-required key and trigger POST /api/v1/system/restart
	// through the same in-process client.
	if _, err := c.Call(ctx, http.MethodPut, "/api/v1/config", nil, map[string]any{
		"logging": map[string]any{"buffer_size": 321},
	}); err != nil {
		t.Fatalf("PUT /config: %v", err)
	}
	if _, err := c.Call(ctx, http.MethodPost, "/api/v1/system/restart", nil, nil); err != nil {
		t.Fatalf("POST /system/restart: %v", err)
	}

	select {
	case <-streamDone:
	case <-time.After(10 * time.Second):
		t.Fatal("in-process SSE stream did not end on restart")
	}

	// Wait for the restarted handler to swap into the same Transport and report
	// the new startup buffer_size.
	deadline := time.Now().Add(20 * time.Second)
	for {
		raw, err := c.Call(ctx, http.MethodGet, "/api/v1/system", nil, nil)
		if err == nil {
			var sys struct {
				Startup struct {
					LogBufferSize int `json:"log_buffer_size"`
				} `json:"startup"`
			}
			if json.Unmarshal(raw, &sys) == nil && sys.Startup.LogBufferSize == 321 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("restarted in-process backend did not apply log_buffer_size=321 (last err=%v)", err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// After Stop, the in-process transport reports net.ErrClosed cleanly.
	if err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := c.Health(ctx); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Health after Stop = %v, want net.ErrClosed", err)
	}
}
