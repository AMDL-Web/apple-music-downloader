package widgets

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

// prismGlow renders an asymmetric, slowly flowing four-color ambient mesh
// using AMDL's signature icon spectrum (coral rose, periwinkle indigo, warm
// amber gold, mint emerald). A low-frequency domain warp turns the soft
// Gaussian light pools into organic liquid folds, evaluated in floating point
// and dithered once so dark grounds stay completely free of 8-bit banding.
var prismGlow = shader.MustCompile(`package main

var Ground vec4
var C0 vec4
var C1 vec4
var C2 vec4
var C3 vec4

var Size vec2
var Time float

func softBlob(p vec2, center vec2, radius vec2) float {
	d := (p - center) / radius
	r2 := dot(d, d)
	return exp(-1.65 * r2)
}

func noise(p vec2) float {
	return fract(52.982919 * fract(dot(p, vec2(0.06711056, 0.00583715))))
}

func Fragment(dst vec4, pos vec2) vec4 {
	// Normalize coordinates to [0, 1] and apply a gentle low-frequency domain
	// warp so the light pools billow organically instead of reading as circles.
	uv := pos / max(Size, vec2(1.0, 1.0))
	t := Time * 0.24

	wuv := uv
	wuv.x += 0.065*sin(uv.y*3.1 + t*0.85) + 0.032*cos(uv.x*2.4 - t*0.62)
	wuv.y += 0.060*cos(uv.x*2.8 - t*0.73) + 0.030*sin(uv.y*3.6 + t*0.51)

	// Four asymmetric, incommensurate drifting orbits — deliberately off-corner
	// and varied in scale & aspect so colors sweep across and blend naturally.
	pRose := vec2(
		0.30 + 0.16*sin(t*0.71 + 0.6) + 0.06*cos(t*0.33),
		0.24 + 0.13*cos(t*0.57 + 1.1),
	)
	pIndigo := vec2(
		0.73 + 0.15*cos(t*0.53 + 2.0),
		0.34 + 0.17*sin(t*0.47 + 0.4),
	)
	pAmber := vec2(
		0.42 + 0.19*cos(t*0.43 + 3.4),
		0.76 + 0.12*sin(t*0.61 + 0.9),
	)
	pMint := vec2(
		0.68 + 0.16*sin(t*0.49 + 4.7),
		0.72 + 0.15*cos(t*0.39 + 2.2),
	)

	rRose := vec2(0.44+0.05*sin(t*0.41), 0.38+0.04*cos(t*0.37))
	rIndigo := vec2(0.48+0.05*cos(t*0.35), 0.46+0.05*sin(t*0.29))
	rAmber := vec2(0.40+0.04*sin(t*0.47), 0.34+0.04*cos(t*0.43))
	rMint := vec2(0.42+0.05*cos(t*0.31), 0.40+0.04*sin(t*0.53))

	mRose := C0.a * softBlob(wuv, pRose, rRose)
	mIndigo := C1.a * softBlob(wuv, pIndigo, rIndigo)
	mAmber := C2.a * softBlob(wuv, pAmber, rAmber)
	mMint := C3.a * softBlob(wuv, pMint, rMint)

	// Softly blend all four light fields over Ground without washing out the
	// center card contrast.
	c := Ground.rgb
	c = mix(c, C0.rgb, mRose)
	c = mix(c, C1.rgb, mIndigo)
	c = mix(c, C2.rgb, mAmber)
	c = mix(c, C3.rgb, mMint)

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
	prismSize   = prismGlow.Uniform("Size")
	prismTime   = prismGlow.Uniform("Time")
)

// AMDL icon spectrum colors sampled directly from apps/desktop/icon.png.
var (
	IconRose   = s.Hex("#fb7185")
	IconAmber  = s.Hex("#fbbf24")
	IconMint   = s.Hex("#34d399")
	IconIndigo = s.Hex("#818cf8")
)

// ShowPrismBackdrop renders an asymmetric, slowly flowing four-color ambient
// wash over ground using AMDL's icon palette. Motion pauses automatically when
// the window is hidden or macOS Reduce Motion is enabled, and light/dark tint
// weights follow the painter's active theme live without rebuilding the node.
func ShowPrismBackdrop(ground s.Color, flat bool) {
	if flat {
		return
	}
	c := ui.Current()
	hidden := c.WindowHidden()

	const initialPhase = float32(2.4)
	phase := initialPhase
	lastTick := time.Time{}

	layer := ui.Box().Key("prism-backdrop").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
	).PassThrough(true).Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		th := p.Theme()
		aRose, aIndigo, aAmber, aMint := float32(0.18), float32(0.20), float32(0.12), float32(0.15)
		if !th.Dark {
			aRose, aIndigo, aAmber, aMint = 0.13, 0.14, 0.11, 0.11
		}
		v := prismGlow.NewValues()
		setColor(v, prismGround, th.Resolve(ground))
		setColor(v, prismC0, IconRose.Alpha(aRose))
		setColor(v, prismC1, IconIndigo.Alpha(aIndigo))
		setColor(v, prismC2, IconAmber.Alpha(aAmber))
		setColor(v, prismC3, IconMint.Alpha(aMint))
		v.Vec2(prismSize, r.W, r.H).Float(prismTime, phase)
		prismGlow.Draw(p, r, shader.Options{Values: v})
	})

	loop := ui.OnFrame(func(fr ui.Frame) bool {
		if !lastTick.IsZero() {
			dt := fr.Now.Sub(lastTick).Seconds()
			if dt > 0 && dt < 0.25 {
				phase += float32(dt)
			}
		}
		lastTick = fr.Now
		layer.Repaint()
		return true
	})
	loop.Stop()

	ui.Effect(func() {
		paused := hidden.Get() || c.Preferences().ReduceMotion
		if paused {
			loop.Stop()
			lastTick = time.Time{}
			return
		}
		lastTick = time.Time{}
		loop.Start()
	})
	ui.OnCleanup(func() {
		loop.Stop()
	})
}
