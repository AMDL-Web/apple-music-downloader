//go:build js && wasm

package alacrepair

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall/js"
	"time"
)

// newSecureHTTPClient builds a browser CORS fetch() client for js/wasm so
// standalone amdl-web can talk directly to user-configured HTTP(S) v2 repair
// endpoints without routing through a relay.
func newSecureHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: &wasmCORSRoundTripper{},
		Timeout:   timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return ErrUnsafeRedirect
		},
	}
}

type wasmCORSRoundTripper struct{}

func (t *wasmCORSRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if req.URL == nil {
		return nil, errors.New("alacrepair: browser transport requires http:// or https:// URL")
	}
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("alacrepair: browser transport requires http:// or https:// URL")
	}

	var bodyBytes []byte
	if req.Body != nil {
		var err error
		bodyBytes, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
	}

	g := js.Global()
	headers := g.Get("Headers").New()
	for _, key := range []string{"Content-Type", "Accept", "Authorization"} {
		if v := req.Header.Get(key); v != "" {
			headers.Call("set", key, v)
		}
	}

	controller := g.Get("AbortController").New()
	stop := context.AfterFunc(ctx, func() { controller.Call("abort") })
	defer stop()

	opts := map[string]any{
		"method":      req.Method,
		"mode":        "cors",
		"credentials": "omit",
		"redirect":    "error",
		"headers":     headers,
		"signal":      controller.Get("signal"),
	}
	if len(bodyBytes) > 0 {
		u8 := g.Get("Uint8Array").New(len(bodyBytes))
		js.CopyBytesToJS(u8, bodyBytes)
		opts["body"] = u8
	}

	respVal, err := awaitJSPromise(ctx, g.Call("fetch", req.URL.String(), opts))
	if err != nil {
		return nil, err
	}
	abVal, err := awaitJSPromise(ctx, respVal.Call("arrayBuffer"))
	if err != nil {
		return nil, err
	}
	u8Resp := g.Get("Uint8Array").New(abVal)
	respBytes := make([]byte, u8Resp.Get("byteLength").Int())
	if len(respBytes) > 0 {
		js.CopyBytesToGo(respBytes, u8Resp)
	}

	status := respVal.Get("status").Int()
	h := make(http.Header)
	if hdrs := respVal.Get("headers"); !hdrs.IsUndefined() && !hdrs.IsNull() {
		for _, k := range []string{"Content-Type", "X-Protocol-Version", "X-Request-Id"} {
			if v := hdrs.Call("get", k); !v.IsNull() && !v.IsUndefined() {
				h.Set(k, v.String())
			}
		}
	}
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(respBytes)),
		ContentLength: int64(len(respBytes)),
		Request:       req,
	}, nil
}

func awaitJSPromise(ctx context.Context, promise js.Value) (js.Value, error) {
	type res struct {
		val js.Value
		err error
	}
	ch := make(chan res, 1)
	var onResolve, onReject js.Func
	onResolve = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer onResolve.Release()
		defer onReject.Release()
		var v js.Value
		if len(args) > 0 {
			v = args[0]
		}
		ch <- res{val: v}
		return nil
	})
	onReject = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer onResolve.Release()
		defer onReject.Release()
		msg := "fetch failed"
		if len(args) > 0 {
			msg = js.Global().Get("String").Invoke(args[0]).String()
		}
		ch <- res{err: errors.New("alacrepair: " + msg)}
		return nil
	})
	promise.Call("then", onResolve, onReject)
	select {
	case <-ctx.Done():
		return js.Value{}, ctx.Err()
	case r := <-ch:
		return r.val, r.err
	}
}
