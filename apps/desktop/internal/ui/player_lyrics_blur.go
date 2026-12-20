package ui

import (
	"math"
	"runtime"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/apps/desktop/internal/widgets"
)

// lyricBlurMode controls which lyric blur implementation runs.
// Production defaults to native Element.Blur on desktop and pre-baked true
// 2-pass separable Gaussian canvases on js/wasm (zero per-frame FBO passes).
type lyricBlurMode uint8

const (
	lyricBlurAuto     lyricBlurMode = iota // native Blur on desktop, pre-baked Gaussian on js/wasm
	lyricBlurPrebaked                      // force Wasm pre-baked Gaussian path (for tests/comparisons)
	lyricBlurOff                           // force old no-blur Wasm baseline (for tests/comparisons)
)

// lyricBlurModeForTest overrides lyricBlurAuto inside tests and visual
// comparisons; zero in production.
var lyricBlurModeForTest lyricBlurMode

func usePrebakedLyricBlur() bool {
	switch lyricBlurModeForTest {
	case lyricBlurPrebaked:
		return true
	case lyricBlurOff:
		return false
	default:
		return runtime.GOOS == "js"
	}
}

func useNativeLyricBlur() bool {
	switch lyricBlurModeForTest {
	case lyricBlurPrebaked, lyricBlurOff:
		return false
	default:
		return runtime.GOOS != "js"
	}
}

// lyricGaussPassShader executes one 1D pass (horizontal or vertical) of an
// exact 21-tap separable Gaussian blur over image0. Using normalized UVs lets
// the same pass cleanly downsample 1x text to 0.5x halo canvases with hardware
// bilinear filtering.
var lyricGaussPassShader = widgets.MustPrepareShader(`package main

var Dir vec2    // (1, 0) horizontal, (0, 1) vertical
var Sigma float // standard deviation in destination canvas pixels

func Fragment(dst vec4, pos vec2) vec4 {
	srcSize := image0Size()
	dstSize := rectSize()
	uv := pos / dstSize
	if Sigma <= 0.05 {
		in0 := step(vec2(0.0), uv) - step(vec2(1.0), uv)
		return image0Sample(uv*srcSize) * (in0.x * in0.y)
	}
	stepSrc := Dir * (srcSize / dstSize)
	inv2s2 := 0.5 / (Sigma * Sigma)
	sum := vec4(0.0)
	wSum := 0.0
	for i := -10; i <= 10; i++ {
		fi := float(i)
		w := exp(-fi * fi * inv2s2)
		p := uv*srcSize + stepSrc*fi
		in := step(vec2(0.0), p) - step(srcSize, p)
		sum += image0Sample(p) * (w * in.x * in.y)
		wSum += w
	}
	return sum / max(wSum, 1e-5)
}
`)

var (
	lgDir   = lyricGaussPassShader.Uniform("Dir")
	lgSigma = lyricGaussPassShader.Uniform("Sigma")
)

// lyricBlurBlendShader composites up to two pre-baked Gaussian blur tiers
// (image0 = near tier, image1 = far tier) in a single GPU quad pass with
// linear premultiplied weights, requiring zero per-frame blur FBOs.
var lyricBlurBlendShader = widgets.MustPrepareShader(`package main

var Weight0 float
var Weight1 float

func Fragment(dst vec4, pos vec2) vec4 {
	uv := pos / rectSize()
	out := vec4(0.0)
	if Weight0 > 0.001 {
		out += image0Sample(uv*image0Size()) * Weight0
	}
	if Weight1 > 0.001 {
		out += image1Sample(uv*image1Size()) * Weight1
	}
	return out
}
`)

var (
	lbbWeight0 = lyricBlurBlendShader.Uniform("Weight0")
	lbbWeight1 = lyricBlurBlendShader.Uniform("Weight1")
)

