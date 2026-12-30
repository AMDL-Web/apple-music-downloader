package widgets

import (
	"math"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

// SoftShadow renders a Gaussian-blurred rounded-rectangle shadow (or glow) in
// float32 with IGN dithering so dark smooth grounds and wallpapers stay free of
// 8-bit hardware-blend staircase banding.
//
// When Ground has alpha == 255 (solid opaque background), it composites
// directly against Ground in a single 0-FBO fragment pass with zero backdrop
// reads. When Ground is transparent (alpha == 0, e.g. over a wallpaper, radial
// glow, or translucent glass layer), it composites against the live backdrop
// via backdropAt in float32.
type SoftShadow struct {
	OffsetX float32
	OffsetY float32
	Blur    float32
	Spread  float32
	Radius  float32
	Color   s.Color
	Ground  s.Color
	// Pad overrides the auto-expanded halo padding in DIPs when > 0, keeping
	// layout bounds steady while Blur/Offset animate (e.g. breathing glow or
	// drag-over lift).
	Pad float32
}

func (sh SoftShadow) pad() float32 {
	if sh.Pad > 0 {
		return sh.Pad
	}
	reach := float64(sh.Blur)*1.75 + max(0, float64(sh.Spread)) + max(math.Abs(float64(sh.OffsetX)), math.Abs(float64(sh.OffsetY)))
	return float32(math.Ceil(reach))
}

func (sh SoftShadow) active() bool {
	return sh.Color.A > 0 && sh.Blur > 0.001
}

// cutoutGLSL returns 1 outside the caster rounded rect and 0 inside it, with a
// 1-DIP antialiased edge matching MyGo's native outer BoxShadow cutout so
// translucent glass cards never darken their own interior.
const cutoutGLSL = `
func shadowCutout(p vec2, rect vec4, radius float) float {
	h := rect.zw * 0.5
	r := min(radius, min(h.x, h.y))
	q := abs(p - (rect.xy + h)) - (h - vec2(r))
	sd := length(max(q, vec2(0.0))) + min(max(q.x, q.y), 0.0) - r
	return smoothstep(-0.5, 0.5, sd)
}
`

// softShadowSolid composites directly onto a known opaque Ground in float32
// with zero FBOs and zero backdrop copies.
var softShadowSolid = MustPrepareShader(`package main

var Ground vec4
var ShadowRect vec4
var CutoutRect vec4
var ShadowParams vec4 // x = sigma (blur / 2), y = shadow radius, z = cutout radius
var ShadowColor vec4
` + boxShadowGLSL + cutoutGLSL + `
func Fragment(dst vec4, pos vec2) vec4 {
	cut := shadowCutout(pos, CutoutRect, ShadowParams.z)
	if cut <= 0.0001 {
		return vec4(0.0)
	}
	sa := ShadowColor.a * boxShadow(pos, ShadowRect, ShadowParams.x, ShadowParams.y) * cut
	if sa <= 0.0001 {
		return vec4(0.0)
	}
	c := mix(Ground.rgb, ShadowColor.rgb, sa)
	return finishBackdrop(vec4(c, 1.0), dst.xy)
}
` + BackdropOutput)

// softShadowBackdrop composites onto an arbitrary live backdrop (wallpaper,
// radial glow, or translucent offscreen glass card) in float32 before a single
// dithered 8-bit quantization.
var softShadowBackdrop = MustCompileBackdrop(`package main

var ShadowRect vec4
var CutoutRect vec4
var ShadowParams vec4 // x = sigma (blur / 2), y = shadow radius, z = cutout radius
var ShadowColor vec4
` + boxShadowGLSL + cutoutGLSL + `
func Fragment(dst vec4, pos vec2) vec4 {
	cut := shadowCutout(pos, CutoutRect, ShadowParams.z)
	if cut <= 0.0001 {
		return vec4(0.0)
	}
	sa := ShadowColor.a * boxShadow(pos, ShadowRect, ShadowParams.x, ShadowParams.y) * cut
	if sa <= 0.0001 {
		return vec4(0.0)
	}
	bg := backdropAt(pos)
	if bg.a >= 0.999 {
		c := mix(bg.rgb, ShadowColor.rgb, sa)
		return finishBackdrop(vec4(c, 1.0), dst.yx)
	}
	// Inside a translucent offscreen layer (e.g. a modal scrim with
	// wallpaperScrimSurface or a Settings wallpaperGlass card), MyGo blends
	// our output via SrcOver onto the layer, which wallpaperGlass later
	// composites in float32 over the wallpaper. Output only the premultiplied
	// shadow contribution (never re-adding bg) with IGN dither scaled for the
	// remaining (1 - bg.a) headroom so the layer alpha stays staircase-free.
	fracA := abs(sa*255.0 - floor(sa*255.0+0.5))
	maskA := clamp(fracA*250.0, 0.0, 1.0)
	n := (fract(52.982919*fract(dot(dst.xy, vec2(0.06711056, 0.00583715)))) - 0.5) * maskA * ((254.0 / 255.0) / 255.0)
	da := clamp(sa + n / max(1.0 - bg.a, 0.25), 0.0, 1.0)
	return vec4(ShadowColor.rgb * da, da)
}
`)

var (
	softSolidGround = softShadowSolid.Uniform("Ground")
	softSolidRect   = softShadowSolid.Uniform("ShadowRect")
	softSolidCutout = softShadowSolid.Uniform("CutoutRect")
	softSolidParams = softShadowSolid.Uniform("ShadowParams")
	softSolidColor  = softShadowSolid.Uniform("ShadowColor")

	softBGRect   = softShadowBackdrop.Uniform("ShadowRect")
	softBGCutout = softShadowBackdrop.Uniform("CutoutRect")
	softBGParams = softShadowBackdrop.Uniform("ShadowParams")
	softBGColor  = softShadowBackdrop.Uniform("ShadowColor")
)

func drawSoftShadowRect(p *ui.Painter, r ui.Rect, cast ui.Rect, sh SoftShadow, solidVals, bgVals *shader.Values) {
	if !sh.active() {
		return
	}
	x := cast.X + sh.OffsetX - sh.Spread
	y := cast.Y + sh.OffsetY - sh.Spread
	w := cast.W + 2*sh.Spread
	h := cast.H + 2*sh.Spread
	if w <= 0 || h <= 0 {
		return
	}
	rad := max(float32(0), sh.Radius+sh.Spread)
	sigma := sh.Blur * 0.5
	if sh.Ground.A == 255 {
		solidVals.Color(softSolidGround, sh.Ground).
			Vec4(softSolidRect, x, y, w, h).
			Vec4(softSolidCutout, cast.X, cast.Y, cast.W, cast.H).
			Vec4(softSolidParams, sigma, rad, sh.Radius, 0).
			Color(softSolidColor, sh.Color)
		softShadowSolid.Draw(p, r, shader.Options{Values: solidVals})
		return
	}
	bgVals.Vec4(softBGRect, x, y, w, h).
		Vec4(softBGCutout, cast.X, cast.Y, cast.W, cast.H).
		Vec4(softBGParams, sigma, rad, sh.Radius, 0).
		Color(softBGColor, sh.Color)
	softShadowBackdrop.Draw(p, r, shader.Options{Values: bgVals})
}

// SoftShadowPainter reuses shader uniform buffers for custom Draw callbacks
// that paint a float32-dithered shadow directly behind a custom vector shape.
type SoftShadowPainter struct {
	solidVals *shader.Values
	bgVals    *shader.Values
}

// Draw paints sh around cast (in p's coordinate space), clipped to bounds.
func (sp *SoftShadowPainter) Draw(p *ui.Painter, bounds, cast ui.Rect, sh SoftShadow) {
	if !sh.active() || cast.W <= 0 || cast.H <= 0 {
		return
	}
	if sp.solidVals == nil {
		sp.solidVals = softShadowSolid.NewValues()
		sp.bgVals = softShadowBackdrop.NewValues()
	}
	pad := sh.pad()
	x0 := max(bounds.X, cast.X-pad)
	y0 := max(bounds.Y, cast.Y-pad)
	x1 := min(bounds.X+bounds.W, cast.X+cast.W+pad)
	y1 := min(bounds.Y+bounds.H, cast.Y+cast.H+pad)
	if x1 <= x0 || y1 <= y0 {
		return
	}
	sub := ui.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
	localCast := ui.Rect{X: cast.X - x0, Y: cast.Y - y0, W: cast.W, H: cast.H}
	drawSoftShadowRect(p, sub, localCast, sh, sp.solidVals, sp.bgVals)
}

// ShowSoftShadowStatic mounts an absolute, pass-through shadow layer behind
// its parent's subsequent children for a fixed SoftShadow without registering
// any reactive effect.
func ShowSoftShadowStatic(sh SoftShadow) ui.Element {
	pad := sh.pad()
	solidVals := softShadowSolid.NewValues()
	bgVals := softShadowBackdrop.NewValues()

	el := ui.Box().PassThrough(true).Style(
		s.Position(s.Absolute),
		s.Left(-pad), s.Top(-pad), s.Right(-pad), s.Bottom(-pad),
	)
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		cast := ui.Rect{X: pad, Y: pad, W: r.W - 2*pad, H: r.H - 2*pad}
		if cast.W <= 0 || cast.H <= 0 {
			return
		}
		drawSoftShadowRect(p, r, cast, sh, solidVals, bgVals)
	})
	return el
}

