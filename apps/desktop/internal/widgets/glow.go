package widgets

import (
	"context"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/internal/browserturn"
)

// MustPrepareShader compiles a package-level shader and hints that the
// first window needs it. Give the browser a chance to paint its loader
// between the initial compilations, before Go opens that window.
func MustPrepareShader(src string) *shader.Shader {
	browserturn.Yield(context.Background())
	fx := shader.MustCompile(src)
	fx.Prepare()
	return fx
}

// MustCompileBackdrop adds finishBackdrop to a custom fragment shader.
// Custom shaders bypass MyGo's gradient paint, so apply its half-level
// dither once, after compositing, at the destination pixel.
func MustCompileBackdrop(src string) *shader.Shader {
	return MustPrepareShader(src + BackdropOutput)
}

// BackdropOutput provides finishBackdrop for custom fragment shaders.
// When the active renderer converts and dithers the fragment output in the
// target color space (outputDithered(), such as WebGL 2 Display P3), it skips
// pre-dithering in sRGB so the pixel is dithered only once in target gamut.
// Otherwise (sRGB WebGL 2, Vulkan, Metal, Direct3D 11, CPU), it applies
// chroma-aware 3-channel phase-decorrelated IGN dithering:
//   - exact 8-bit integer solid colors stay strictly noise-free (|n| <= 0.498/255 < 0.5/255),
//   - neutral gray ramps (c.r == c.g == c.b) keep locked monochrome R == G == B grain,
//   - colored gradients receive decorrelated R/G/B IGN phases to eliminate chroma steps,
//   - premultiplied RGB remains clamped strictly within [0, c.a].
const BackdropOutput = `
func finishBackdrop(c vec4, pixel vec2) vec4 {
	a := clamp(c.a, 0.0, 1.0)
	rgb := clamp(c.rgb, vec3(0.0), vec3(a))
	if outputDithered() {
		return vec4(rgb, a)
	}
	n0 := fract(52.982919*fract(dot(pixel, vec2(0.06711056, 0.00583715)))) - 0.5
	n1 := n0
	n2 := n0
	if (max(rgb.r, max(rgb.g, rgb.b)) - min(rgb.r, min(rgb.g, rgb.b))) > 1e-5 {
		n1 = fract(52.982919*fract(dot(pixel+vec2(17.0, 29.0), vec2(0.06711056, 0.00583715)))) - 0.5
		n2 = fract(52.982919*fract(dot(pixel+vec2(41.0, 13.0), vec2(0.06711056, 0.00583715)))) - 0.5
	}
	scaled := rgb * 255.0
	frac := abs(scaled - floor(scaled+0.5))
	mask := clamp(frac*250.0, 0.0, 1.0)
	n := vec3(n0, n1, n2) * mask * ((254.0 / 255.0) / 255.0)
	room := min(rgb, vec3(a)-rgb)
	return vec4(rgb+clamp(n, -room, room), a)
}
`

// boxShadowGLSL evaluates MyGo's exact 4-tap Evan Wallace rounded-rectangle
// Gaussian shadow coverage in float32 so large soft shadows composite cleanly
// before a single IGN dithered 8-bit quantization.
const boxShadowGLSL = `
func shadowErf2(x vec2) vec2 {
	s := sign(x)
	a := abs(x)
	q := 1.0 + (0.278393 + (0.230389 + 0.078108 * (a * a)) * a) * a
	q *= q
	return s - s / (q * q)
}

func shadowGaussian(x, sigma float) float {
	return exp(-(x * x) / (2.0 * sigma * sigma)) / (2.50662827463 * sigma)
}

func shadowSpanX(x, y, sigma, corner float, h vec2) float {
	delta := min(h.y - corner - abs(y), 0.0)
	curved := h.x - corner + sqrt(max(0.0, corner * corner - delta * delta))
	integral := 0.5 + 0.5 * shadowErf2((x + vec2(-curved, curved)) * (0.70710678 / sigma))
	return integral.y - integral.x
}

func boxShadow(p vec2, rect vec4, sigma, corner float) float {
	if sigma <= 0.001 || rect.z <= 0.0 || rect.w <= 0.0 {
		return 0.0
	}
	h := rect.zw * 0.5
	q := p - rect.xy - h
	if abs(q.x) > h.x + 3.5*sigma || abs(q.y) > h.y + 3.5*sigma {
		return 0.0
	}
	r := min(corner, min(h.x, h.y))
	low := q.y - h.y
	high := q.y + h.y
	from := clamp(-3.0 * sigma, low, high)
	to := clamp(3.0 * sigma, low, high)
	dy := (to - from) * 0.25
	y0 := from + dy * 0.5
	y1 := y0 + dy
	y2 := y1 + dy
	y3 := y2 + dy
	v := shadowSpanX(q.x, q.y - y0, sigma, r, h) * shadowGaussian(y0, sigma) * dy
	v += shadowSpanX(q.x, q.y - y1, sigma, r, h) * shadowGaussian(y1, sigma) * dy
	v += shadowSpanX(q.x, q.y - y2, sigma, r, h) * shadowGaussian(y2, sigma) * dy
	v += shadowSpanX(q.x, q.y - y3, sigma, r, h) * shadowGaussian(y3, sigma) * dy
	return clamp(v, 0.0, 1.0)
}
`

