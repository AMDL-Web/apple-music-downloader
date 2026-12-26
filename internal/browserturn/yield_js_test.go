//go:build js

package browserturn

import (
	"context"
	"runtime"
	"sync"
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

func TestYieldAlreadyCanceledReturnsWithoutScheduling(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	js.Global().Call("eval", `
		globalThis.__origSetTimeout2 = globalThis.setTimeout;
		globalThis.__scheduled = 0;
		globalThis.setTimeout = function() {
			globalThis.__scheduled++;
			return globalThis.__origSetTimeout2.apply(this, arguments);
		};
	`)
	defer js.Global().Call("eval", `
		globalThis.setTimeout = globalThis.__origSetTimeout2;
		delete globalThis.__origSetTimeout2;
		delete globalThis.__scheduled;
	`)

	mcMu.Lock()
	beforeWaiters := len(mcWaiters)
	mcMu.Unlock()

	Yield(ctx)

	mcMu.Lock()
	afterWaiters := len(mcWaiters)
	mcMu.Unlock()
	if afterWaiters != beforeWaiters {
		t.Fatalf("canceled Yield enqueued waiter: before=%d after=%d", beforeWaiters, afterWaiters)
	}
	if got := js.Global().Get("__scheduled").Int(); got != 0 {
		t.Fatalf("canceled Yield scheduled setTimeout %d times", got)
	}
}

func TestYieldActuallyYieldsToEventLoop(t *testing.T) {
	js.Global().Call("eval", `
		globalThis.__turnRan = false;
		queueMicrotask(() => { globalThis.__turnRan = true; });
	`)
	defer js.Global().Call("eval", `delete globalThis.__turnRan;`)

	// A Go goroutine yield alone stays inside the same JS turn.
	runtime.Gosched()
	if js.Global().Get("__turnRan").Bool() {
		t.Fatal("microtask ran before Yield returned control to JS")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	Yield(ctx)

	if !js.Global().Get("__turnRan").Bool() {
		t.Fatal("queued JS task did not run while Yield yielded the browser turn")
	}
}

func TestYieldConcurrentCallersAndMidFlightCancel(t *testing.T) {
	const total = 8
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	for i := range total {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			callCtx, callCancel := context.WithCancel(ctx)
			defer callCancel()
			if idx%2 == 0 {
				go callCancel()
			}
			Yield(callCtx)
		}(i)
	}
	wg.Wait()

	// After concurrent cancellations, subsequent Yield calls must still wake cleanly.
	Yield(ctx)
	if ctx.Err() != nil {
		t.Fatalf("post-concurrency Yield timed out: %v", ctx.Err())
	}
}

func TestYieldSetTimeoutFallbackAndCancel(t *testing.T) {
	// Temporarily hide MessageChannel and reset the package sync.Once so we
	// exercise the setTimeout fallback and its clearTimeout cancellation path.
	js.Global().Call("eval", `
		globalThis.__savedMC = globalThis.MessageChannel;
		globalThis.__savedSetTimeout = globalThis.setTimeout;
		globalThis.__savedClearTimeout = globalThis.clearTimeout;
		globalThis.__fallbackSetCount = 0;
		globalThis.__fallbackClearCount = 0;
		globalThis.__holdFallbackTimers = false;
		globalThis.MessageChannel = undefined;
		globalThis.setTimeout = function(fn, ms) {
			if (ms === 0) {
				globalThis.__fallbackSetCount++;
				if (globalThis.__holdFallbackTimers) {
					return globalThis.__savedSetTimeout(fn, 60000);
				}
			}
			return globalThis.__savedSetTimeout.apply(this, arguments);
		};
		globalThis.clearTimeout = function(id) {
			globalThis.__fallbackClearCount++;
			return globalThis.__savedClearTimeout.call(this, id);
		};
	`)
	mcOnce = sync.Once{}
	mcReady = false
	mcPort2 = js.Undefined()

	t.Cleanup(func() {
		js.Global().Call("eval", `
			globalThis.MessageChannel = globalThis.__savedMC;
			globalThis.setTimeout = globalThis.__savedSetTimeout;
			globalThis.clearTimeout = globalThis.__savedClearTimeout;
			delete globalThis.__savedMC;
			delete globalThis.__savedSetTimeout;
			delete globalThis.__savedClearTimeout;
			delete globalThis.__fallbackSetCount;
			delete globalThis.__fallbackClearCount;
			delete globalThis.__holdFallbackTimers;
		`)
		mcOnce = sync.Once{}
		mcReady = false
		mcPort2 = js.Undefined()
	})

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	Yield(ctx)
	if got := js.Global().Get("__fallbackSetCount").Int(); got < 1 {
		t.Fatalf("fallback setTimeout count = %d, want >= 1", got)
	}

	// Now hold the fallback timer so ctx cancellation wins and triggers clearTimeout.
	js.Global().Set("__holdFallbackTimers", true)
	cancelCtx, cancelNow := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Yield(cancelCtx)
	}()
	// Let Yield register its timer, then cancel.
	time.AfterFunc(20*time.Millisecond, cancelNow)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled fallback Yield did not return promptly")
	}
	if got := js.Global().Get("__fallbackClearCount").Int(); got < 1 {
		t.Fatalf("fallback clearTimeout count = %d, want >= 1", got)
	}
}