// lyricHaloSpanShader draws one glowing sung syllable from the row's
// pre-baked 0.5x Gaussian halo canvas, softly feathering the active span box
// so adjacent unsung syllables do not leak into the bloom.
var lyricHaloSpanShader = widgets.MustPrepareShader(`package main

var SpanOrigin vec2 // quad origin in halo-canvas DIP coordinates
var HaloSize vec2   // full halo-canvas extent in DIPs
var BoxMin vec2     // active syllable box min in quad-local DIPs
var BoxMax vec2     // active syllable box max in quad-local DIPs
var Feather float   // soft bloom falloff width in DIPs
var Glow float      // scalar glow intensity

func Fragment(dst vec4, pos vec2) vec4 {
	uv := (SpanOrigin + pos) / HaloSize
	if uv.x <= 0.0 || uv.x >= 1.0 || uv.y <= 0.0 || uv.y >= 1.0 {
		return vec4(0.0)
	}
	c := image0Sample(uv * image0Size())
	if c.a <= 0.0005 {
		return vec4(0.0)
	}
	f := max(Feather, 1.0)
	wx := smoothstep(-f, f*0.35, pos.x-BoxMin.x) * smoothstep(-f, f*0.35, BoxMax.x-pos.x)
	wy := smoothstep(-f, f*0.35, pos.y-BoxMin.y) * smoothstep(-f, f*0.35, BoxMax.y-pos.y)
	return c * (Glow * wx * wy)
}
`)

var (
	lhsSpanOrigin = lyricHaloSpanShader.Uniform("SpanOrigin")
	lhsHaloSize   = lyricHaloSpanShader.Uniform("HaloSize")
	lhsBoxMin     = lyricHaloSpanShader.Uniform("BoxMin")
	lhsBoxMax     = lyricHaloSpanShader.Uniform("BoxMax")
	lhsFeather    = lyricHaloSpanShader.Uniform("Feather")
	lhsGlow       = lyricHaloSpanShader.Uniform("Glow")
)

// lyricSkeletonBarShader draws a single softly blurred skeleton pill bar
// analytically (zero offscreen blur FBO) for the Wasm loading placeholder.
var lyricSkeletonBarShader = widgets.MustPrepareShader(`package main

var BarRect vec4  // x, y, w, h in quad-local DIPs
var Sigma float   // blur sigma in DIPs
var BarColor vec4 // straight sRGB RGBA

func Fragment(dst vec4, pos vec2) vec4 {
	px := 1.0 / max(pixelScale(), 1.0)
	rad := BarRect.w * 0.5
	ax := BarRect.x + rad
	bx := BarRect.x + BarRect.z - rad
	cy := BarRect.y + rad
	cx := clamp(pos.x, ax, bx)
	dist := length(pos-vec2(cx, cy)) - rad
	spread := max(Sigma*1.4142135, px)
	// Fast Abramowitz-Stegun erf approximation (matches widgets/glow.go).
	x := dist / spread
	a := abs(x)
	q := 1.0 + (0.278393+(0.230389+0.078108*a*a)*a)*a
	q *= q
	cov := 0.5 - 0.5*sign(x)*(1.0-1.0/(q*q))
	al := clamp(BarColor.a*cov, 0.0, 1.0)
	return vec4(BarColor.rgb*al, al)
}
`)

var (
	lsbBarRect  = lyricSkeletonBarShader.Uniform("BarRect")
	lsbSigma    = lyricSkeletonBarShader.Uniform("Sigma")
	lsbBarColor = lyricSkeletonBarShader.Uniform("BarColor")
)

type lyricBlurKey struct {
	wPx, hPx  int
	showPron  bool
	showTrans bool
}

// lyricRowBlur holds three pre-baked true-Gaussian depth tiers (near at 1x,
// mid and far at 0.5x — less VRAM than two 1x buffers while matching every
// depth step d=1..5 without bimodal halos) plus an optional pre-baked active
// syllable halo for a single mounted lyric row.
type lyricRowBlur struct {
	key       lyricBlurKey
	pad       float32
	sigma1    float32
	sigma2    float32
	sigma3    float32
	blur1     *ui.Canvas
	blur2     *ui.Canvas
	blur3     *ui.Canvas
	blendVals *shader.Values
	bakes     int // diagnostic counter for regression tests

	haloBaked bool
	haloPad   float32
	haloSigma float32
	haloW     float32
	haloH     float32
	halo      *ui.Canvas
	haloVals  *shader.Values
	haloBakes int
}