const glowDiscs = boxShadowGLSL + `
var Light vec4
var Deep vec4

// LightDisc and DeepDisc are the discs' centers in DIPs from the top left
// corner and their radii, and Sigma the blur's standard deviation.
var LightDisc vec3
var DeepDisc vec3
var Sigma float

// Optional float32-composited drop shadows (e.g. Queue + Album Hero cover
// shadows during cross-screen flights) blended inside the same backdrop pass
// before dithering.
var ShadowRect vec4
var ShadowParams vec2 // x = sigma (blur / 2), y = corner radius
var ShadowColor vec4
var Shadow2Rect vec4
var Shadow2Params vec2
var Shadow2Color vec4

// cover is how much of a disc's color shows at p once blurred: half the
// complementary error function of the distance from its edge, after
// Abramowitz and Stegun 7.1.26, the edge moved in by Sigma²/2r for the
// disc's curve, which a straight edge's blur leaves out.
func cover(p vec2, disc vec3) float {
	x := (length(p-disc.xy) - disc.z + Sigma*Sigma/(2*disc.z)) / (Sigma * 1.4142135)
	t := 1 / (1 + 0.3275911*abs(x))
	e := t * (0.25482959 + t*(-0.28449672+t*(1.4214138+t*(-1.4531521+t*1.0614054)))) * exp(-x*x)
	if x < 0 {
		e = 2 - e
	}
	return 0.5 * e
}
`

// Keep both Gaussian discs and any Hero cover shadow in one pass. Drawing
// translucent gradients or shadows separately would round the backdrop to 8
// bits before blending, creating visible Mach bands in dark tones.
var glow = MustPrepareShader(`package main

var Ground vec4
` + glowDiscs + `
func Fragment(dst vec4, pos vec2) vec4 {
	la := Light.a * cover(pos, LightDisc)
	da := Deep.a * cover(pos, DeepDisc)
	c := Ground.rgb
	c = mix(c, Light.rgb, la)
	c = mix(c, Deep.rgb, da)
	if ShadowColor.a > 0.001 && ShadowParams.x > 0.001 {
		sa := ShadowColor.a * boxShadow(pos, ShadowRect, ShadowParams.x, ShadowParams.y)
		c = mix(c, ShadowColor.rgb, sa)
	}
	if Shadow2Color.a > 0.001 && Shadow2Params.x > 0.001 {
		sa2 := Shadow2Color.a * boxShadow(pos, Shadow2Rect, Shadow2Params.x, Shadow2Params.y)
		c = mix(c, Shadow2Color.rgb, sa2)
	}
	return finishBackdrop(vec4(c, 1), dst.xy)
}
` + BackdropOutput)

// glowOverBackdrop blends the Gaussian discs and Hero cover shadow directly
// onto the wallpaper backdrop in float32 before a single dithered 8-bit
// quantization, preventing translucent 8-bit alpha contour rings over dark or
// busy wallpapers.
var glowOverBackdrop = MustCompileBackdrop(`package main
` + glowDiscs + `
func Fragment(dst vec4, pos vec2) vec4 {
	la := Light.a * cover(pos, LightDisc)
	da := Deep.a * cover(pos, DeepDisc)
	sa := 0.0
	if ShadowColor.a > 0.001 && ShadowParams.x > 0.001 {
		sa = ShadowColor.a * boxShadow(pos, ShadowRect, ShadowParams.x, ShadowParams.y)
	}
	sa2 := 0.0
	if Shadow2Color.a > 0.001 && Shadow2Params.x > 0.001 {
		sa2 = Shadow2Color.a * boxShadow(pos, Shadow2Rect, Shadow2Params.x, Shadow2Params.y)
	}
	bg := backdropAt(pos)
	if bg.a < 1 {
		rgb := Light.rgb * la
		a := la
		rgb = Deep.rgb * da + rgb * (1.0 - da)
		a = da + a * (1.0 - da)
		rgb = ShadowColor.rgb * sa + rgb * (1.0 - sa)
		a = sa + a * (1.0 - sa)
		rgb = Shadow2Color.rgb * sa2 + rgb * (1.0 - sa2)
		a = sa2 + a * (1.0 - sa2)
		return finishBackdrop(vec4(rgb, a), dst.yx)
	}
	c := mix(bg.rgb, Light.rgb, la)
	c = mix(c, Deep.rgb, da)
	c = mix(c, ShadowColor.rgb, sa)
	c = mix(c, Shadow2Color.rgb, sa2)
	return finishBackdrop(vec4(c, 1), dst.yx)
}
`)

