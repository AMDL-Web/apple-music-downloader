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

func TestDirectMediaEnforcesManualRedirectSafety(t *testing.T) {
	setupMediaReader(t)
	g := js.Global()
	origFetch := g.Get("fetch")
	origLocation := g.Get("location")
	defer g.Set("fetch", origFetch)
	defer g.Set("location", origLocation)

	var seenRedirectOpt string
	var nextResp js.Value
	fetch := js.FuncOf(func(_ js.Value, args []js.Value) any {
		seenRedirectOpt = args[1].Get("redirect").String()
		return g.Get("Promise").Call("resolve", nextResp)
	})
	defer fetch.Release()
	g.Set("fetch", fetch)
	g.Set("location", map[string]any{"origin": "http://127.0.0.1:18080"})

	t.Run("passes redirect manual and blocks opaqueredirect", func(t *testing.T) {
		seenRedirectOpt = ""
		nextResp = js.ValueOf(map[string]any{
			"type":   "opaqueredirect",
			"status": 0,
		})
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://aod.itunes.apple.com/master.m3u8", nil)
		_, err := DirectMediaTransport().RoundTrip(req)
		if !errors.Is(err, ErrUnsafeBrowserRedirect) {
			t.Fatalf("opaqueredirect err = %v, want ErrUnsafeBrowserRedirect", err)
		}
		if seenRedirectOpt != "manual" {
			t.Fatalf("fetch redirect option = %q, want manual", seenRedirectOpt)
		}
	})

	t.Run("blocks unsafe visible 302 targets and allows Apple CDN 302", func(t *testing.T) {
		for _, target := range []string{
			"http://127.0.0.1:18081/secret",
			"http://169.254.169.254/latest/meta-data/",
			"file:///etc/passwd",
			"http://aod.itunes.apple.com/downgrade.m3u8",
			"https://evil.example/stolen.m3u8",
		} {
			nextResp = g.Get("Response").New(nil, map[string]any{
				"status":  302,
				"headers": map[string]any{"Location": target},
			})
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://aod.itunes.apple.com/master.m3u8", nil)
			if _, err := DirectMediaTransport().RoundTrip(req); !errors.Is(err, ErrUnsafeBrowserRedirect) {
				t.Errorf("302 -> %q err = %v, want ErrUnsafeBrowserRedirect", target, err)
			}
		}

		// Valid Apple CDN 302 is returned intact so http.Client.CheckRedirect can follow it.
		nextResp = g.Get("Response").New(nil, map[string]any{
			"status":  302,
			"headers": map[string]any{"Location": "https://aod-ssl.itunes.apple.com/master.m3u8"},
		})
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://aod.itunes.apple.com/master.m3u8", nil)
		res, err := DirectMediaTransport().RoundTrip(req)
		if err != nil {
			t.Fatalf("valid Apple CDN 302 err = %v", err)
		}
		_ = res.Body.Close()
		if res.StatusCode != 302 || res.Header.Get("Location") != "https://aod-ssl.itunes.apple.com/master.m3u8" {
			t.Fatalf("unexpected 302 response: status=%d loc=%q", res.StatusCode, res.Header.Get("Location"))
		}
	})

	t.Run("allows same-origin local media and blocks cross-origin loopback", func(t *testing.T) {
		nextResp = g.Get("Response").New("ok", map[string]any{"status": 200})
		sameReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:18080/api/v1/player/local/1", nil)
		res, err := DirectMediaTransport().RoundTrip(sameReq)
		if err != nil {
			t.Fatalf("same-origin local media err = %v", err)
		}
		_ = res.Body.Close()

		crossReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:19999/secret", nil)
		if _, err := DirectMediaTransport().RoundTrip(crossReq); !errors.Is(err, ErrUnsafeBrowserRedirect) {
			t.Fatalf("cross-origin loopback err = %v, want ErrUnsafeBrowserRedirect", err)
		}
	})
}
