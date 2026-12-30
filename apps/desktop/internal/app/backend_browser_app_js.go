//go:build js && amdl_browser_app

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"syscall/js"

	"amdl/apps/desktop/internal/mode"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/client"
)

const browserInProcBaseURL = "http://amdl.browser"

type standaloneBackend struct {
	backend *ownBackend
}

type ownBackend struct {
	base      string
	transport *workerHTTPTransport
	stopOnce  sync.Once
}

func (b *ownBackend) stop() {
	if b == nil {
		return
	}
	b.stopOnce.Do(func() {
		if b.transport != nil {
			_ = b.transport.Close()
		}
	})
}

func (a *App) startLocal(gen int, old *ownBackend) {
	a.starting = true
	go func() {
		if old != nil {
			old.stop()
		}
		own, err := startBrowserWorkerBackend()
		posted := a.tryPost(func() {
			if gen != a.gen || a.quitting {
				if own != nil {
					go own.stop()
				}
				return
			}
			a.starting = false
			if err != nil {
				a.startErr = err.Error()
				a.clearPendingDormant()
				a.log.Error("browser worker backend did not start", "error", err)
				return
			}
			a.backend, a.startErr = own, ""
			c, cerr := client.NewWith(own.base, own.transport)
			if cerr != nil {
				a.startErr = cerr.Error()
				return
			}
			if a.pendingInitialAttach {
				a.pendingInitialAttach = false
				a.store.AttachInitial(c)
			} else {
				a.store.Rebind(c)
			}
			a.store.AutoRestart = true
			if a.player.library != nil {
				a.rebindDisconnectPlayer()
			}
			a.attachRemotePlayer(c, true)
		})
		if !posted && own != nil {
			own.stop()
		}
	}()
}

type workerRequest struct {
	Method  string              `json:"method"`
	URL     string              `json:"url"`
	Path    string              `json:"path"`
	Headers map[string][]string `json:"headers,omitempty"`
}

var (
	uint8ArrayOnce sync.Once
	uint8ArrayCtor js.Value
)

func getUint8ArrayCtor() js.Value {
	uint8ArrayOnce.Do(func() {
		uint8ArrayCtor = js.Global().Get("Uint8Array")
	})
	return uint8ArrayCtor
}

type workerHead struct {
	status  int
	headers http.Header
	err     error
}

type workerRoundTrip struct {
	pr          *io.PipeReader
	pw          *io.PipeWriter
	head        chan workerHead
	notify      chan struct{}
	mu          sync.Mutex
	chunks      [][]byte
	eof         bool
	streamErr   error
	canceled    bool
	cancelOnce  sync.Once
	releaseOnce sync.Once
	cancelJS    js.Value
	onHead      js.Func
	onChunk     js.Func
	onDone      js.Func
	onError     js.Func
	stopCtx     func() bool
}

func (s *workerRoundTrip) signal() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *workerRoundTrip) release() {
	s.releaseOnce.Do(func() {
		s.onHead.Release()
		s.onChunk.Release()
		s.onDone.Release()
		s.onError.Release()
	})
}

// drain copies queued Worker chunks into the response pipe in strict FIFO
// order and closes the pipe only after all queued chunks have been delivered.
func (s *workerRoundTrip) drain() {
	for {
		s.mu.Lock()
		for len(s.chunks) == 0 && !s.eof && s.streamErr == nil && !s.canceled {
			s.mu.Unlock()
			<-s.notify
			s.mu.Lock()
		}
		if s.canceled {
			s.chunks = nil
			s.mu.Unlock()
			_ = s.pw.CloseWithError(context.Canceled)
			return
		}
		if len(s.chunks) > 0 {
			chunk := s.chunks[0]
			s.chunks[0] = nil
			s.chunks = s.chunks[1:]
			s.mu.Unlock()
			if _, err := s.pw.Write(chunk); err != nil {
				return
			}
			continue
		}
		err := s.streamErr
		s.mu.Unlock()
		if err != nil {
			_ = s.pw.CloseWithError(err)
		} else {
			_ = s.pw.Close()
		}
		return
	}
}

type workerResponseBody struct {
	*io.PipeReader
	closeOnce sync.Once
	closeFn   func()
}

func (b *workerResponseBody) Close() error {
	b.closeOnce.Do(func() {
		_ = b.PipeReader.Close()
		if b.closeFn != nil {
			b.closeFn()
		}
	})
	return nil
}

type workerHTTPTransport struct {
	bridge js.Value
	mu     sync.Mutex
	closed bool
}

func startBrowserWorkerBackend() (*ownBackend, error) {
	if errVal := js.Global().Get("__amdlBackendError"); errVal.Type() == js.TypeString {
		if msg := strings.TrimSpace(errVal.String()); msg != "" {
			return nil, errors.New(msg)
		}
	}
	bridge := js.Global().Get("__amdlBackendBridge")
	if bridge.IsUndefined() || bridge.IsNull() || bridge.Get("request").Type() != js.TypeFunction {
		return nil, errors.New("Dedicated Worker backend bridge is unavailable")
	}
	return &ownBackend{
		base:      browserInProcBaseURL,
		transport: &workerHTTPTransport{bridge: bridge},
	}, nil
}

