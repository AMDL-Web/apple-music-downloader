//go:build js && amdl_browser_app

package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"syscall/js"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	appui "amdl/apps/desktop/internal/ui"
)

func TestBrowserStandaloneStartsOnHome(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := &App{opts: Options{BrowserStandalone: true}}
	if err := a.load(); err != nil {
		t.Fatal(err)
	}
	a.view = &appui.App{Settings: a.settings, Store: store.New(a.postStore, nil)}
	a.applyInitialScreen()
	if a.view.Screen != appui.ScreenHome || a.pendingUpgrade {
		t.Fatalf("standalone startup: screen=%v pendingUpgrade=%v", a.view.Screen, a.pendingUpgrade)
	}
}

// Quit closes the page's shared audio output. Both the player's final RPC
// and the Worker backend shutdown may depend on another JS event.
func TestBrowserQuitDrainsPlayerBeforeStoppingBackend(t *testing.T) {
	ui.TakeTurn(t)
	a := &App{view: &appui.App{}}
	a.initPlayer()
	a.settings.ListeningHistory = true
	a.bindPlayer(&listening.Library{}, nil, true)
	drained := make(chan struct{})
	a.player.lastDone = drained
	closed := make(chan struct{})
	bridge := js.Global().Get("Object").New()
	closeFn := js.FuncOf(func(js.Value, []js.Value) any {
		close(closed)
		return nil
	})
	defer closeFn.Release()
	bridge.Set("close", closeFn)
	a.backend = &ownBackend{transport: &workerHTTPTransport{bridge: bridge}}
	returned := make(chan struct{})
	go func() {
		a.quit()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		close(drained)
		t.Fatal("quit waited on the browser callback stack")
	}
	select {
	case <-closed:
		close(drained)
		t.Fatal("backend stopped before the player drained")
	default:
	}
	close(drained)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("backend was not stopped after player shutdown")
	}
}

func TestStartBrowserWorkerBackendRequiresBridge(t *testing.T) {
	global := js.Global()
	prevBridge := global.Get("__amdlBackendBridge")
	prevErr := global.Get("__amdlBackendError")
	defer func() {
		global.Set("__amdlBackendBridge", prevBridge)
		global.Set("__amdlBackendError", prevErr)
	}()

	global.Set("__amdlBackendBridge", js.Undefined())
	global.Set("__amdlBackendError", js.Undefined())
	if _, err := startBrowserWorkerBackend(); err == nil {
		t.Fatal("expected error when worker bridge is missing")
	}

	global.Set("__amdlBackendError", "Web Workers unavailable")
	if _, err := startBrowserWorkerBackend(); err == nil || !strings.Contains(err.Error(), "Web Workers unavailable") {
		t.Fatalf("err = %v, want explicit worker error", err)
	}
}

func TestWorkerHTTPTransportPreservesOrderedChunksBeforeEOF(t *testing.T) {
	bridge := js.Global().Get("Object").New()
	reqFn := js.FuncOf(func(_ js.Value, args []js.Value) any {
		onHead, onChunk, onDone := args[1], args[2], args[3]
		onHead.Invoke(200, `{"Content-Type":["text/plain"]}`)
		for _, part := range []string{"alpha-", "beta-", "gamma-", "delta"} {
			buf := js.Global().Get("Uint8Array").New(len(part))
			js.CopyBytesToJS(buf, []byte(part))
			onChunk.Invoke(buf)
		}
		onDone.Invoke()
		return js.Undefined()
	})
	defer reqFn.Release()
	bridge.Set("request", reqFn)

	tr := &workerHTTPTransport{bridge: bridge}
	req, err := http.NewRequest(http.MethodGet, browserInProcBaseURL+"/api/v1/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/plain" {
		t.Fatalf("status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "alpha-beta-gamma-delta" {
		t.Fatalf("body = %q, want ordered chunks", string(body))
	}
}

func TestWorkerHTTPTransportCancelsInFlightRequest(t *testing.T) {
	var canceled atomic.Bool
	cancelFn := js.FuncOf(func(js.Value, []js.Value) any {
		canceled.Store(true)
		return nil
	})
	defer cancelFn.Release()

	started := make(chan struct{})
	bridge := js.Global().Get("Object").New()
	reqFn := js.FuncOf(func(js.Value, []js.Value) any {
		close(started)
		return cancelFn
	})
	defer reqFn.Release()
	bridge.Set("request", reqFn)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, browserInProcBaseURL+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	tr := &workerHTTPTransport{bridge: bridge}
	if resp, err := tr.RoundTrip(req); !errors.Is(err, context.Canceled) {
		if resp != nil {
			resp.Body.Close()
		}
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !canceled.Load() {
		t.Fatal("expected JS cancel callback to be invoked")
	}
}
