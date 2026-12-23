//go:build js

package browserturn

import (
	"context"
	"syscall/js"
	"testing"
	"time"
)

func TestYieldUsesMessageChannelWithoutSetTimeout(t *testing.T) {
	if js.Global().Get("MessageChannel").Type() != js.TypeFunction {
		t.Skip("MessageChannel unavailable")
	}
	// Wrap global setTimeout in pure JS (never js.FuncOf) because Go's Wasm
	// runtime invokes setTimeout from beforeIdle where re-entering Go panics.
	js.Global().Call("eval", `
		globalThis.__origSetTimeout = globalThis.setTimeout;
		globalThis.__zeroDelayTimeouts = 0;
		globalThis.setTimeout = function(fn, ms) {
			if (!ms) globalThis.__zeroDelayTimeouts++;
			return globalThis.__origSetTimeout.apply(this, arguments);
		};
	`)
	defer js.Global().Call("eval", `
		globalThis.setTimeout = globalThis.__origSetTimeout;
		delete globalThis.__origSetTimeout;
		delete globalThis.__zeroDelayTimeouts;
	`)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for range 3 {
		Yield(ctx)
	}
	if got := js.Global().Get("__zeroDelayTimeouts").Int(); got != 0 {
		t.Fatalf("Yield invoked setTimeout(..., 0) %d times while MessageChannel was available", got)
	}
}
