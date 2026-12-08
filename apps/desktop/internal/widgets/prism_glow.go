package widgets

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

// prismGlow paints four wide, softly blurred Gaussian light discs from the four
// quadrants of the canvas using AMDL's signature icon spectrum (coral rose,
// periwinkle indigo, warm amber gold, mint emerald), evaluated in floating point
// and dithered once so dark grounds stay completely free of 8-bit banding.
var prismGlow = shader.MustCompile(`package main

var Ground vec4
var C0 vec4
var C1 vec4
var C2 vec4
var C3 vec4

var D0 vec3
var D1 vec3
var D2 vec3
var D3 vec3
var Sigma float

func cover(p vec2, disc vec3) float {
	x := (length(p-disc.xy) - disc.z + Sigma*Sigma/(2*disc.z)) / (Sigma * 1.4142135)
	t := 1 / (1 + 0.3275911*abs(x))
	e := t * (0.25482959 + t*(-0.28449672+t*(1.4214138+t*(-1.4531521+t*1.0614054)))) * exp(-x*x)
	if x < 0 {
		e = 2 - e
	}
	return 0.5 * e
}

func noise(p vec2) float {
	return fract(52.982919 * fract(dot(p, vec2(0.06711056, 0.00583715))))
}

func Fragment(dst vec4, pos vec2) vec4 {
	c := Ground.rgb
	c = mix(c, C0.rgb, C0.a*cover(pos, D0))
	c = mix(c, C1.rgb, C1.a*cover(pos, D1))
	c = mix(c, C2.rgb, C2.a*cover(pos, D2))
	c = mix(c, C3.rgb, C3.a*cover(pos, D3))
	n := 2*noise(dst.xy) - 1
	return vec4(c+n/255, 1)
}
`)

var (
	prismGround = prismGlow.Uniform("Ground")
	prismC0     = prismGlow.Uniform("C0")
	prismC1     = prismGlow.Uniform("C1")
	prismC2     = prismGlow.Uniform("C2")
	prismC3     = prismGlow.Uniform("C3")
	prismD0     = prismGlow.Uniform("D0")
	prismD1     = prismGlow.Uniform("D1")
	prismD2     = prismGlow.Uniform("D2")
	prismD3     = prismGlow.Uniform("D3")
	prismSigma  = prismGlow.Uniform("Sigma")
)

// AMDL icon spectrum colors sampled directly from apps/desktop/icon.png.
var (
	IconRose   = s.Hex("#fb7185")
	IconAmber  = s.Hex("#fbbf24")
	IconMint   = s.Hex("#34d399")
	IconIndigo = s.Hex("#818cf8")
)

// ShowPrismBackdrop renders a multi-directional four-color ambient wash over
// ground using AMDL's icon palette, cached in a single layer behind its
// siblings.
func ShowPrismBackdrop(ground s.Color, dark bool, flat bool) {
	if flat {
		return
	}
	// Keep ambient glow subtle and balanced so text & cards stay high-contrast
	// in both dark and light themes while giving rich multi-directional color.
	aRose, aIndigo, aAmber, aMint := float32(0.15), float32(0.17), float32(0.10), float32(0.12)
	if !dark {
		aRose, aIndigo, aAmber, aMint = 0.11, 0.12, 0.09, 0.09
	}
	c0 := IconRose.Alpha(aRose)
	c1 := IconIndigo.Alpha(aIndigo)
	c2 := IconAmber.Alpha(aAmber)
	c3 := IconMint.Alpha(aMint)

	ui.Box().Key("prism-backdrop").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
	).PassThrough(true).Cache().Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		base := min(r.W, r.H)
		rad := max(base*0.36, 180)
		sigma := max(base*0.18, 95)

		v := prismGlow.NewValues()
		setColor(v, prismGround, ground)
		setColor(v, prismC0, c0)
		setColor(v, prismC1, c1)
		setColor(v, prismC2, c2)
		setColor(v, prismC3, c3)
		// Four opposing directional light pools around the centered card:
		// top-left rose, top-right indigo, bottom-left amber, bottom-right mint.
		v.Vec3(prismD0, r.W*0.14, r.H*0.12, rad*1.05).
			Vec3(prismD1, r.W*0.86, r.H*0.18, rad*1.10).
			Vec3(prismD2, r.W*0.18, r.H*0.90, rad*0.95).
			Vec3(prismD3, r.W*0.84, r.H*0.86, rad*1.00).
			Float(prismSigma, sigma)
		prismGlow.Draw(p, r, shader.Options{Values: v})
	})
}
