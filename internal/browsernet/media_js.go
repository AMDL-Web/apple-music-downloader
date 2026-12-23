package browsernet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall/js"
)

// net/http's Wasm streamReader copies an entire Fetch chunk to a new Go
// slice before serving even a one-byte read. WebKit can deliver tens of MiB
// at once. Keep the unread tail in JS and copy only into the caller's buffer.
func directBrowserFetch(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g := js.Global()
	headers := g.Get("Headers").New()
	if rng := req.Header.Get("Range"); rng != "" {
		// Headers.set throws synchronously for invalid bytes.
		if strings.IndexFunc(rng, func(r rune) bool { return r < ' ' || r > '~' }) >= 0 {
			return nil, errors.New("browsernet: invalid media Range")
		}
		headers.Call("set", "Range", rng)
	}
	controller := g.Get("AbortController").New()
	stop := context.AfterFunc(ctx, func() { controller.Call("abort") })
	raw, err := awaitFetch(g.Call("fetch", req.URL.String(), map[string]any{
		"method": req.Method, "credentials": "omit", "mode": "cors",
		"headers": headers, "signal": controller.Get("signal"),
	}))
	stop()
	if ctx.Err() != nil {
		controller.Call("abort")
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}

	status := raw.Get("status").Int()
	res := &http.Response{
		Request: req, StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header: make(http.Header), ContentLength: -1, Body: http.NoBody,
	}
	if raw.Get("redirected").Truthy() {
		if u, err := url.Parse(raw.Get("url").String()); err == nil {
			res.Request = req.Clone(ctx)
			res.Request.URL = u
		}
	}
	iter := raw.Get("headers").Call("entries")
	for {
		next := iter.Call("next")
		if next.Get("done").Bool() {
			break
		}
		pair := next.Get("value")
		res.Header.Add(pair.Index(0).String(), pair.Index(1).String())
	}
	if strings.EqualFold(res.Header.Get("Content-Encoding"), "gzip") {
		res.Uncompressed = true
		res.Header.Del("Content-Encoding")
		res.Header.Del("Content-Length")
	} else if length := res.Header.Get("Content-Length"); length != "" {
		n, err := strconv.ParseInt(length, 10, 64)
		if err != nil || n < 0 {
			controller.Call("abort")
			return nil, errors.New("browsernet: invalid media Content-Length")
		}
		res.ContentLength = n
	}
	if stream := raw.Get("body"); stream.Truthy() {
		b := &mediaBody{reader: stream.Call("getReader")}
		b.close = sync.OnceValue(func() error { return b.cancel(ctx.Err()) })
		b.stop = context.AfterFunc(ctx, func() { _ = b.close() })
		res.Body = b
	}
	return res, nil
}

func awaitFetch(p js.Value) (js.Value, error) {
	type result struct {
		value js.Value
		err   error
	}
	done := make(chan result, 1)
	ok := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- result{value: args[0]}
		return nil
	})
	defer ok.Release()
	fail := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- result{err: fmt.Errorf("browsernet: fetch: %s", js.Global().Get("String").Invoke(args[0]).String())}
		return nil
	})
	defer fail.Release()
	p.Call("then", ok, fail)
	r := <-done
	return r.value, r.err
}

type mediaBody struct {
	reader js.Value
	stop   func() bool
	close  func() error
	mu     sync.Mutex
	chunk  js.Value
	offset int
	err    error
}

func (b *mediaBody) Read(dst []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for !b.chunk.Truthy() && b.err == nil {
		if len(dst) == 0 {
			return 0, nil
		}
		b.mu.Unlock() // Close must be able to cancel a pending read.
		next, err := awaitFetch(b.reader.Call("read"))
		b.mu.Lock()
		if b.err != nil { // Close raced the pending read.
			return 0, b.err
		}
		switch {
		case err != nil:
			b.err = err
		case next.Get("done").Bool():
			b.err = io.EOF
		default:
			if chunk := next.Get("value"); chunk.Length() > 0 {
				b.chunk = chunk
			}
		}
	}
	if b.err != nil {
		return 0, b.err
	}
	src := b.chunk
	if b.offset != 0 {
		src = src.Call("subarray", b.offset, b.offset+len(dst))
	}
	n := js.CopyBytesToGo(dst, src)
	b.offset += n
	if b.offset == b.chunk.Length() {
		b.chunk, b.offset = js.Undefined(), 0
	}
	return n, nil
}

func (b *mediaBody) cancel(cause error) error {
	b.mu.Lock()
	if b.err != nil {
		b.mu.Unlock()
		return nil
	}
	if cause == nil {
		cause = io.ErrClosedPipe
	}
	b.chunk, b.err = js.Undefined(), cause
	b.mu.Unlock()
	_, err := awaitFetch(b.reader.Call("cancel"))
	return err
}

func (b *mediaBody) Close() error {
	b.stop()
	return b.close()
}
