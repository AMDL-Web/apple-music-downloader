package browsernet

import (
	"context"
	"io"
	"net/http"
	"syscall/js"
	"testing"
	"time"
)

// Run in a real browser. Go intentionally disables the Fetch transport in Node.
// The response never ends: waiting for arrayBuffer instead of streaming hangs.
func TestDirectMediaStartsBeforeEOF(t *testing.T) {
	if !js.Global().Get("document").Truthy() {
		t.Skip("requires a browser Fetch implementation")
	}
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
	cancel()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("canceled stream still fetching")
	}
}