func lyricBlurSigmas(font float32) (sigma1, sigma2, sigma3 float32) {
	sigma1 = max(0.42, font*0.012) // ~0.42–0.48 DIP (depth 1)
	sigma2 = max(1.25, font*0.042) // ~1.25–1.68 DIP (depth 2–3)
	sigma3 = max(2.60, font*0.088) // ~2.60–3.52 DIP (depth 4–5)
	return sigma1, sigma2, sigma3
}

func (rb *lyricRowBlur) ensureDepth(paint *ui.Painter, f lyricFace, contentW, contentH float32, m lyricMix) {
	sigma1, sigma2, sigma3 := lyricBlurSigmas(f.font)
	pad := float32(math.Ceil(float64(3.2 * sigma3)))
	showPron := f.pronunciation != nil && m.pronunciation > 0.5
	showTrans := f.translation != nil && m.translation > 0.5
	wPx := max(1, int(math.Ceil(float64(contentW+2*pad))))
	hPx := max(1, int(math.Ceil(float64(contentH+2*pad))))
	key := lyricBlurKey{wPx: wPx, hPx: hPx, showPron: showPron, showTrans: showTrans}
	if rb.blur1 != nil && rb.blur2 != nil && rb.blur3 != nil && rb.key == key {
		return
	}

	// Render sharp row text once into a transient 1x canvas, then run exact
	// 2-pass separable Gaussian blurs into the three retained depth canvases
	// (near tier at 1x for crisp d=1 focus rolloff, mid/far tiers at 0.5x where
	// sigma >= 1.25 DIP is Nyquist-exact and uses 4x fewer pixels).
	src := ui.NewCanvas(wPx, hPx)
	src.Draw(paint, func(cp *ui.Painter) {
		cp.Text(f.layout, pad, pad, deckWhite)
		extraY := pad + f.layout.Height + f.font*.08
		if showPron {
			cp.Text(f.pronunciation, pad, extraY, deckWhite.Alpha(.78))
		}
		if showTrans {
			cp.Text(f.translation, pad, extraY, deckWhite.Alpha(.78))
		}
	})

	bakeTier := func(dstW, dstH int, sigma float32) *ui.Canvas {
		rect := ui.Rect{W: float32(dstW), H: float32(dstH)}
		sigmaDst := sigma * (float32(dstW) / float32(wPx))
		tmp := ui.NewCanvas(dstW, dstH)
		vH := lyricGaussPassShader.NewValues().Vec2(lgDir, 1, 0).Float(lgSigma, sigmaDst)
		tmp.Draw(paint, func(cp *ui.Painter) {
			lyricGaussPassShader.Draw(cp, rect, shader.Options{Values: vH, Images: [4]*ui.Bitmap{src.Bitmap()}})
		})
		out := ui.NewCanvas(dstW, dstH)
		vV := lyricGaussPassShader.NewValues().Vec2(lgDir, 0, 1).Float(lgSigma, sigmaDst)
		out.Draw(paint, func(cp *ui.Painter) {
			lyricGaussPassShader.Draw(cp, rect, shader.Options{Values: vV, Images: [4]*ui.Bitmap{tmp.Bitmap()}})
		})
		return out
	}

	halfW := max(1, (wPx+1)/2)
	halfH := max(1, (hPx+1)/2)
	rb.blur1 = bakeTier(wPx, hPx, sigma1)
	rb.blur2 = bakeTier(halfW, halfH, sigma2)
	rb.blur3 = bakeTier(halfW, halfH, sigma3)
	rb.key = key
	rb.pad = pad
	rb.sigma1 = sigma1
	rb.sigma2 = sigma2
	rb.sigma3 = sigma3
	rb.bakes++
}

func usePrebakedLyricShader(paint *ui.Painter) bool {
	return paint.Accelerated() || lyricBlurModeForTest == lyricBlurPrebaked
}

