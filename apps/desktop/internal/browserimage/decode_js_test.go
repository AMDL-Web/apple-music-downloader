//go:build js

package browserimage

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"syscall/js"
	"testing"
)

func TestBitmapFitReturnsPremultipliedPixels(t *testing.T) {
	t.Parallel()
	g := js.Global()
	if g.Get("document").IsUndefined() || g.Get("createImageBitmap").Type() != js.TypeFunction {
		t.Skip("requires an ImageBitmap decoder and a canvas")
	}
	m := image.NewNRGBA(image.Rect(0, 0, 90, 60))
	for y := range 60 {
		for x := range 90 {
			m.SetNRGBA(x, y, color.NRGBA{R: 255, G: 128, A: 128})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, m); err != nil {
		t.Fatal(err)
	}
	b, err := Decode(buf.Bytes(), 45)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, side := range []int{45, 30} {
		p, err := b.Fit(side)
		if err != nil {
			t.Fatal(err)
		}
		if p.Rect != image.Rect(0, 0, side, side*2/3) {
			t.Fatalf("fit(%d) = %v", side, p.Rect)
		}
		c := p.RGBAAt(side/2, side/3)
		if c.R != c.A || c.A != 128 || c.G < 63 || c.G > 65 || c.B != 0 {
			t.Fatalf("want half-opaque orange, got %#v", c)
		}
	}
}

// A sandboxed page or an unsupported option may throw synchronously,
// before a promise can be returned. Treat it like a rejected decode.
func TestDecoderSynchronousFailure(t *testing.T) {
	g := js.Global()
	decoder := g.Get("createImageBitmap")
	if decoder.Type() != js.TypeFunction || g.Get("document").IsUndefined() {
		t.Skip("requires a browser")
	}
	g.Set("createImageBitmap", g.Get("JSON").Get("parse"))
	defer g.Set("createImageBitmap", decoder)
	if b, err := Decode([]byte("not an image"), 32); err == nil || b != nil {
		t.Errorf("decoder returned (%v, %v) after a JS exception", b, err)
	}
}

// The main-thread decoder must not be needed for the large originals when
// the page can start a decode worker. The short side must follow the long side.
func TestOffThreadResize(t *testing.T) {
	g := js.Global()
	decoder := g.Get("createImageBitmap")
	if decoder.Type() != js.TypeFunction || g.Get("document").IsUndefined() || g.Get("Worker").Type() != js.TypeFunction {
		t.Skip("requires browser workers")
	}
	if meta := g.Get("document").Call("querySelector", `meta[name="amdl-artwork-worker"]`); !meta.Truthy() || !meta.Get("content").Truthy() {
		t.Skip("requires the desktop page's artwork worker")
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1200, 1800))); err != nil {
		t.Fatal(err)
	}
	g.Set("createImageBitmap", g.Get("JSON").Get("parse"))
	defer g.Set("createImageBitmap", decoder)
	b, err := Decode(buf.Bytes(), 900)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if w, h := b.value.Get("width").Int(), b.value.Get("height").Int(); w != 600 || h != 900 {
		t.Fatalf("worker returned %dx%d, want 600x900", w, h)
	}
}

// A page of covers alternates a grid tile and its smaller preview. Reuse
// the readback canvases without compositing a new cover over the last one.
func TestRepeatedReadbackIsBoundedAndClearsTransparency(t *testing.T) {
	doc := js.Global().Get("document")
	if doc.IsUndefined() || js.Global().Get("createImageBitmap").Type() != js.TypeFunction {
		t.Skip("requires a browser")
	}
	create := doc.Get("createElement")
	count := 0
	wrapped := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if args[0].String() == "canvas" {
			count++
		}
		return create.Call("call", doc, args[0])
	})
	defer wrapped.Release()
	if doc.Call("hasOwnProperty", "createElement").Bool() {
		defer doc.Set("createElement", create)
	} else {
		defer doc.Delete("createElement")
	}
	doc.Set("createElement", wrapped)
	for _, pixel := range []color.NRGBA{{R: 255, A: 255}, {}, {B: 255, A: 128}} {
		img := image.NewNRGBA(image.Rect(0, 0, 192, 192))
		for y := range 192 {
			for x := range 192 {
				img.SetNRGBA(x, y, pixel)
			}
		}
		var raw bytes.Buffer
		if err := png.Encode(&raw, img); err != nil {
			t.Fatal(err)
		}
		b, err := Decode(raw.Bytes(), 192)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		for _, size := range []int{192, 128} {
			got, err := b.Fit(size)
			if err != nil {
				t.Fatal(err)
			}
			want := color.RGBAModel.Convert(pixel).(color.RGBA)
			if c := got.RGBAAt(size/2, size/2); c != want {
				t.Fatalf("Fit(%d) pixel %v, want %v", size, c, want)
			}
		}
	}
	if count > 2 {
		t.Fatalf("made %d canvases for two alternating readback sizes", count)
	}
}
