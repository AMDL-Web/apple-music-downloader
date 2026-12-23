//go:build js

// Package browserturn splits work that otherwise runs to completion in
// a single browser task. Starting a Go goroutine alone won't yield to JS.
package browserturn

import (
	"context"
	"sync"
	"syscall/js"
)

var (
	mcOnce    sync.Once
	mcReady   bool
	mcPort2   js.Value
	mcOnMsg   js.Func
	mcMu      sync.Mutex
	mcWaiters []chan struct{}
)

func initMessageChannel() bool {
	mcOnce.Do(func() {
		ctor := js.Global().Get("MessageChannel")
		if ctor.Type() != js.TypeFunction {
			return
		}
		ch := ctor.New()
		port1 := ch.Get("port1")
		port2 := ch.Get("port2")
		if !port1.Truthy() || !port2.Truthy() {
			return
		}
		mcOnMsg = js.FuncOf(func(js.Value, []js.Value) any {
			mcMu.Lock()
			var w chan struct{}
			if len(mcWaiters) > 0 {
				w = mcWaiters[0]
				mcWaiters[0] = nil
				mcWaiters = mcWaiters[1:]
			}
			mcMu.Unlock()
			if w != nil {
				close(w)
			}
			return nil
		})
		port1.Set("onmessage", mcOnMsg)
		mcPort2 = port2
		mcReady = true
	})
	return mcReady
}

// Yield returns on the next browser task, or sooner if ctx is done.
// Uses MessageChannel when available so background browser tabs (which clamp
// setTimeout(..., 0) to >=1000ms) never stall background decryption or streams.
// Only call it from startup or an asynchronous goroutine. Never make a
// synchronous JS event handler wait for another browser event.
func Yield(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if initMessageChannel() {
		ready := make(chan struct{})
		mcMu.Lock()
		mcWaiters = append(mcWaiters, ready)
		mcPort2.Call("postMessage", nil)
		mcMu.Unlock()
		select {
		case <-ready:
		case <-ctx.Done():
		}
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