// paintDepth renders an inactive lyric row with true pre-baked Gaussian blur
// matching live animated sigma and rowOpacity, using zero per-frame blur FBOs
// and avoiding opacity-group margin clipping on blurred edges.
func (rb *lyricRowBlur) paintDepth(paint *ui.Painter, r ui.Rect, f lyricFace, m lyricMix, sigma, rowOpacity float32) {
	if rowOpacity <= 0.004 {
		return
	}
	if sigma <= 0.05 || !usePrebakedLyricShader(paint) {
		paintSharpLyricRow(paint, r, f, m, rowOpacity)
		return
	}
	contentW := max(r.W, f.layout.Width)
	contentH := max(r.H, f.layout.Height)
	if f.pronunciation != nil && m.pronunciation > 0.5 {
		contentW = max(contentW, f.pronunciation.Width)
		contentH = max(contentH, f.layout.Height+f.font*.08+f.pronunciation.Height)
	}
	if f.translation != nil && m.translation > 0.5 {
		contentW = max(contentW, f.translation.Width)
		contentH = max(contentH, f.layout.Height+f.font*.08+f.translation.Height)
	}
	rb.ensureDepth(paint, f, contentW, contentH, m)

	dst := ui.Rect{X: r.X - rb.pad, Y: r.Y - rb.pad, W: float32(rb.key.wPx), H: float32(rb.key.hPx)}
	if rb.blendVals == nil {
		rb.blendVals = lyricBlurBlendShader.NewValues()
	}

	switch {
	case sigma < rb.sigma1:
		// Concave ramp matches desktop's soft d=1 focus rolloff (where desktop
		// rounds ~0.30 DIP to 0.50 DIP) while preserving a smooth continuous
		// transition from sigma=0 when a line becomes active.
		t := float32(math.Sqrt(float64(clamp32(sigma/rb.sigma1, 0, 1))))
		paintSharpLyricRow(paint, r, f, m, (1-t)*rowOpacity)
		rb.blendVals.Float(lbbWeight0, t*rowOpacity).Float(lbbWeight1, 0)
		lyricBlurBlendShader.Draw(paint, dst, shader.Options{
			Values: rb.blendVals,
			Images: [4]*ui.Bitmap{rb.blur1.Bitmap()},
		})
	case sigma < rb.sigma2:
		t := clamp32((sigma-rb.sigma1)/(rb.sigma2-rb.sigma1), 0, 1)
		rb.blendVals.Float(lbbWeight0, (1-t)*rowOpacity).Float(lbbWeight1, t*rowOpacity)
		lyricBlurBlendShader.Draw(paint, dst, shader.Options{
			Values: rb.blendVals,
			Images: [4]*ui.Bitmap{rb.blur1.Bitmap(), rb.blur2.Bitmap()},
		})
	case sigma < rb.sigma3:
		t := clamp32((sigma-rb.sigma2)/(rb.sigma3-rb.sigma2), 0, 1)
		rb.blendVals.Float(lbbWeight0, (1-t)*rowOpacity).Float(lbbWeight1, t*rowOpacity)
		lyricBlurBlendShader.Draw(paint, dst, shader.Options{
			Values: rb.blendVals,
			Images: [4]*ui.Bitmap{rb.blur2.Bitmap(), rb.blur3.Bitmap()},
		})
	default:
		rb.blendVals.Float(lbbWeight0, 0).Float(lbbWeight1, rowOpacity)
		lyricBlurBlendShader.Draw(paint, dst, shader.Options{
			Values: rb.blendVals,
			Images: [4]*ui.Bitmap{nil, rb.blur3.Bitmap()},
		})
	}
}

func paintSharpLyricRow(paint *ui.Painter, r ui.Rect, f lyricFace, m lyricMix, alpha float32) {
	if alpha <= 0.004 {
		return
	}
	drawExtra := func(layout *ui.TextLayout, weight float32) {
		if layout == nil || weight <= .5 {
			return
		}
		y := r.Y + f.layout.Height + f.font*.08
		paint.Text(layout, r.X, y, deckWhite.Alpha(.78*(2*weight-1)*alpha))
	}
	drawExtra(f.pronunciation, m.pronunciation)
	drawExtra(f.translation, m.translation)
	paint.Text(f.layout, r.X, r.Y, deckWhite.Alpha(alpha))
}

