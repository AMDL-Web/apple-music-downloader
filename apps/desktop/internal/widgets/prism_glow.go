package widgets

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/apps/desktop/internal/brand"
)

// prismGlow renders an asymmetric, slowly flowing five-color ambient mesh
// using AMDL's signature five-member MyGO!!!!! icon spectrum (coral rose, warm
// amber gold, sky blue, emerald mint, twilight violet). A low-frequency domain
// warp turns the soft Gaussian light pools into organic liquid folds,
// evaluated in floating point and dithered once so dark grounds stay
// completely free of 8-bit banding.
var prismGlow = MustCompileBackdrop(`package main

var Ground vec4
var C0 vec4
var C1 vec4
var C2 vec4
var C3 vec4
var C4 vec4

var Size vec2
var Time float

func softBlob(p vec2, center vec2, radius vec2) float {
	d := (p - center) / radius
	r2 := dot(d, d)
	return exp(-1.65 * r2)
}

func Fragment(dst vec4, pos vec2) vec4 {
	// Normalize coordinates to [0, 1] and apply a gentle low-frequency domain
	// warp so the light pools billow organically instead of reading as circles.
	uv := pos / max(Size, vec2(1.0, 1.0))
	t := Time * 0.24

	wuv := uv
	wuv.x += 0.065*sin(uv.y*3.1 + t*0.85) + 0.032*cos(uv.x*2.4 - t*0.62)
	wuv.y += 0.060*cos(uv.x*2.8 - t*0.73) + 0.030*sin(uv.y*3.6 + t*0.51)

	// Five asymmetric, incommensurate drifting orbits — deliberately off-corner
	// and varied in scale & aspect so colors sweep across and blend naturally.
	pRose := vec2(
		0.24 + 0.14*sin(t*0.71 + 0.6) + 0.05*cos(t*0.33),
		0.24 + 0.12*cos(t*0.57 + 1.1),
	)
	pAmber := vec2(
		0.36 + 0.17*cos(t*0.43 + 3.4),
		0.78 + 0.11*sin(t*0.61 + 0.9),
	)
	pSky := vec2(
		0.52 + 0.15*sin(t*0.59 + 1.7),
		0.30 + 0.14*cos(t*0.41 + 2.8),
	)
	pMint := vec2(
		0.68 + 0.15*sin(t*0.49 + 4.7),
		0.74 + 0.14*cos(t*0.39 + 2.2),
	)
	pIndigo := vec2(
		0.78 + 0.13*cos(t*0.53 + 2.0),
		0.34 + 0.16*sin(t*0.47 + 0.4),
	)

	rRose := vec2(0.42+0.05*sin(t*0.41), 0.36+0.04*cos(t*0.37))
	rAmber := vec2(0.38+0.04*sin(t*0.47), 0.32+0.04*cos(t*0.43))
	rSky := vec2(0.46+0.05*cos(t*0.33), 0.40+0.04*sin(t*0.45))
	rMint := vec2(0.40+0.05*cos(t*0.31), 0.38+0.04*sin(t*0.53))
	rIndigo := vec2(0.46+0.05*cos(t*0.35), 0.44+0.05*sin(t*0.29))

	mRose := C0.a * softBlob(wuv, pRose, rRose)
	mAmber := C1.a * softBlob(wuv, pAmber, rAmber)
	mSky := C2.a * softBlob(wuv, pSky, rSky)
	mMint := C3.a * softBlob(wuv, pMint, rMint)
	mIndigo := C4.a * softBlob(wuv, pIndigo, rIndigo)

	// Softly blend all five light fields over Ground without washing out the
	// center card contrast.
	c := Ground.rgb
	c = mix(c, C0.rgb, mRose)
	c = mix(c, C1.rgb, mAmber)
	c = mix(c, C2.rgb, mSky)
	c = mix(c, C3.rgb, mMint)
	c = mix(c, C4.rgb, mIndigo)

	return finishBackdrop(vec4(c, 1), dst.xy)
}
`)

var (
	prismGround = prismGlow.Uniform("Ground")
	prismC0     = prismGlow.Uniform("C0")
	prismC1     = prismGlow.Uniform("C1")
	prismC2     = prismGlow.Uniform("C2")
	prismC3     = prismGlow.Uniform("C3")
	prismC4     = prismGlow.Uniform("C4")
	prismSize   = prismGlow.Uniform("Size")
	prismTime   = prismGlow.Uniform("Time")
)

// AMDL icon spectrum colors sourced from brand (MyGO!!!!! five-member palette).
var (
	IconRose   = brand.IconRose
	IconAmber  = brand.IconAmber
	IconSky    = brand.IconSky
	IconMint   = brand.IconMint
	IconIndigo = brand.IconIndigo
)

const prismBackdropFrameRate float32 = 30

// ShowPrismBackdrop renders an asymmetric, slowly flowing five-color ambient
// wash over ground using AMDL's icon palette. Motion is paced at 30 fps via
// Painter.AnimationFrameRate so ProMotion displays can step down instead of
// running at full refresh rate, pauses automatically when the window is hidden
// or Reduce Motion is enabled, and follows the active theme live.
func ShowPrismBackdrop(ground s.Color, flat bool) {
	if flat {
		return
	}
	c := ui.Current()
	hidden := c.WindowHidden()

	const initialPhase = float32(2.4)
	phase := initialPhase
	lastTick := time.Time{}
	moving := false
	v := prismGlow.NewValues()

	layer := ui.Box().Key("prism-backdrop").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
	).PassThrough(true).Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		if moving && !p.ReduceMotion() {
			now := p.Now()
			if !lastTick.IsZero() {
				dt := now.Sub(lastTick).Seconds()
				if dt > 0 && dt < 0.25 {
					phase += float32(dt)
				}
			}
			lastTick = now
			p.AnimationFrameRate(prismBackdropFrameRate)
		}
		aRose, aAmber, aSky, aMint, aIndigo := float32(0.15), float32(0.10), float32(0.16), float32(0.12), float32(0.17)
		if !p.Theme().Dark {
			aRose, aAmber, aSky, aMint, aIndigo = 0.11, 0.09, 0.12, 0.09, 0.12
		}
		v.Color(prismGround, ground)
		v.Color(prismC0, IconRose.Alpha(aRose)).
			Color(prismC1, IconAmber.Alpha(aAmber)).
			Color(prismC2, IconSky.Alpha(aSky)).
			Color(prismC3, IconMint.Alpha(aMint)).
			Color(prismC4, IconIndigo.Alpha(aIndigo))
		v.Vec2(prismSize, r.W, r.H).Float(prismTime, phase)
		prismGlow.Draw(p, r, shader.Options{Values: v})
	})

	ui.Effect(func() {
		moving = !hidden.Get() && !c.Preferences().ReduceMotion
		lastTick = time.Time{}
		layer.Repaint()
	})
}
