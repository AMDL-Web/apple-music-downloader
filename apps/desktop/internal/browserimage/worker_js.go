//go:build js

package browserimage

import (
	"errors"
	"syscall/js"
	"time"
)

// resize uses a short-lived worker for an oversized original. The caller's
// artwork slots bound the number in flight. A site that disallows workers
// can still use createImageBitmap in the window.
func resize(blob js.Value, options map[string]any) (_ js.Value, err error) {
	defer catchException(&err)
	g := js.Global()
	ctor := g.Get("Worker")
	if ctor.Type() != js.TypeFunction {
		return js.Undefined(), errors.New("Worker unavailable")
	}
	// The console allows scripts from its own origin. Use the hashed
	// bundle asset rather than a blob worker blocked by that policy.
	meta := g.Get("document").Call("querySelector", `meta[name="amdl-artwork-worker"]`)
	if !meta.Truthy() || !meta.Get("content").Truthy() {
		return js.Undefined(), errors.New("worker asset missing")
	}
	w := ctor.New(meta.Get("content"))
	done := make(chan js.Value, 1)
	finish := js.FuncOf(func(_ js.Value, args []js.Value) any {
		select {
		case done <- args[0].Get("data"):
		default:
		}
		return nil
	})
	defer finish.Release()
	defer func() {
		w.Set("onmessage", js.Null())
		w.Set("onerror", js.Null())
		w.Set("onmessageerror", js.Null())
		w.Call("terminate")
	}()
	w.Set("onmessage", finish)
	w.Set("onerror", finish)
	w.Set("onmessageerror", finish)
	w.Call("postMessage", map[string]any{"blob": blob, "options": options})
	// Do not strand a decoder slot if a worker fails to deliver an event.
	var v js.Value
	select {
	case v = <-done:
	case <-time.After(10 * time.Second):
		return js.Undefined(), errors.New("image resize worker timed out")
	}
	if !v.Truthy() {
		return js.Undefined(), errors.New("worker image resize unavailable")
	}
	return v, nil
}