// ShowSoftShadow mounts an absolute, pass-through shadow layer behind its
// parent's subsequent children whose SoftShadow reads reactive signals or
// animations. For constant shadows, use ShowSoftShadowStatic instead.
func ShowSoftShadow(read func() SoftShadow) ui.Element {
	sh0 := ui.Untrack(read)
	pad := sh0.pad()
	solidVals := softShadowSolid.NewValues()
	bgVals := softShadowBackdrop.NewValues()
	cur := sh0

	el := ui.Box().PassThrough(true).Style(
		s.Position(s.Absolute),
		s.Left(-pad), s.Top(-pad), s.Right(-pad), s.Bottom(-pad),
	)
	ui.Effect(func() {
		next := read()
		if next != cur {
			cur = next
			el.Repaint()
		}
	})
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		cast := ui.Rect{X: pad, Y: pad, W: r.W - 2*pad, H: r.H - 2*pad}
		if cast.W <= 0 || cast.H <= 0 {
			return
		}
		drawSoftShadowRect(p, r, cast, cur, solidVals, bgVals)
	})
	return el
}

// ShowSoftShadowFor mounts a full-container pass-through shadow layer that
// tracks target's live Bounds() (e.g. a modal dialog panel painted over its
// backdrop scrim).
func ShowSoftShadowFor(target ui.Element, read func() SoftShadow) ui.Element {
	el := ui.Box().PassThrough(true).Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
	)
	BindSoftShadowFor(el, target, read)
	return el
}

