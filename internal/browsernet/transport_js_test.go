package browsernet

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"syscall/js"
	"testing"
	"time"
)

func setupMediaReader(t *testing.T) {
	t.Helper()
	g := js.Global()
	for _, api := range []string{"ReadableStream", "Response", "Headers", "AbortController"} {
		if !g.Get(api).Truthy() {
			t.Skipf("missing %s", api)
		}
	}
	// go_js_wasm_exec runs in Node without the browser bundle's loader.
	if !g.Get("AMDLMediaReader").Truthy() && g.Get("require").Truthy() {
		path, err := filepath.Abs("../../apps/desktop/web/build/page/media-reader.js")
		if err != nil {
			t.Fatal(err)
		}
		g.Call("require", path)
	}
	if !g.Get("AMDLMediaReader").Truthy() {
		t.Fatal("load the bundled Wasm loader or page/media-reader.js first")
	}
}

// WebKit can deliver tens of MiB in a single read, even when the caller
// only wants a short probe. Leave ample slack for the Wasm test harness.
func TestDirectMediaLargeFetchChunk(t *testing.T) {
	setupMediaReader(t)
	const size = 16 << 20
	chunk := js.Global().Get("Uint8Array").New(size)
	chunk.SetIndex(0, 17)
	chunk.SetIndex(size-1, 42)
	start := js.FuncOf(func(_ js.Value, args []js.Value) any {
		args[0].Call("enqueue", chunk)
		args[0].Call("close")
		return nil
	})
	defer start.Release()
	// A byte stream transfers ownership at enqueue, so the fixture's Go
	// handle cannot itself pin the chunk while measuring reader retention.
	stream := js.Global().Get("ReadableStream").New(map[string]any{"type": "bytes", "start": start})
	if chunk.Length() != 0 {
		t.Fatal("fixture kept the Fetch buffer")
	}
	response := js.Global().Get("Response").New(stream, map[string]any{
		"status": 206, "headers": map[string]any{"Content-Length": "16777216", "Content-Range": "bytes 0-16777215/20000000"},
	})
	fetch := js.FuncOf(func(js.Value, []js.Value) any {
		return js.Global().Get("Promise").Call("resolve", response)
	})
	defer fetch.Release()
	defer js.Global().Set("fetch", js.Global().Get("fetch"))
	js.Global().Set("fetch", fetch)
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://example.invalid/media", nil)
	res, err := DirectMediaTransport().RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 206 || res.ContentLength != size || res.Header.Get("Content-Range") != "bytes 0-16777215/20000000" {
		t.Fatalf("lost range metadata: %+v", res)
	}
	var before, after runtime.MemStats
	var b [1]byte
	runtime.ReadMemStats(&before)
	if _, err := io.ReadFull(res.Body, b[:]); err != nil || b[0] != 17 {
		t.Fatalf("prefix: %v, %v", b, err)
	}
	runtime.ReadMemStats(&after)
	if delta := after.TotalAlloc - before.TotalAlloc; delta >= size/2 {
		t.Fatalf("reading one byte copied a large Fetch chunk into Wasm (%d bytes allocated)", delta)
	}
	if _, err := io.CopyN(io.Discard, res.Body, size-2); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(res.Body, b[:]); err != nil || b[0] != 42 {
		t.Fatalf("suffix: %v, %v", b, err)
	}
	if n, err := res.Body.Read(b[:]); n != 0 || err != io.EOF {
		t.Fatalf("end of stream: %d, %v", n, err)
	}
}

// The response never ends: waiting for arrayBuffer instead of streaming hangs.
func TestDirectMediaStartsBeforeEOF(t *testing.T) {
	setupMediaReader(t)
	original := js.Global().Get("fetch")
	defer js.Global().Set("fetch", original)
	canceled := make(chan struct{})
	closeStream := js.FuncOf(func(js.Value, []js.Value) any { close(canceled); return nil })
	defer closeStream.Release()
	start := js.FuncOf(func(_ js.Value, args []js.Value) any {
		b := js.Global().Get("Uint8Array").New(3)
		js.CopyBytesToJS(b, []byte("abc"))
		args[0].Call("enqueue", b)
		return nil
	})
	defer start.Release()
	fetch := js.FuncOf(func(_ js.Value, args []js.Value) any {
		opts := args[1]
		if opts.Get("credentials").String() != "omit" || opts.Get("mode").String() != "cors" || opts.Get("headers").Call("get", "Range").String() != "bytes=2-" {
			t.Error("media request lost its range or credential policy")
		}
		reader := js.Global().Get("ReadableStream").New(map[string]any{"start": start, "cancel": closeStream})
		return js.Global().Get("Promise").Call("resolve", js.Global().Get("Response").New(reader))
	})
	defer fetch.Release()
	js.Global().Set("fetch", fetch)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://example.invalid/media", nil)
	req.Header.Set("Range", "bytes=2-")
	res, err := DirectMediaTransport().RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var b [3]byte
	if _, err = io.ReadFull(res.Body, b[:]); err != nil || string(b[:]) != "abc" {
		t.Fatalf("prefix: %q %v", b, err)
	}
	read := make(chan error, 1)
	go func() {
		_, err := res.Body.Read(b[:])
		read <- err
	}()
	cancel()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("canceled stream still fetching")
	}
	select {
	case err := <-read:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("read after cancel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("body read blocked after cancellation")
	}
}
