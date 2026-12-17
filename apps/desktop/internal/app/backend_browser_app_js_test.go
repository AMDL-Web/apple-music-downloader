//go:build js && amdl_browser_app

package app

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"syscall/js"
	"testing"

	"amdl/internal/local"
)

// The request can start in a frame handler. SQLite must not run until
// the browser has regained control even once.
func TestBrowserReadLeavesTheFrameBeforeQuerying(t *testing.T) {
	t.Parallel()
	var turn atomic.Bool
	callback := js.FuncOf(func(js.Value, []js.Value) any {
		turn.Store(true)
		return nil
	})
	defer callback.Release()
	transport := local.NewInProcTransport()
	transport.Set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !turn.Load() {
			t.Error("read ran in the caller's browser task")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	r, err := http.NewRequest(http.MethodGet, browserInProcBaseURL+"/api/v1/apple-library/albums", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Accept", "application/json")
	defer js.Global().Call("clearTimeout", js.Global().Call("setTimeout", callback, 0))
	response, err := (browserTransport{transport}).RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
}

func TestBrowserReadCancelsBeforeDispatch(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	callback := js.FuncOf(func(js.Value, []js.Value) any {
		cancel()
		return nil
	})
	defer callback.Release()
	transport := local.NewInProcTransport()
	transport.Set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("request reached the backend after cancellation")
		w.WriteHeader(http.StatusNoContent)
	}))
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, browserInProcBaseURL+"/api/v1/apple-library/songs", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Accept", "application/json")
	defer js.Global().Call("clearTimeout", js.Global().Call("setTimeout", callback, 0))
	if res, err := (browserTransport{transport}).RoundTrip(r); !errors.Is(err, context.Canceled) {
		if res != nil {
			res.Body.Close()
		}
		t.Fatalf("read error = %v, want context.Canceled", err)
	}
}
