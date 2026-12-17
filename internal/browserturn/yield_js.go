//go:build js

// Package browserturn splits work that otherwise runs to completion in
// a single browser task. Starting a Go goroutine alone won't yield to JS.
package browserturn

import (
	"context"
	"syscall/js"
)

// Yield returns on the next browser task, or sooner if ctx is done.
// Only call it from startup or an asynchronous goroutine. Never make a
// synchronous JS event handler wait for another browser event.
func Yield(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	ready := make(chan struct{})
	callback := js.FuncOf(func(js.Value, []js.Value) any {
		close(ready)
		return nil
	})
	timer := js.Global().Call("setTimeout", callback, 0)
	select {
	case <-ready:
	case <-ctx.Done():
		js.Global().Call("clearTimeout", timer)
	}
	callback.Release()
}
