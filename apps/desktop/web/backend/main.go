//go:build js && wasm

// Command backend is the standalone browser-app backend runtime. It runs in a
// Dedicated Worker separate from the MyGo UI binary and serves HTTP requests
// over a streaming MessagePort bridge.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"runtime"
	"strings"
	"sync"
	"syscall/js"
	"time"

	"amdl/internal/browsernet"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/server"
)

type requestState struct {
	cancel context.CancelFunc
}

type bridge struct {
	mu      sync.Mutex
	handler http.Handler
	ready   chan struct{}
	reqs    map[string]requestState
}

func main() {
	if os.Getenv("BROWSER_CONSTRAINED_MEMORY") == "1" {
		// syscall/fs_js allocates a fresh JS buffer per read and write. Go
		// accounts only for its handle; collect on external I/O pressure too.
		js.Global().Set("__amdlCollectFileBuffers", js.FuncOf(func(js.Value, []js.Value) any {
			runtime.GC()
			return nil
		}))
	}
	b := &bridge{ready: make(chan struct{}), reqs: make(map[string]requestState)}
	js.Global().Set("amdlBackendRequest", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) > 0 {
			go b.serve(args[0])
		}
		return nil
	}))
	js.Global().Set("amdlBackendCancel", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) > 0 {
			b.cancel(args[0])
		}
		return nil
	}))

	if rawWisp := strings.TrimSpace(os.Getenv("BROWSER_WISP_URL")); strings.EqualFold(rawWisp, "disabled") {
		browsernet.SetEnabled(false)
	} else {
		browsernet.SetWispURL(rawWisp)
		browsernet.SetEnabled(true)
	}
	go b.runServer()
	select {}
}

func browserJobFinished(job domain.Job, items []domain.JobItem) {
	fs := js.Global().Get("__amdlFS")
	if fs.Type() != js.TypeObject || fs.Get("finishJob").Type() != js.TypeFunction {
		return
	}
	paths := make([]any, 0, len(items))
	for _, item := range items {
		if item.Finished() && item.OutputPath != "" {
			paths = append(paths, item.OutputPath)
		}
	}
	if len(paths) != 0 {
		fs.Call("finishJob", job.ID, job.Title, paths)
	}
}

func (b *bridge) runServer() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dataDir := "/amdl/data"
	musicDir := "/amdl/music"
	tempDir := "/amdl/temp"
	for _, dir := range []string{dataDir, musicDir, tempDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.postError("", fmt.Errorf("create browser dir %s: %w", dir, err))
			return
		}
	}

	lowPressure := os.Getenv("BROWSER_LOW_PRESSURE") == "1"
	parallelDownloads := "2"
	if lowPressure {
		parallelDownloads = "1"
	}
	initSeeds := []config.Seed{
		{Key: "download.max_running_jobs", Value: "1"},
		{Key: "download.max_parallel_downloads", Value: parallelDownloads},
	}
	if wrapperURL := strings.TrimSpace(os.Getenv("BROWSER_WRAPPER_URL")); wrapperURL != "" {
		initSeeds = append(initSeeds,
			config.Seed{Key: "wrapper.enabled", Value: "true"},
			config.Seed{Key: "wrapper.address", Value: wrapperURL},
		)
	}

	var readyOnce sync.Once
	for {
		err := server.Run(ctx, server.Options{
			LocalMode:    true,
			InProcOnly:   true,
			LowPressure:  lowPressure,
			DefaultTheme: strings.TrimSpace(os.Getenv("BROWSER_DEFAULT_THEME")),
			// Keep one job with bounded transfers on first launch; optional
			// hosted portable seedConfig overlays these on fresh DB init, and
			// saved user choices always win on subsequent startups.
			Init:              initSeeds,
			SeedPortableJSON:  []byte(strings.TrimSpace(os.Getenv("BROWSER_SEED_CONFIG"))),
			DatabasePath:      path.Join(dataDir, "amdl.db"),
			LocalDownloadsDir: musicDir,
			LocalTempDir:      tempDir,
			LogOutput:         os.Stdout,
			OnCompleted:       browserJobFinished,
			VolatileOutputs:   os.Getenv("BROWSER_CONSTRAINED_MEMORY") == "1",
			OnHandler: func(h http.Handler) {
				b.mu.Lock()
				b.handler = h
				b.mu.Unlock()
				if h == nil {
					return
				}
				postMessage(map[string]any{"type": "backend-ready"})
				readyOnce.Do(func() { close(b.ready) })
			},
		})
		if errors.Is(err, server.ErrRestart) && ctx.Err() == nil {
			continue
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			b.postError("", fmt.Errorf("backend stopped: %w", err))
		}
		return
	}
}

func (b *bridge) cancel(v js.Value) {
	id := strings.TrimSpace(v.Get("id").String())
	b.mu.Lock()
	st, ok := b.reqs[id]
	if ok {
		delete(b.reqs, id)
	}
	b.mu.Unlock()
	if ok {
		st.cancel()
	}
}

