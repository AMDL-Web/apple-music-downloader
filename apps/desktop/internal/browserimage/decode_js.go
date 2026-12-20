//go:build js

// Package browserimage lets the browser decode artwork and wallpapers without
// running a full image codec on the single Go/WASM event loop.
package browserimage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"sync"
	"syscall/js"
	"time"

	"amdl/internal/browserturn"
)

const previewMaxSide = 128

// Bitmap owns the decoded ImageBitmap until Close. Only the pixels of a
// requested thumbnail cross into Go memory.
type Bitmap struct {
	value         js.Value
	opaque        bool
	width, height int
	// Optional pre-extracted RGBA pixels transferred from artwork-worker.js.
	pixels        js.Value
	premultiplied bool
	// Optional pre-resized preview from artwork-worker.js.
	preview       js.Value
	previewPixels js.Value
	previewW      int
	previewH      int
}

// A browser can throw synchronously in addition to rejecting a promise.
// Return JS errors to the caller so it can use the Go decoder. Leave Go
// panics (programming errors) alone.
func catchException(err *error) {
	if v := recover(); v != nil {
		if e, ok := v.(js.Error); ok {
			*err = e
			return
		}
		panic(v)
	}
}

// Decode waits for a browser promise. Call it from a worker goroutine, never
// a synchronous JS event handler (which would keep the promise from running).
func jsInt(obj js.Value, prop string) int {
	if obj.Type() != js.TypeObject {
		return 0
	}
	v := obj.Get(prop)
	if v.Type() != js.TypeNumber {
		return 0
	}
	return v.Int()
}

func Decode(raw []byte, maxSide int) (_ *Bitmap, err error) {
	defer catchException(&err)
	g := js.Global()
	if g.Get("createImageBitmap").Type() != js.TypeFunction || g.Get("Blob").Type() != js.TypeFunction || g.Get("document").Type() != js.TypeObject {
		return nil, errors.New("browser image decoder unavailable")
	}
	data := g.Get("Uint8Array").New(len(raw))
	js.CopyBytesToJS(data, raw)
	blob := g.Get("Blob").New([]any{data})
	// Resizing the original in drawImage can still block getImageData for
	// tens of milliseconds per large cover. Hand the size to the decoder,
	// retaining Fit's bound for browsers without resize support.
	cfg, format, _ := image.DecodeConfig(bytes.NewReader(raw))
	opts := map[string]any{}
	if side := max(cfg.Width, cfg.Height); side > maxSide && maxSide > 0 {
		// Let the browser preserve the ratio, including any EXIF rotation.
		if cfg.Width >= cfg.Height {
			opts["resizeWidth"] = maxSide
		} else {
			opts["resizeHeight"] = maxSide
		}
		opts["resizeQuality"] = "high"
	}
	opaque := format == "jpeg"
	wantPreview := 0
	if maxSide > previewMaxSide {
		wantPreview = previewMaxSide
	}
	if reply, werr := decodeInWorker(blob, opts, opaque, wantPreview); werr == nil {
		bm := reply.Get("bitmap")
		b := &Bitmap{
			value:         bm,
			opaque:        opaque,
			width:         jsInt(reply, "width"),
			height:        jsInt(reply, "height"),
			premultiplied: reply.Get("premultiplied").Truthy(),
		}
		if (b.width <= 0 || b.height <= 0) && bm.Truthy() {
			b.width, b.height = jsInt(bm, "width"), jsInt(bm, "height")
		}
		if px := reply.Get("pixels"); px.Truthy() {
			b.pixels = px
		}
		if pv := reply.Get("preview"); pv.Truthy() {
			b.preview = pv
		}
		if pp := reply.Get("previewPixels"); pp.Truthy() {
			b.previewPixels = pp
		}
		b.previewW = jsInt(reply, "previewWidth")
		b.previewH = jsInt(reply, "previewHeight")
		return b, nil
	}
	type result struct {
		value js.Value
		err   error
	}
	done := make(chan result, 1)
	success := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- result{value: args[0]}
		return nil
	})
	defer success.Release()
	failure := js.FuncOf(func(_ js.Value, args []js.Value) any {
		err := errors.New("browser image decode failed")
		if len(args) > 0 {
			err = fmt.Errorf("createImageBitmap: %v", args[0])
		}
		done <- result{err: err}
		return nil
	})
	defer failure.Release()
	g.Call("createImageBitmap", blob, opts).Call("then", success, failure)
	r := <-done
	if r.err != nil {
		return nil, r.err
	}
	// JPEG is opaque. Avoid a separate pixel pass for these frequent covers.
	return &Bitmap{
		value:  r.value,
		opaque: opaque,
		width:  r.value.Get("width").Int(),
		height: r.value.Get("height").Int(),
	}, nil
}

func (b *Bitmap) Close() {
	if b.preview.Truthy() {
		b.preview.Call("close")
		b.preview = js.Undefined()
	}
	if b.value.Truthy() {
		b.value.Call("close")
		b.value = js.Undefined()
	}
	b.pixels = js.Undefined()
	b.previewPixels = js.Undefined()
}

