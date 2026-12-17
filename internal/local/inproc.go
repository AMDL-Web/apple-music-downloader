package local

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
)

// tryHandler is optionally implemented by handlers (such as internal/server's
// inprocGate) that reject new requests cleanly once shutdown has started.
type tryHandler interface {
	TryServeHTTP(http.ResponseWriter, *http.Request) bool
}

// InProcTransport is an http.RoundTripper that dispatches requests straight to
// an in-process http.Handler without touching the OS TCP stack. Its handler
// slot can be swapped atomically across POST /api/v1/system/restart cycles.
type InProcTransport struct {
	slot atomic.Pointer[http.Handler]
}

type inprocTransport = InProcTransport

// NewInProcTransport returns a new in-process HTTP transport.
func NewInProcTransport() *InProcTransport { return &InProcTransport{} }

// Set swaps the active in-process handler atomically.
func (t *InProcTransport) Set(h http.Handler) { t.set(h) }

func (t *InProcTransport) set(h http.Handler) {
	if h == nil {
		t.slot.Store(nil)
		return
	}
	t.slot.Store(&h)
}

func (t *InProcTransport) load() http.Handler {
	p := t.slot.Load()
	if p == nil {
		return nil
	}
	return *p
}

func (t *InProcTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	h := t.load()
	if h == nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, net.ErrClosed
	}

	reqCtx, cancelReq := context.WithCancel(r.Context())
	sreq := prepareServerRequest(r, reqCtx)

	pr, pw := io.Pipe()
	stopCancel := context.AfterFunc(reqCtx, func() {
		err := context.Cause(reqCtx)
		if err == nil {
			err = context.Canceled
		}
		_ = pw.CloseWithError(err)
		_ = pr.CloseWithError(err)
	})
	w := &inprocResponseWriter{
		ctx:    reqCtx,
		header: make(http.Header),
		pw:     pw,
		ready:  make(chan struct{}),
	}

	go func() {
		served := true
		var panicked any
		defer func() {
			if r.Body != nil {
				_ = r.Body.Close()
			}
			if panicked != nil {
				err := fmt.Errorf("in-process handler panic: %v", panicked)
				if panicked == http.ErrAbortHandler {
					err = http.ErrAbortHandler
				}
				w.abort(err)
				_ = pw.CloseWithError(err)
				return
			}
			if !served {
				w.abort(net.ErrClosed)
				_ = pw.CloseWithError(net.ErrClosed)
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = pw.Close()
		}()
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					panicked = rec
				}
			}()
			if th, ok := h.(tryHandler); ok {
				served = th.TryServeHTTP(w, sreq)
				return
			}
			h.ServeHTTP(w, sreq)
		}()
	}()

	select {
	case <-w.ready:
		if w.abortErr != nil {
			stopCancel()
			cancelReq()
			_ = pr.Close()
			return nil, w.abortErr
		}
		statusLine := fmt.Sprintf("%d", w.status)
		if text := http.StatusText(w.status); text != "" {
			statusLine += " " + text
		}
		return &http.Response{
			Status:        statusLine,
			StatusCode:    w.status,
			Proto:         "HTTP/1.1",
			ProtoMajor:    1,
			ProtoMinor:    1,
			Header:        w.snapHeader,
			Body:          &inprocBody{pr: pr, cancel: cancelReq, stopCancel: stopCancel},
			ContentLength: -1,
			Request:       r,
		}, nil
	case <-r.Context().Done():
		stopCancel()
		cancelReq()
		err := context.Cause(r.Context())
		if err == nil {
			err = r.Context().Err()
		}
		_ = pr.CloseWithError(err)
		_ = pw.CloseWithError(err)
		return nil, r.Context().Err()
	}
}

func prepareServerRequest(r *http.Request, ctx context.Context) *http.Request {
	sreq := r.Clone(ctx)
	if sreq.Method == "" {
		sreq.Method = http.MethodGet
	}
	if sreq.Host == "" {
		sreq.Host = sreq.URL.Host
	}
	if sreq.URL.Path == "" {
		sreq.URL.Path = "/"
	}
	sreq.URL.Scheme = ""
	sreq.URL.Host = ""
	sreq.RequestURI = sreq.URL.RequestURI()
	sreq.RemoteAddr = "127.0.0.1:0"
	sreq.Proto = "HTTP/1.1"
	sreq.ProtoMajor = 1
	sreq.ProtoMinor = 1
	if sreq.Body == nil {
		sreq.Body = http.NoBody
	}
	return sreq
}

// inprocResponseWriter implements http.ResponseWriter, http.Flusher, and
// FlushError() error (consumed by http.ResponseController.Flush).
type inprocResponseWriter struct {
	ctx        context.Context
	header     http.Header
	snapHeader http.Header
	pw         *io.PipeWriter
	once       sync.Once
	ready      chan struct{}
	status     int
	abortErr   error
}

func (w *inprocResponseWriter) Header() http.Header { return w.header }

func (w *inprocResponseWriter) WriteHeader(status int) {
	if status >= 100 && status <= 199 {
		return
	}
	w.once.Do(func() {
		w.status = status
		w.snapHeader = w.header.Clone()
		close(w.ready)
	})
}

func (w *inprocResponseWriter) abort(err error) {
	w.once.Do(func() {
		w.abortErr = err
		close(w.ready)
	})
}

func (w *inprocResponseWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if len(p) == 0 {
		if err := w.ctx.Err(); err != nil {
			return 0, err
		}
		return 0, nil
	}
	return w.pw.Write(p)
}

func (w *inprocResponseWriter) Flush() { _ = w.FlushError() }

// FlushError signals http.ResponseController when the client disconnected or
// cancelled the request.
func (w *inprocResponseWriter) FlushError() error {
	w.WriteHeader(http.StatusOK)
	return w.ctx.Err()
}

type inprocBody struct {
	pr         *io.PipeReader
	cancel     context.CancelFunc
	stopCancel func() bool
	once       sync.Once
}

func (b *inprocBody) Read(p []byte) (int, error) { return b.pr.Read(p) }

func (b *inprocBody) Close() error {
	var err error
	b.once.Do(func() {
		b.stopCancel()
		b.cancel()
		err = b.pr.Close()
	})
	return err
}