var (
	glowGround        = glow.Uniform("Ground")
	glowLight         = glow.Uniform("Light")
	glowDeep          = glow.Uniform("Deep")
	glowLightDisc     = glow.Uniform("LightDisc")
	glowDeepDisc      = glow.Uniform("DeepDisc")
	glowSigma         = glow.Uniform("Sigma")
	glowShadowRect    = glow.Uniform("ShadowRect")
	glowShadowParams  = glow.Uniform("ShadowParams")
	glowShadowColor   = glow.Uniform("ShadowColor")
	glowShadow2Rect   = glow.Uniform("Shadow2Rect")
	glowShadow2Params = glow.Uniform("Shadow2Params")
	glowShadow2Color  = glow.Uniform("Shadow2Color")

	glowBGLLight         = glowOverBackdrop.Uniform("Light")
	glowBGLDeep          = glowOverBackdrop.Uniform("Deep")
	glowBGLLightDisc     = glowOverBackdrop.Uniform("LightDisc")
	glowBGLDeepDisc      = glowOverBackdrop.Uniform("DeepDisc")
	glowBGLSigma         = glowOverBackdrop.Uniform("Sigma")
	glowBGLShadowRect    = glowOverBackdrop.Uniform("ShadowRect")
	glowBGLShadowParams  = glowOverBackdrop.Uniform("ShadowParams")
	glowBGLShadowColor   = glowOverBackdrop.Uniform("ShadowColor")
	glowBGLShadow2Rect   = glowOverBackdrop.Uniform("Shadow2Rect")
	glowBGLShadow2Params = glowOverBackdrop.Uniform("Shadow2Params")
	glowBGLShadow2Color  = glowOverBackdrop.Uniform("Shadow2Color")
)

// The discs, as the backdrop has always drawn them: the light one's center
// 190 DIPs from the left and 50 from the top, the deep one's 120 from the
// right and 100 from the top.
const (
	lightX, lightY, lightR  = 190, 50, 310
	deepRight, deepY, deepR = 120, 100, 260
	glowSigmaDIPs           = 70
)

func setBackdropShadowUniforms(v *shader.Values, rectU, paramsU, colorU shader.Uniform, sh BackdropShadow) {
	if !sh.active() {
		v.Vec4(rectU, 0, 0, 0, 0).Vec2(paramsU, 0, 0).Color(colorU, s.Transparent)
		return
	}
	x := sh.Rect.X + sh.OffsetX - sh.Spread
	y := sh.Rect.Y + sh.OffsetY - sh.Spread
	w := sh.Rect.W + 2*sh.Spread
	h := sh.Rect.H + 2*sh.Spread
	rad := max(float32(0), sh.Radius+sh.Spread)
	v.Vec4(rectU, x, y, w, h).Vec2(paramsU, sh.Blur*0.5, rad).Color(colorU, sh.Color)
}

func drawFlatBackdropShadow(p *ui.Painter, r ui.Rect, sh BackdropShadow, ground s.Color, solidVals, bgVals *shader.Values) {
	if !sh.active() {
		return
	}
	soft := SoftShadow{
		OffsetX: sh.OffsetX,
		OffsetY: sh.OffsetY,
		Blur:    sh.Blur,
		Spread:  sh.Spread,
		Radius:  sh.Radius,
		Color:   sh.Color,
		Ground:  ground,
	}
	pad := soft.pad()
	x0 := max(float32(0), sh.Rect.X-pad)
	y0 := max(float32(0), sh.Rect.Y-pad)
	x1 := min(r.W, sh.Rect.X+sh.Rect.W+pad)
	y1 := min(r.H, sh.Rect.Y+sh.Rect.H+pad)
	if x1 <= x0 || y1 <= y0 {
		return
	}
	sub := ui.Rect{X: r.X + x0, Y: r.Y + y0, W: x1 - x0, H: y1 - y0}
	cast := ui.Rect{X: sh.Rect.X - x0, Y: sh.Rect.Y - y0, W: sh.Rect.W, H: sh.Rect.H}
	drawSoftShadowRect(p, sub, cast, soft, solidVals, bgVals)
}