// BindSoftShadowFor draws a float32-dithered shadow for target directly on
// host's Draw pass (after host's Background, before host's children such as
// target). Ideal for modal backdrops where target is already a child of host.
func BindSoftShadowFor(host, target ui.Element, read func() SoftShadow) {
	sh0 := ui.Untrack(read)
	solidVals := softShadowSolid.NewValues()
	bgVals := softShadowBackdrop.NewValues()
	cur := sh0

	targetSize := target.Size()
	ui.Effect(func() {
		_ = targetSize.Get()
		next := read()
		cur = next
		host.Repaint()
	})
	host.Draw(func(p *ui.Painter, r ui.Rect) {
		if !cur.active() || !target.Valid() {
			return
		}
		tb := target.Bounds()
		eb := host.Bounds()
		if tb.W <= 0 || tb.H <= 0 {
			return
		}
		pad := cur.pad()
		localX := tb.X - eb.X
		localY := tb.Y - eb.Y
		// Restrict shader draw rect strictly to the shadow's padded bounding
		// box so backdropAt only touches the shadow halo, never the full screen.
		x0 := max(float32(0), localX-pad)
		y0 := max(float32(0), localY-pad)
		x1 := min(r.W, localX+tb.W+pad)
		y1 := min(r.H, localY+tb.H+pad)
		if x1 <= x0 || y1 <= y0 {
			return
		}
		sub := ui.Rect{X: r.X + x0, Y: r.Y + y0, W: x1 - x0, H: y1 - y0}
		cast := ui.Rect{X: localX - x0, Y: localY - y0, W: tb.W, H: tb.H}
		drawSoftShadowRect(p, sub, cast, cur, solidVals, bgVals)
	})
}
