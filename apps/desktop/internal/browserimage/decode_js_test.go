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
