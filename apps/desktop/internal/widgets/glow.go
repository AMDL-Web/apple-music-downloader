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
	return MustPrepareShader(src + backdropOutput)
}

// Preserve premultiplied RGB and alpha.
const backdropOutput = `
func finishBackdrop(c vec4, pixel vec2) vec4 {
	n := (fract(52.982919 * fract(dot(pixel, vec2(0.06711056, 0.00583715)))) - 0.5) / 255
	room := min(c.rgb, vec3(c.a) - c.rgb)
	return vec4(c.rgb + clamp(vec3(n), -room, room), c.a)
}
`

const glowDiscs = `
var Light vec4
var Deep vec4

// LightDisc and DeepDisc are the discs' centers in DIPs from the top left
// corner and their radii, and Sigma the blur's standard deviation.
var LightDisc vec3
var DeepDisc vec3
var Sigma float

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

// Keep both Gaussian discs in one pass. Drawing two translucent gradients
// separately would round the first disc before mixing in the second.
var glow = MustPrepareShader(`package main

var Ground vec4
` + glowDiscs + `
func Fragment(dst vec4, pos vec2) vec4 {
	la := Light.a * cover(pos, LightDisc)
	da := Deep.a * cover(pos, DeepDisc)
	c := Ground.rgb
	c = mix(c, Light.rgb, la)
	c = mix(c, Deep.rgb, da)
	return finishBackdrop(vec4(c, 1), dst.xy)
}
` + backdropOutput)

// glowOverBackdrop blends the Gaussian discs directly onto the wallpaper
// backdrop in float32 before a single dithered 8-bit quantization, preventing
// translucent 8-bit alpha contour rings over dark or busy wallpapers.
var glowOverBackdrop = MustCompileBackdrop(`package main
` + glowDiscs + `
func Fragment(dst vec4, pos vec2) vec4 {
	la := Light.a * cover(pos, LightDisc)
	da := Deep.a * cover(pos, DeepDisc)
	bg := backdropAt(pos)
	if bg.a < 1 {
		rgb := Light.rgb * la
		a := la
		rgb = Deep.rgb * da + rgb * (1.0 - da)
		a = da + a * (1.0 - da)
		return finishBackdrop(vec4(rgb, a), dst.xy)
	}
	c := mix(bg.rgb, Light.rgb, la)
	c = mix(c, Deep.rgb, da)
	return finishBackdrop(vec4(c, 1), dst.xy)
}
`)

var (
	glowGround    = glow.Uniform("Ground")
	glowLight     = glow.Uniform("Light")
	glowDeep      = glow.Uniform("Deep")
	glowLightDisc = glow.Uniform("LightDisc")
	glowDeepDisc  = glow.Uniform("DeepDisc")
	glowSigma     = glow.Uniform("Sigma")

	glowBGLLight     = glowOverBackdrop.Uniform("Light")
	glowBGLDeep      = glowOverBackdrop.Uniform("Deep")
	glowBGLLightDisc = glowOverBackdrop.Uniform("LightDisc")
	glowBGLDeepDisc  = glowOverBackdrop.Uniform("DeepDisc")
	glowBGLSigma     = glowOverBackdrop.Uniform("Sigma")
)

// The discs, as the backdrop has always drawn them: the light one's center
// 190 DIPs from the left and 50 from the top, the deep one's 120 from the
// right and 100 from the top.
const (
	lightX, lightY, lightR  = 190, 50, 310
	deepRight, deepY, deepR = 120, 100, 260
	glowSigmaDIPs           = 70
)

// Keep the uniforms on the layer while its palette animates. Values.Color
// resolves themed colors against the painter's active theme at draw time.
func (b *backdropPaint) drawGlow() func(*ui.Painter, ui.Rect) {
	v := glow.NewValues()
	v.Vec3(glowLightDisc, lightX, lightY, lightR).Float(glowSigma, glowSigmaDIPs)
	return func(p *ui.Painter, r ui.Rect) {
		if b.unlit() {
			return
		}
		v.Color(glowGround, b.ground).Color(glowLight, b.light).Color(glowDeep, b.deep)
		v.Vec3(glowDeepDisc, r.W-deepRight, deepY, deepR)
		glow.Draw(p, r, shader.Options{Values: v})
	}
}

func (b *backdropPaint) drawGlowOverBackdrop() func(*ui.Painter, ui.Rect) {
	v := glowOverBackdrop.NewValues()
	v.Vec3(glowBGLLightDisc, lightX, lightY, lightR).Float(glowBGLSigma, glowSigmaDIPs)
	return func(p *ui.Painter, r ui.Rect) {
		if b.unlit() {
			return
		}
		v.Color(glowBGLLight, b.light).Color(glowBGLDeep, b.deep)
		v.Vec3(glowBGLDeepDisc, r.W-deepRight, deepY, deepR)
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
		return finishBackdrop(Ground*a, dst.xy)
	}
	return finishBackdrop(mix(bg, Ground, a), dst.xy)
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
