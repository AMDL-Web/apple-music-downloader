//go:build js

package app

import (
	"errors"
	"image"
	"net/url"
	"syscall/js"
)

// Preserve full Retina/HiDPI physical canvas resolution (up to 4K width) so
// scrubbed playback frames stay crisp instead of being downscaled to 1x.
// Total frame memory is bounded by motionRecMaxBytes in flight_tune.go.
const wasmCaptureMaxWidth = 3840

// wireCapture bridges the browser canvas pixels directly into ui.App.CaptureFrame
// so the native Go Ctrl+Option+M motion debugger captures and scrubs frames in
// WASM builds without any external JS controller.
func (a *App) wireCapture() {
	var scratchCanvas, scratchCtx js.Value
	a.view.CaptureFrame = func() (*image.RGBA, error) {
		doc := js.Global().Get("document")
		if doc.IsUndefined() || doc.IsNull() {
			return nil, errors.New("document unavailable")
		}
		src := doc.Call("querySelector", "canvas")
		if src.IsUndefined() || src.IsNull() {
			return nil, errors.New("canvas unavailable")
		}
		sw := src.Get("width").Int()
		sh := src.Get("height").Int()
		if sw <= 0 || sh <= 0 {
			return nil, errors.New("canvas has zero size")
		}
		w, h := sw, sh
		if w > wasmCaptureMaxWidth {
			h = max(1, (sh*wasmCaptureMaxWidth)/sw)
			w = wasmCaptureMaxWidth
		}
		if scratchCanvas.IsUndefined() || scratchCanvas.IsNull() {
			scratchCanvas = doc.Call("createElement", "canvas")
			scratchCtx = scratchCanvas.Call("getContext", "2d", map[string]any{"willReadFrequently": true})
		}
		if scratchCtx.IsUndefined() || scratchCtx.IsNull() {
			return nil, errors.New("2d capture context unavailable")
		}
		if scratchCanvas.Get("width").Int() != w || scratchCanvas.Get("height").Int() != h {
			scratchCanvas.Set("width", w)
			scratchCanvas.Set("height", h)
		}
		scratchCtx.Call("drawImage", src, 0, 0, w, h)
		imgData := scratchCtx.Call("getImageData", 0, 0, w, h)
		data := imgData.Get("data")
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		if data.Length() != len(img.Pix) {
			return nil, errors.New("capture buffer size mismatch")
		}
		js.CopyBytesToGo(img.Pix, data)
		return img, nil
	}
}

// initialTuneOpen opens the Ctrl+Option+M motion debugger automatically when
// ?tune=1 is present in the browser URL.
func initialTuneOpen() bool {
	loc := js.Global().Get("location")
	if loc.IsUndefined() || loc.IsNull() {
		return false
	}
	search := loc.Get("search").String()
	if search == "" {
		return false
	}
	q, err := url.ParseQuery(search[1:])
	if err != nil {
		return false
	}
	v := q.Get("tune")
	return v == "1" || v == "true"
}