var (
	fitBurstMu    sync.Mutex
	fitBurstStart time.Time
	fitBurstCount int
	fitLastAt     time.Time
)

func maybeYieldFitBurst() {
	now := time.Now()
	fitBurstMu.Lock()
	if now.Sub(fitLastAt) > 16*time.Millisecond {
		fitBurstStart = now
		fitBurstCount = 0
	}
	fitLastAt = now
	fitBurstCount++
	yield := fitBurstCount >= 3 && now.Sub(fitBurstStart) >= 4*time.Millisecond
	if yield {
		fitBurstCount = 0
		fitBurstStart = now
	}
	fitBurstMu.Unlock()
	if yield {
		browserturn.Yield(context.Background())
		fitBurstMu.Lock()
		fitLastAt = time.Now()
		fitBurstMu.Unlock()
	}
}

func copyPixelsRGBA(buf js.Value, w, h int, needPremultiply bool) *image.RGBA {
	u8 := buf
	u8Ctor := js.Global().Get("Uint8Array")
	if !u8.InstanceOf(u8Ctor) {
		u8 = u8Ctor.New(buf)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	js.CopyBytesToGo(img.Pix, u8)
	if needPremultiply {
		// getImageData returns straight alpha. MyGo reads premultiplied pixels.
		for i := 3; i < len(img.Pix); i += 4 {
			if a := int(img.Pix[i]); a != 255 {
				for j := i - 3; j < i; j++ {
					img.Pix[j] = byte((int(img.Pix[j])*a + 127) / 255)
				}
			}
		}
	}
	return img
}

// Fit returns a premultiplied RGBA image at its original aspect ratio,
// never larger than maxSide. Prefers pre-decoded worker pixels when available
// to skip main-thread drawImage/getImageData readbacks.
func (b *Bitmap) Fit(maxSide int) (_ *image.RGBA, err error) {
	defer catchException(&err)
	w, h := b.width, b.height
	if w <= 0 || h <= 0 {
		w, h = b.value.Get("width").Int(), b.value.Get("height").Int()
		b.width, b.height = w, h
	}
	if w <= 0 || h <= 0 || maxSide <= 0 {
		return nil, errors.New("invalid bitmap size")
	}
	if side := max(w, h); side > maxSide {
		w, h = max(1, w*maxSide/side), max(1, h*maxSide/side)
	}
	needPremultiply := !b.opaque && !b.premultiplied
	switch {
	case b.pixels.Truthy() && w == b.width && h == b.height:
		img := copyPixelsRGBA(b.pixels, w, h, needPremultiply)
		maybeYieldFitBurst()
		return img, nil
	case b.previewPixels.Truthy() && w == b.previewW && h == b.previewH:
		img := copyPixelsRGBA(b.previewPixels, w, h, needPremultiply)
		maybeYieldFitBurst()
		return img, nil
	}
	src := b.value
	if b.preview.Truthy() && b.previewW > 0 && b.previewH > 0 && w == b.previewW && h == b.previewH {
		src = b.preview
	}
	data, err := readBitmapPixels(src, w, h, b.opaque)
	if err != nil {
		return nil, err
	}
	img := copyPixelsRGBA(data, w, h, !b.opaque)
	maybeYieldFitBurst()
	return img, nil
}

// Keep a canvas for a grid tile and another for its preview. These two
// sizes alternate for almost every cover. Taking the slot gives one
// decoder exclusive use, without blocking another decoder on a JS call.
// Larger detail art is read once and never retained here.
type readback struct {
	w, h int
	ctx  js.Value
}

var (
	previewCanvas = make(chan readback, 1)
	tileCanvas    = make(chan readback, 1)
)

func readBitmapPixels(src js.Value, w, h int, opaque bool) (js.Value, error) {
	var slot chan readback
	switch {
	case max(w, h) <= previewMaxSide:
		slot = previewCanvas
	case max(w, h) <= 512:
		slot = tileCanvas
	}
	var r readback
	select {
	case r = <-slot:
	default:
	}
	if r.w < w || r.h < h {
		canvas := js.Global().Get("document").Call("createElement", "canvas")
		canvas.Set("width", w)
		canvas.Set("height", h)
		ctx := canvas.Call("getContext", "2d", map[string]any{"willReadFrequently": true})
		if !ctx.Truthy() {
			return js.Value{}, errors.New("canvas 2d unavailable")
		}
		ctx.Set("imageSmoothingQuality", "high")
		r = readback{w, h, ctx}
	} else if !opaque {
		// drawImage uses source-over, so transparent pixels would otherwise
		// show part of the previous cover.
		r.ctx.Call("clearRect", 0, 0, w, h)
	}
	r.ctx.Call("drawImage", src, 0, 0, w, h)
	data := r.ctx.Call("getImageData", 0, 0, w, h).Get("data")
	// ImageData owns a copy. A failed readback must discard its context.
	select {
	case slot <- r:
	default:
	}
	return data, nil
}
