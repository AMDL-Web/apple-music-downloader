package server

import (
	"context"
	"net/http"
	"sync"
)

// inprocGate dispatches in-process HTTP requests onto a running Server's routes
// while keeping them inside the same base context, active-handler WaitGroup,
// and graceful shutdown drain as requests arriving over TCP.
type inprocGate struct {
	mu       sync.RWMutex
	closed   bool
	baseCtx  context.Context
	handler  http.Handler
	active   *sync.WaitGroup
	inFlight sync.WaitGroup
}

func (g *inprocGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !g.TryServeHTTP(w, r) {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
	}
}

// TryServeHTTP dispatches r if the server has not begun shutting down.
// Returning false lets an in-process RoundTripper report net.ErrClosed cleanly
// without writing a synthetic response, so client followers reconnect across
// restarts.
func (g *inprocGate) TryServeHTTP(w http.ResponseWriter, r *http.Request) bool {
	g.mu.RLock()
	if g.closed {
		g.mu.RUnlock()
		return false
	}
	g.active.Add(1)
	g.inFlight.Add(1)
	g.mu.RUnlock()

	reqCtx, cancel := context.WithCancel(r.Context())
	stopBase := context.AfterFunc(g.baseCtx, cancel)
	defer func() {
		stopBase()
		cancel()
		g.inFlight.Done()
		g.active.Done()
	}()
	g.handler.ServeHTTP(w, r.WithContext(reqCtx))
	return true
}

func (g *inprocGate) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

func (g *inprocGate) wait(ctx context.Context) error {
	return waitGroup(ctx, &g.inFlight)
}

type combinedHTTPShutdown struct {
	srv       *http.Server
	inproc    *inprocGate
	onHandler func(http.Handler)
}

func (c combinedHTTPShutdown) Shutdown(ctx context.Context) error {
	if c.onHandler != nil {
		c.onHandler(nil)
	}
	if c.inproc != nil {
		c.inproc.close()
	}
	// http.Server.Shutdown closes the listener, triggers RegisterOnShutdown
	// (apiServer.EndStreams, which ends both TCP and in-process SSE streams),
	// and drains TCP requests. wait then drains any remaining ordinary
	// in-process requests within the same httpDrainTimeout budget.
	err := c.srv.Shutdown(ctx)
	if c.inproc != nil {
		if waitErr := c.inproc.wait(ctx); waitErr != nil && err == nil {
			err = waitErr
		}
	}
	return err
}
