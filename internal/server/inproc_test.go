package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestInprocGateDrainsInFlightBeforeBaseCancel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testInprocGateDrainsInFlightBeforeBaseCancel)
}

func testInprocGateDrainsInFlightBeforeBaseCancel(t *testing.T) {

	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()

	entered := make(chan struct{})
	release := make(chan struct{})
	var active sync.WaitGroup
	gate := &inprocGate{
		baseCtx: baseCtx,
		active:  &active,
		handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			select {
			case <-release:
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}),
	}

	reqDone := make(chan bool, 1)
	rec := httptest.NewRecorder()
	go func() {
		reqDone <- gate.TryServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	}()
	<-entered

	// Closing the gate rejects new requests without cancelling the in-flight one.
	gate.close()
	if gate.TryServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)) {
		t.Fatal("TryServeHTTP succeeded after close")
	}

	waitDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		waitDone <- gate.wait(ctx)
	}()

	synctest.Wait()
	select {
	case err := <-waitDone:
		t.Fatalf("wait returned before in-flight handler finished: %v", err)
	default:
	}

	close(release)
	if !<-reqDone {
		t.Fatal("in-flight TryServeHTTP returned false")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if err := <-waitDone; err != nil {
		t.Fatalf("wait = %v, want nil", err)
	}
}

func TestInprocGateCancelsStuckHandlerWithBaseContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testInprocGateCancelsStuckHandlerWithBaseContext)
}

func testInprocGateCancelsStuckHandlerWithBaseContext(t *testing.T) {

	baseCtx, cancelBase := context.WithCancel(context.Background())
	entered := make(chan struct{})
	var active sync.WaitGroup
	gate := &inprocGate{
		baseCtx: baseCtx,
		active:  &active,
		handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-r.Context().Done()
		}),
	}

	reqDone := make(chan struct{})
	go func() {
		gate.TryServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/downloads", nil))
		close(reqDone)
	}()
	<-entered

	gate.close()
	shortCtx, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()
	if err := gate.wait(shortCtx); err != context.DeadlineExceeded {
		t.Fatalf("wait with blocked handler = %v, want deadline exceeded", err)
	}

	cancelBase()
	select {
	case <-reqDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stuck in-process handler did not exit after base context cancellation")
	}

	done := make(chan struct{})
	go func() {
		active.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("activeHTTPHandlers WaitGroup did not drain")
	}
}

func TestRunOnHandlerEndsInProcessStreamsAtShutdown(t *testing.T) {
	t.Parallel()

	opts := newRunEnv(t, "")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	opts.Listener = ln

	var (
		handlerCh = make(chan http.Handler, 4)
		nilSeen   atomic.Bool
	)
	opts.OnHandler = func(h http.Handler) {
		if h == nil {
			nilSeen.Store(true)
			return
		}
		handlerCh <- h
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- Run(ctx, opts) }()

	var h http.Handler
	select {
	case h = <-handlerCh:
	case err := <-runDone:
		t.Fatalf("Run exited before publishing handler: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for OnHandler")
	}

	// Open an SSE stream directly against the in-process handler.
	pr, pw := io.Pipe()
	sw := &pipeResponseWriter{header: make(http.Header), pw: pw, head: make(chan int, 1)}
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		defer pw.Close()
		h.ServeHTTP(sw, httptest.NewRequest(http.MethodGet, "/api/v1/downloads/events", nil))
	}()

	select {
	case code := <-sw.head:
		if code != http.StatusOK {
			t.Fatalf("stream status = %d, want 200", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-process SSE stream did not send headers")
	}

	drainErr := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(pr)
		drainErr <- err
	}()

	started := time.Now()
	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run() = %v, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if took := time.Since(started); took >= httpDrainTimeout {
		t.Fatalf("shutdown with open in-process SSE stream took %v, want < %v", took, httpDrainTimeout)
	}
	if !nilSeen.Load() {
		t.Fatal("OnHandler(nil) was not called on shutdown")
	}
	<-streamDone
	if err := <-drainErr; err != nil {
		t.Fatalf("stream read error: %v", err)
	}
}

func TestRunInProcOnlyServesWithoutTCPListener(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	opts := Options{
		LocalMode:         true,
		InProcOnly:        true,
		DatabasePath:      dir + "/amdl.db",
		LocalDownloadsDir: dir + "/music",
		LocalTempDir:      dir + "/temp",
		LogOutput:         io.Discard,
	}
	handlerCh := make(chan http.Handler, 2)
	opts.OnHandler = func(h http.Handler) {
		if h != nil {
			handlerCh <- h
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- Run(ctx, opts) }()

	var h http.Handler
	select {
	case h = <-handlerCh:
	case err := <-runDone:
		t.Fatalf("Run exited early: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for InProcOnly handler")
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/system status = %d, want 200", rec.Code)
	}

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run() = %v, want nil", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not stop after cancel")
	}
}

type pipeResponseWriter struct {
	header http.Header
	pw     *io.PipeWriter
	head   chan int
	once   sync.Once
}

func (w *pipeResponseWriter) Header() http.Header { return w.header }

func (w *pipeResponseWriter) WriteHeader(code int) {
	w.once.Do(func() { w.head <- code })
}

func (w *pipeResponseWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.pw.Write(p)
}

func (w *pipeResponseWriter) Flush() {
	w.WriteHeader(http.StatusOK)
}