func drawFlatBackdropShadows(p *ui.Painter, r ui.Rect, pair [2]BackdropShadow, ground s.Color, solidVals, bgVals *shader.Values) {
	drew := false
	for _, sh := range pair {
		if !sh.active() {
			continue
		}
		g := ground
		if drew {
			// Composite the second shadow over the first via backdropAt so
			// overlapping halos combine instead of overwriting the first pass.
			g = s.Transparent
		}
		drawFlatBackdropShadow(p, r, sh, g, solidVals, bgVals)
		drew = true
	}
}

// Keep the uniforms on the layer while its palette animates. Values.Color
// resolves themed colors against the painter's active theme at draw time.
func (b *backdropPaint) drawGlow(host func() ui.Rect) func(*ui.Painter, ui.Rect) {
	v := glow.NewValues()
	v.Vec3(glowLightDisc, lightX, lightY, lightR).Float(glowSigma, glowSigmaDIPs)
	solidVals := softShadowSolid.NewValues()
	bgVals := softShadowBackdrop.NewValues()
	return func(p *ui.Painter, r ui.Rect) {
		if b.unlit() {
			return
		}
		pair := b.shadow.eval(host())
		if b.flat {
			drawFlatBackdropShadows(p, r, pair, b.ground, solidVals, bgVals)
			return
		}
		v.Color(glowGround, b.ground).Color(glowLight, b.light).Color(glowDeep, b.deep)
		v.Vec3(glowDeepDisc, r.W-deepRight, deepY, deepR)
		setBackdropShadowUniforms(v, glowShadowRect, glowShadowParams, glowShadowColor, pair[0])
		setBackdropShadowUniforms(v, glowShadow2Rect, glowShadow2Params, glowShadow2Color, pair[1])
		glow.Draw(p, r, shader.Options{Values: v})
	}
}

func (b *backdropPaint) drawGlowOverBackdrop(host func() ui.Rect) func(*ui.Painter, ui.Rect) {
	v := glowOverBackdrop.NewValues()
	v.Vec3(glowBGLLightDisc, lightX, lightY, lightR).Float(glowBGLSigma, glowSigmaDIPs)
	solidVals := softShadowSolid.NewValues()
	bgVals := softShadowBackdrop.NewValues()
	return func(p *ui.Painter, r ui.Rect) {
		if b.unlit() {
			return
		}
		pair := b.shadow.eval(host())
		if b.flat {
			drawFlatBackdropShadows(p, r, pair, s.Transparent, solidVals, bgVals)
			return
		}
		v.Color(glowBGLLight, b.light).Color(glowBGLDeep, b.deep)
		v.Vec3(glowBGLDeepDisc, r.W-deepRight, deepY, deepR)
		setBackdropShadowUniforms(v, glowBGLShadowRect, glowBGLShadowParams, glowBGLShadowColor, pair[0])
		setBackdropShadowUniforms(v, glowBGLShadow2Rect, glowBGLShadow2Params, glowBGLShadow2Color, pair[1])
		glowOverBackdrop.Draw(p, r, shader.Options{Values: v})
	}
}

// A translucent gradient over a similar color can lose a level when the
// GPU rounds the two sides of the blend separately. Mix with the backdrop
// in float, then quantize. In an isolated transition layer the backdrop
// can be transparent: leave it for the layer compositor in that case.
var feather = MustCompileBackdrop(`package main

var Ground vec4
var Strength float

func Fragment(dst vec4, pos vec2) vec4 {
	t := clamp(pos.y/rectSize().y, 0, 1)
	// Smootherstep has zero slope and curvature at both joins.
	a := t*t*t*(t*(6*t-15)+10) * Strength
	bg := backdropAt(pos)
	if bg.a < 1 {
		return finishBackdrop(Ground*a, dst.yx)
	}
	return finishBackdrop(mix(bg, Ground, a), dst.yx)
}
`)

var (
	featherGround   = feather.Uniform("Ground")
	featherStrength = feather.Uniform("Strength")
)

// GroundFeather draws a vertical fade into an opaque ground, anchored to
// the current box even while its height changes.
func GroundFeather(ground s.Color) func(*ui.Painter, ui.Rect) {
	return GroundFeatherAlpha(ground, nil)
}

// GroundFeatherAlpha draws GroundFeather scaled by alpha() in [0, 1],
// allowing the mask to dissolve smoothly alongside a collapsing header.
func GroundFeatherAlpha(ground s.Color, alpha func() float32) func(*ui.Painter, ui.Rect) {
	v := feather.NewValues().Color(featherGround, ground).Float(featherStrength, 1)
	return func(p *ui.Painter, r ui.Rect) {
		strength := float32(1)
		if alpha != nil {
			strength = max(0, min(alpha(), 1))
			if strength <= 0.001 {
				return
			}
		}
		v.Float(featherStrength, strength)
		feather.Draw(p, r, shader.Options{Values: v})
	}
}
