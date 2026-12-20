//go:build js

package browserimage

import (
	"errors"
	"sync"
	"sync/atomic"
	"syscall/js"
	"time"
)

const workerPoolSize = 2

type workerResult struct {
	value js.Value
	err   error
}

type poolWorker struct {
	js        js.Value
	url       string
	onmessage js.Func
	onerror   js.Func
	onmsgerr  js.Func
	pending   map[int64]chan workerResult
	dead      bool
	inflight  int
}

func (w *poolWorker) closeBitmapFields(data js.Value) {
	if !data.Truthy() || data.Type() != js.TypeObject {
		return
	}
	for _, field := range []string{"bitmap", "preview"} {
		if bm := data.Get(field); bm.Truthy() && bm.Get("close").Type() == js.TypeFunction {
			bm.Call("close")
		}
	}
}

func (w *poolWorker) retire(err error) {
	if w.dead {
		return
	}
	w.dead = true
	w.js.Set("onmessage", js.Null())
	w.js.Set("onerror", js.Null())
	w.js.Set("onmessageerror", js.Null())
	w.js.Call("terminate")
	pending := w.pending
	w.pending = nil
	w.inflight = 0
	for _, ch := range pending {
		select {
		case ch <- workerResult{err: err}:
		default:
		}
	}
	// Release JS callbacks asynchronously so we never release a callback
	// synchronously while its own JS event dispatch is still on the stack.
	go func() {
		w.onmessage.Release()
		w.onerror.Release()
		w.onmsgerr.Release()
	}()
}

var (
	poolMu     sync.Mutex
	pool       []*poolWorker
	nextPick   uint64
	nextReqID  atomic.Int64
	workerFail = errors.New("artwork worker error")
)

func removePoolWorkerLocked(target *poolWorker) {
	for i, w := range pool {
		if w == target {
			pool = append(pool[:i], pool[i+1:]...)
			return
		}
	}
}

func spawnPoolWorkerLocked(ctor js.Value, url string) *poolWorker {
	w := &poolWorker{
		js:      ctor.New(url),
		url:     url,
		pending: make(map[int64]chan workerResult),
	}
	w.onmessage = js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) == 0 {
			return nil
		}
		data := args[0].Get("data")
		if !data.Truthy() || data.Type() != js.TypeObject {
			return nil
		}
		idVal := data.Get("id")
		if idVal.Type() != js.TypeNumber {
			w.closeBitmapFields(data)
			return nil
		}
		id := int64(idVal.Float())
		poolMu.Lock()
		ch, ok := w.pending[id]
		if ok {
			delete(w.pending, id)
			if w.inflight > 0 {
				w.inflight--
			}
		}
		poolMu.Unlock()
		if !ok {
			// Caller timed out or was cancelled; release transferred bitmaps.
			w.closeBitmapFields(data)
			return nil
		}
		select {
		case ch <- workerResult{value: data}:
		default:
			w.closeBitmapFields(data)
		}
		return nil
	})
	onFail := func(_ js.Value, _ []js.Value) any {
		poolMu.Lock()
		removePoolWorkerLocked(w)
		w.retire(workerFail)
		poolMu.Unlock()
		return nil
	}
	w.onerror = js.FuncOf(onFail)
	w.onmsgerr = js.FuncOf(onFail)
	w.js.Set("onmessage", w.onmessage)
	w.js.Set("onerror", w.onerror)
	w.js.Set("onmessageerror", w.onmsgerr)
	pool = append(pool, w)
	return w
}

func acquirePoolWorker(ctor js.Value, url string) (*poolWorker, int64, chan workerResult, error) {
	poolMu.Lock()
	defer poolMu.Unlock()

	// Retire dead workers or workers created for a previous asset URL.
	kept := pool[:0]
	for _, w := range pool {
		if w.dead || w.url != url {
			w.retire(workerFail)
			continue
		}
		kept = append(kept, w)
	}
	pool = kept

	if len(pool) < workerPoolSize {
		spawnPoolWorkerLocked(ctor, url)
	}
	// Choose the least-loaded worker, breaking ties round-robin.
	start := int(nextPick % uint64(len(pool)))
	nextPick++
	best := pool[start]
	for i := 1; i < len(pool); i++ {
		cand := pool[(start+i)%len(pool)]
		if cand.inflight < best.inflight {
			best = cand
		}
	}
	id := nextReqID.Add(1)
	ch := make(chan workerResult, 1)
	best.pending[id] = ch
	best.inflight++
	return best, id, ch, nil
}

// decodeInWorker multiplexes cover decode and optional resizing/pixel
// extraction onto a persistent pool of reusable artwork workers. Sites that
// disallow workers can still fall back to createImageBitmap in the window.
func decodeInWorker(blob js.Value, options map[string]any, opaque bool, previewMaxSide int) (_ js.Value, err error) {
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
	url := meta.Get("content").String()
	w, id, done, err := acquirePoolWorker(ctor, url)
	if err != nil {
		return js.Undefined(), err
	}
	msg := map[string]any{
		"id":      id,
		"blob":    blob,
		"options": options,
		"opaque":  opaque,
	}
	if previewMaxSide > 0 {
		msg["previewMaxSide"] = previewMaxSide
	}
	func() {
		defer func() {
			if v := recover(); v != nil {
				poolMu.Lock()
				if _, ok := w.pending[id]; ok {
					delete(w.pending, id)
					if w.inflight > 0 {
						w.inflight--
					}
				}
				poolMu.Unlock()
				if e, ok := v.(js.Error); ok {
					err = e
					return
				}
				panic(v)
			}
		}()
		w.js.Call("postMessage", msg)
	}()
	if err != nil {
		return js.Undefined(), err
	}

	// Do not strand a decoder slot if a worker fails to deliver an event.
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	var res workerResult
	select {
	case res = <-done:
	case <-timer.C:
		poolMu.Lock()
		if _, ok := w.pending[id]; ok {
			delete(w.pending, id)
			if w.inflight > 0 {
				w.inflight--
			}
		}
		poolMu.Unlock()
		return js.Undefined(), errors.New("image resize worker timed out")
	}
	if res.err != nil {
		return js.Undefined(), res.err
	}
	if !res.value.Truthy() || !res.value.Get("bitmap").Truthy() {
		return js.Undefined(), errors.New("worker image resize unavailable")
	}
	return res.value, nil
}
