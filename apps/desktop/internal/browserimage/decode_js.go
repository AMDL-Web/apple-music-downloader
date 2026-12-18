//go:build js

// Package browserimage lets the browser decode artwork and wallpapers without
// running a full image codec on the single Go/WASM event loop.
package browserimage

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"syscall/js"
)

// Bitmap owns the decoded ImageBitmap until Close. Only the pixels of a
// requested thumbnail cross into Go memory.
type Bitmap struct {
	value  js.Value
	opaque bool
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
		if v, err := resize(blob, opts); err == nil {
			return &Bitmap{value: v, opaque: format == "jpeg"}, nil
		}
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
	return &Bitmap{value: r.value, opaque: format == "jpeg"}, nil
}

func (b *Bitmap) Close() { b.value.Call("close") }

// Fit returns a premultiplied RGBA image at its original aspect ratio,
// never larger than maxSide. A readback canvas avoids the GPU round trip.
func (b *Bitmap) Fit(maxSide int) (_ *image.RGBA, err error) {
	defer catchException(&err)
	w, h := b.value.Get("width").Int(), b.value.Get("height").Int()
	if w <= 0 || h <= 0 || maxSide <= 0 {
		return nil, errors.New("invalid bitmap size")
	}
	if side := max(w, h); side > maxSide {
		w, h = max(1, w*maxSide/side), max(1, h*maxSide/side)
	}
	data, err := b.readPixels(w, h)
	if err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	js.CopyBytesToGo(img.Pix, data)
	if !b.opaque {
		// getImageData returns straight alpha. MyGo reads premultiplied pixels.
		for i := 3; i < len(img.Pix); i += 4 {
			if a := int(img.Pix[i]); a != 255 {
				for j := i - 3; j < i; j++ {
					img.Pix[j] = byte((int(img.Pix[j])*a + 127) / 255)
				}
			}
		}
	}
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

func (b *Bitmap) readPixels(w, h int) (js.Value, error) {
	var slot chan readback
	switch {
	case max(w, h) <= 128:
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
	} else if !b.opaque {
		// drawImage uses source-over, so transparent pixels would otherwise
		// show part of the previous cover.
		r.ctx.Call("clearRect", 0, 0, w, h)
	}
	r.ctx.Call("drawImage", b.value, 0, 0, w, h)
	data := r.ctx.Call("getImageData", 0, 0, w, h).Get("data")
	// ImageData owns a copy. A failed readback must discard its context.
	select {
	case slot <- r:
	default:
	}
	return data, nil
}
