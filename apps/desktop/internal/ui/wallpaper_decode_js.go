//go:build js

package ui

import (
	"fmt"
	"image"
	"syscall/js"

	"github.com/egoist/mygo/ui"
)

const wallpaperMaxSideJS = 1920

// decodeWallpaperEntry decodes raw image bytes using the browser's off-main-thread
// createImageBitmap decoder so large 4K custom wallpapers never block the single
// WASM/JS event loop or freeze animations during page load. When needFull is
// false (blur > 0), only the compact float32 thumbnail is read back (< 1ms on
// the main thread) and raw bytes are retained for lazy full-res decode if the
// user later sets blur to 0.
func decodeWallpaperEntry(raw []byte, needFull bool) (*wallpaperEntry, error) {
	if !browserImageDecodeReady() {
		return decodeWallpaperEntryGo(raw, needFull)
	}
	ib, err := createImageBitmap(raw)
	if err != nil {
		return decodeWallpaperEntryGo(raw, needFull)
	}
	defer ib.Call("close")

	w := ib.Get("width").Int()
	h := ib.Get("height").Int()
	if w <= 0 || h <= 0 {
		return decodeWallpaperEntryGo(raw, needFull)
	}
	sw, sh := fitInside(w, h, wallpaperSmallSide)
	smallPix, err := rasterizeImageBitmap(ib, sw, sh)
	if err != nil {
		return decodeWallpaperEntryGo(raw, needFull)
	}
	small := rgbaBytesToFloatRGB(smallPix, sw, sh)

	var bmp *ui.Bitmap
	var keepRaw []byte
	if needFull {
		nw, nh := fitInside(w, h, wallpaperMaxSideJS)
		fullPix, err := rasterizeImageBitmap(ib, nw, nh)
		if err != nil {
			return decodeWallpaperEntryGo(raw, true)
		}
		bmp = ui.NewBitmap(&image.RGBA{
			Pix:    fullPix,
			Stride: nw * 4,
			Rect:   image.Rect(0, 0, nw, nh),
		})
	} else {
		keepRaw = raw
	}
	return &wallpaperEntry{
		bmp:    bmp,
		small:  small,
		sw:     sw,
		sh:     sh,
		raw:    keepRaw,
		loaded: true,
	}, nil
}

func decodeWallpaperFull(raw []byte) (*ui.Bitmap, error) {
	if !browserImageDecodeReady() {
		return decodeWallpaperFullGo(raw)
	}
	ib, err := createImageBitmap(raw)
	if err != nil {
		return decodeWallpaperFullGo(raw)
	}
	defer ib.Call("close")

	w := ib.Get("width").Int()
	h := ib.Get("height").Int()
	if w <= 0 || h <= 0 {
		return decodeWallpaperFullGo(raw)
	}
	nw, nh := fitInside(w, h, wallpaperMaxSideJS)
	fullPix, err := rasterizeImageBitmap(ib, nw, nh)
	if err != nil {
		return decodeWallpaperFullGo(raw)
	}
	return ui.NewBitmap(&image.RGBA{
		Pix:    fullPix,
		Stride: nw * 4,
		Rect:   image.Rect(0, 0, nw, nh),
	}), nil
}

func browserImageDecodeReady() bool {
	g := js.Global()
	if g.Get("createImageBitmap").Type() != js.TypeFunction {
		return false
	}
	if g.Get("Blob").Type() != js.TypeFunction || g.Get("Uint8Array").Type() != js.TypeFunction {
		return false
	}
	doc := g.Get("document")
	return doc.Type() == js.TypeObject && doc.Get("createElement").Type() == js.TypeFunction
}

func createImageBitmap(raw []byte) (js.Value, error) {
	g := js.Global()
	u8 := g.Get("Uint8Array").New(len(raw))
	js.CopyBytesToJS(u8, raw)
	parts := g.Get("Array").New(1)
	parts.SetIndex(0, u8)
	blob := g.Get("Blob").New(parts)

	type result struct {
		val js.Value
		err error
	}
	ch := make(chan result, 1)
	var okFn, errFn js.Func
	okFn = js.FuncOf(func(_ js.Value, args []js.Value) any {
		var v js.Value
		if len(args) > 0 {
			v = args[0]
		}
		ch <- result{val: v}
		return nil
	})
	errFn = js.FuncOf(func(_ js.Value, args []js.Value) any {
		msg := "createImageBitmap failed"
		if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
			msg = args[0].Call("toString").String()
		}
		ch <- result{err: fmt.Errorf("wallpaper: %s", msg)}
		return nil
	})
	defer okFn.Release()
	defer errFn.Release()

	g.Call("createImageBitmap", blob).Call("then", okFn, errFn)
	res := <-ch
	if res.err != nil {
		return js.Undefined(), res.err
	}
	if res.val.IsUndefined() || res.val.IsNull() {
		return js.Undefined(), fmt.Errorf("wallpaper: empty ImageBitmap")
	}
	return res.val, nil
}

func rasterizeImageBitmap(ib js.Value, w, h int) ([]byte, error) {
	doc := js.Global().Get("document")
	canvas := doc.Call("createElement", "canvas")
	canvas.Set("width", w)
	canvas.Set("height", h)
	ctx := canvas.Call("getContext", "2d")
	if ctx.IsUndefined() || ctx.IsNull() {
		return nil, fmt.Errorf("wallpaper: canvas 2d unavailable")
	}
	ctx.Set("imageSmoothingEnabled", true)
	ctx.Set("imageSmoothingQuality", "high")
	ctx.Call("drawImage", ib, 0, 0, w, h)
	imgData := ctx.Call("getImageData", 0, 0, w, h)
	data := imgData.Get("data")
	u8 := js.Global().Get("Uint8Array").New(data.Get("buffer"), data.Get("byteOffset"), data.Get("byteLength"))
	buf := make([]byte, w*h*4)
	js.CopyBytesToGo(buf, u8)
	return buf, nil
}