func (b *bridge) serve(v js.Value) {
	id := strings.TrimSpace(v.Get("id").String())
	if id == "" {
		return
	}
	select {
	case <-b.ready:
	case <-time.After(30 * time.Second):
		b.postError(id, errors.New("backend worker startup timeout"))
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	b.mu.Lock()
	b.reqs[id] = requestState{cancel: cancel}
	h := b.handler
	b.mu.Unlock()
	defer func() {
		cancel()
		b.mu.Lock()
		delete(b.reqs, id)
		b.mu.Unlock()
	}()
	if h == nil {
		b.postError(id, errors.New("backend handler unavailable"))
		return
	}

	method := v.Get("method").String()
	target := v.Get("path").String()
	if target == "" {
		target = v.Get("url").String()
		if u, err := http.NewRequest(http.MethodGet, target, nil); err == nil {
			target = u.URL.RequestURI()
		}
	}
	if target == "" || target[0] != '/' {
		target = "/" + target
	}
	body := bytes.NewReader(copyBytes(v.Get("body")))
	req, err := http.NewRequestWithContext(ctx, method, "http://amdl.browser"+target, body)
	if err != nil {
		b.postError(id, err)
		return
	}
	req.Header = copyHeaders(v.Get("headers"))
	req.Host = "amdl.browser"
	w := &responseWriter{id: id, ctx: ctx}
	h.ServeHTTP(w, req)
	w.finish()
}

const responseCoalesceLimit = 16 << 10 // 16 KiB

type responseWriter struct {
	id     string
	ctx    context.Context
	header http.Header
	status int
	wrote  bool
	closed bool
	buf    []byte
}

func (w *responseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *responseWriter) WriteHeader(status int) {
	if w.wrote {
		return
	}
	w.wrote, w.status = true, status
	postMessage(map[string]any{
		"type":    "response",
		"id":      w.id,
		"status":  status,
		"headers": headerObject(w.Header()),
	})
}

func (w *responseWriter) flushBuf() {
	if len(w.buf) == 0 {
		return
	}
	postBytes(w.id, "chunk", w.buf)
	w.buf = w.buf[:0]
}

func (w *responseWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if len(w.buf) == 0 && len(p) >= responseCoalesceLimit {
		postBytes(w.id, "chunk", p)
		return len(p), nil
	}
	w.buf = append(w.buf, p...)
	if len(w.buf) >= responseCoalesceLimit {
		w.flushBuf()
	}
	return len(p), nil
}

func (w *responseWriter) Flush() {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	w.flushBuf()
}

func (w *responseWriter) finish() {
	if w.closed {
		return
	}
	w.closed = true
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	w.flushBuf()
	postMessage(map[string]any{"type": "end", "id": w.id})
}

func (b *bridge) postError(id string, err error) {
	if id == "" {
		postMessage(map[string]any{"type": "fatal", "error": err.Error()})
		return
	}
	postMessage(map[string]any{"type": "error", "id": id, "error": err.Error()})
}

func copyBytes(v js.Value) []byte {
	if v.IsUndefined() || v.IsNull() {
		return nil
	}
	if v.Type() == js.TypeString {
		out, err := base64.StdEncoding.DecodeString(v.String())
		if err != nil {
			return nil
		}
		return out
	}
	if v.Length() == 0 {
		return nil
	}
	out := make([]byte, v.Length())
	js.CopyBytesToGo(out, v)
	return out
}

func copyHeaders(v js.Value) http.Header {
	out := make(http.Header)
	if v.IsUndefined() || v.IsNull() {
		return out
	}
	keys := js.Global().Get("Object").Call("keys", v)
	for i := 0; i < keys.Length(); i++ {
		k := keys.Index(i).String()
		raw := v.Get(k)
		if raw.Type() == js.TypeString {
			out.Set(k, raw.String())
			continue
		}
		for j := 0; j < raw.Length(); j++ {
			out.Add(k, raw.Index(j).String())
		}
	}
	return out
}

func headerObject(h http.Header) js.Value {
	obj := js.Global().Get("Object").New()
	for k, values := range h {
		arr := js.Global().Get("Array").New(len(values))
		for i, value := range values {
			arr.SetIndex(i, value)
		}
		obj.Set(k, arr)
	}
	return obj
}

func postMessage(fields map[string]any) {
	obj := js.Global().Get("Object").New()
	for k, value := range fields {
		obj.Set(k, value)
	}
	js.Global().Call("__amdlWorkerPost", obj)
}

func postBytes(id, kind string, data []byte) {
	array := js.Global().Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(array, data)
	msg := js.Global().Get("Object").New()
	msg.Set("type", kind)
	msg.Set("id", id)
	msg.Set("data", array)
	transfer := js.Global().Get("Array").New(1)
	transfer.SetIndex(0, array.Get("buffer"))
	js.Global().Call("__amdlWorkerPost", msg, transfer)
}