func (rb *lyricRowBlur) ensureHalo(paint *ui.Painter, f lyricFace, contentW float32) {
	if !usePrebakedLyricShader(paint) {
		return
	}
	sigma := max(2.0, f.font*.18)
	pad := float32(math.Ceil(float64(3.0 * sigma)))
	srcW := max(1, int(math.Ceil(float64(max(contentW, f.layout.Width)+2*pad))))
	srcH := max(1, int(math.Ceil(float64(f.layout.Height+2*pad))))
	if rb.haloBaked && rb.halo != nil && rb.haloW == float32(srcW) && rb.haloH == float32(srcH) {
		return
	}

	// Render 1x sharp main line once, then downsample+blur at 0.5x (Nyquist-exact
	// for sigma ~6.5 DIP and 16x fewer pixels than 2x Retina).
	src := ui.NewCanvas(srcW, srcH)
	src.Draw(paint, func(cp *ui.Painter) {
		cp.Text(f.layout, pad, pad, deckWhite)
	})
	dstW := max(1, (srcW+1)/2)
	dstH := max(1, (srcH+1)/2)
	dstRect := ui.Rect{W: float32(dstW), H: float32(dstH)}
	sigmaDst := sigma * (float32(dstW) / float32(srcW))

	tmp := ui.NewCanvas(dstW, dstH)
	vH := lyricGaussPassShader.NewValues().Vec2(lgDir, 1, 0).Float(lgSigma, sigmaDst)
	tmp.Draw(paint, func(cp *ui.Painter) {
		lyricGaussPassShader.Draw(cp, dstRect, shader.Options{Values: vH, Images: [4]*ui.Bitmap{src.Bitmap()}})
	})
	out := ui.NewCanvas(dstW, dstH)
	vV := lyricGaussPassShader.NewValues().Vec2(lgDir, 0, 1).Float(lgSigma, sigmaDst)
	out.Draw(paint, func(cp *ui.Painter) {
		lyricGaussPassShader.Draw(cp, dstRect, shader.Options{Values: vV, Images: [4]*ui.Bitmap{tmp.Bitmap()}})
	})

	rb.halo = out
	rb.haloPad = pad
	rb.haloSigma = sigma
	rb.haloW = float32(srcW)
	rb.haloH = float32(srcH)
	rb.haloBaked = true
	rb.haloBakes++
}

func (rb *lyricRowBlur) paintHaloSpan(paint *ui.Painter, r ui.Rect, span ui.Rect, glow float32) {
	if !rb.haloBaked || rb.halo == nil || glow <= 0.002 || span.W <= 0.5 || span.H <= 0.5 || !usePrebakedLyricShader(paint) {
		return
	}
	pad := rb.haloPad
	quad := ui.Rect{
		X: r.X + span.X - pad,
		Y: r.Y + span.Y - pad,
		W: span.W + 2*pad,
		H: span.H + 2*pad,
	}
	if rb.haloVals == nil {
		rb.haloVals = lyricHaloSpanShader.NewValues()
	}
	rb.haloVals.
		Vec2(lhsSpanOrigin, span.X, span.Y).
		Vec2(lhsHaloSize, rb.haloW, rb.haloH).
		Vec2(lhsBoxMin, pad, pad).
		Vec2(lhsBoxMax, pad+span.W, pad+span.H).
		Float(lhsFeather, rb.haloSigma*1.4).
		Float(lhsGlow, glow)
	lyricHaloSpanShader.Draw(paint, quad, shader.Options{
		Values: rb.haloVals,
		Images: [4]*ui.Bitmap{rb.halo.Bitmap()},
	})
}

func paintSoftSkeletonBar(paint *ui.Painter, vals **shader.Values, bar ui.Rect, sigma float32, col s.Color) {
	if sigma <= 0.1 || !usePrebakedLyricShader(paint) {
		paint.Fill(bar, col, bar.H/2)
		return
	}
	pad := float32(math.Ceil(float64(2.8 * sigma)))
	quad := ui.Rect{
		X: bar.X - pad,
		Y: bar.Y - pad,
		W: bar.W + 2*pad,
		H: bar.H + 2*pad,
	}
	if *vals == nil {
		*vals = lyricSkeletonBarShader.NewValues()
	}
	(*vals).
		Vec4(lsbBarRect, pad, pad, bar.W, bar.H).
		Float(lsbSigma, sigma).
		Color(lsbBarColor, col)
	lyricSkeletonBarShader.Draw(paint, quad, shader.Options{Values: *vals})
}