func (t *workerHTTPTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, errors.New("browser worker: nil request")
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil, errors.New("browser worker: closed")
	}
	t.mu.Unlock()

	reader := io.Reader(http.NoBody)
	if r.Body != nil {
		reader = r.Body
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if r.Body != nil {
		_ = r.Body.Close()
	}
	raw, err := json.Marshal(workerRequest{
		Method:  r.Method,
		URL:     r.URL.String(),
		Path:    r.URL.RequestURI(),
		Headers: r.Header,
	})
	if err != nil {
		return nil, err
	}
	var jsBody js.Value
	if len(body) > 0 {
		jsBody = getUint8ArrayCtor().New(len(body))
		js.CopyBytesToJS(jsBody, body)
	}

	pr, pw := io.Pipe()
	state := &workerRoundTrip{
		pr:     pr,
		pw:     pw,
		head:   make(chan workerHead, 1),
		notify: make(chan struct{}, 1),
	}
	go state.drain()

	state.onHead = js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) < 2 {
			select {
			case state.head <- workerHead{err: errors.New("browser worker: malformed response headers")}:
			default:
			}
			return nil
		}
		var values map[string][]string
		if err := json.Unmarshal([]byte(args[1].String()), &values); err != nil {
			select {
			case state.head <- workerHead{err: err}:
			default:
			}
			return nil
		}
		h := make(http.Header, len(values))
		for key, items := range values {
			for _, item := range items {
				h.Add(key, item)
			}
		}
		select {
		case state.head <- workerHead{status: args[0].Int(), headers: h}:
		default:
		}
		return nil
	})
	state.onChunk = js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) == 0 || !args[0].Truthy() {
			return nil
		}
		u8 := args[0]
		ctor := getUint8ArrayCtor()
		if !u8.InstanceOf(ctor) {
			u8 = ctor.New(u8)
		}
		buf := make([]byte, u8.Length())
		js.CopyBytesToGo(buf, u8)
		state.mu.Lock()
		if !state.canceled && !state.eof && state.streamErr == nil {
			state.chunks = append(state.chunks, buf)
		}
		state.mu.Unlock()
		state.signal()
		return nil
	})
	state.onDone = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		state.mu.Lock()
		state.eof = true
		state.mu.Unlock()
		state.signal()
		state.release()
		return nil
	})
	state.onError = js.FuncOf(func(_ js.Value, args []js.Value) any {
		message := "browser worker request failed"
		if len(args) > 0 && args[0].Type() == js.TypeString {
			message = args[0].String()
		}
		reqErr := errors.New(message)
		select {
		case state.head <- workerHead{err: reqErr}:
		default:
		}
		state.mu.Lock()
		if state.streamErr == nil {
			state.streamErr = reqErr
		}
		state.mu.Unlock()
		state.signal()
		state.release()
		return nil
	})
	if jsBody.Truthy() {
		state.cancelJS = t.bridge.Call("request", string(raw), state.onHead, state.onChunk, state.onDone, state.onError, jsBody)
	} else {
		state.cancelJS = t.bridge.Call("request", string(raw), state.onHead, state.onChunk, state.onDone, state.onError)
	}

	select {
	case head := <-state.head:
		if head.err != nil {
			t.cancel(state)
			return nil, head.err
		}
		state.stopCtx = context.AfterFunc(r.Context(), func() {
			t.cancel(state)
		})
		return &http.Response{
			Status:        fmt.Sprintf("%d %s", head.status, http.StatusText(head.status)),
			StatusCode:    head.status,
			Proto:         "HTTP/1.1",
			ProtoMajor:    1,
			ProtoMinor:    1,
			Header:        head.headers,
			ContentLength: -1,
			Request:       r,
			Body: &workerResponseBody{PipeReader: pr, closeFn: func() {
				if state.stopCtx != nil {
					state.stopCtx()
				}
				t.cancel(state)
			}},
		}, nil
	case <-r.Context().Done():
		t.cancel(state)
		return nil, r.Context().Err()
	}
}

func (t *workerHTTPTransport) cancel(state *workerRoundTrip) {
	state.cancelOnce.Do(func() {
		state.mu.Lock()
		state.canceled = true
		state.mu.Unlock()
		state.signal()
		if !state.cancelJS.IsUndefined() && !state.cancelJS.IsNull() && state.cancelJS.Type() == js.TypeFunction {
			state.cancelJS.Invoke()
		}
		_ = state.pr.CloseWithError(context.Canceled)
		_ = state.pw.CloseWithError(context.Canceled)
		state.release()
	})
}

func (t *workerHTTPTransport) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	t.mu.Unlock()
	closeFn := t.bridge.Get("close")
	if closeFn.Type() == js.TypeFunction {
		closeFn.Invoke()
	}
	return nil
}

func (a *App) stopBackend(r *ownBackend) {
	if r != nil {
		r.stop()
	}
}

func (a *App) wrapperDir() string { return "" }

func (a *App) detectLegacyWrapper() (*mode.LegacyWrapper, error) { return nil, nil }

func (a *App) clearLegacyWrapper(context.Context) error { return nil }

func (a *App) inspectLocalBackend() appui.LocalBackendState { return appui.LocalBackendState{} }

func (a *App) Shared() string { return "" }
