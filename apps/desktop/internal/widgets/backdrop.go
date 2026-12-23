package widgets

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// BackdropShadow describes a large soft rounded-rectangle drop shadow (such as
// a Hero cover shadow) composited in float32 inside the backdrop pass before a
// single IGN dithered 8-bit quantization.
type BackdropShadow struct {
	// Rect is the shadow-casting box in the backdrop's local DIP coordinates.
	Rect    ui.Rect
	Radius  float32
	OffsetX float32
	OffsetY float32
	Blur    float32
	Spread  float32
	Color   s.Color
}

func (sh BackdropShadow) active() bool {
	return sh.Color.A > 0 && sh.Blur > 0.001 && sh.Rect.W+2*sh.Spread > 0 && sh.Rect.H+2*sh.Spread > 0
}

// BackdropShadowSource provides a comparable pointer hook to evaluate up to
// two BackdropShadows at paint time (after layout finishes) without breaking
// Backdrop's comparability for ui.Watch.
//
// When PairFn is set, its two shadows are composited back-to-front in a single
// float32 pass (slot 0 underneath, e.g. Queue's resting hero cover shadow;
// slot 1 on top, e.g. Album Detail's flying cover shadow). Otherwise Fn is
// evaluated as a single shadow.
type BackdropShadowSource struct {
	Fn     func(backdropBounds ui.Rect) BackdropShadow
	PairFn func(backdropBounds ui.Rect) [2]BackdropShadow
}

func (s *BackdropShadowSource) hasSource() bool {
	return s != nil && (s.PairFn != nil || s.Fn != nil)
}

func (s *BackdropShadowSource) eval(bounds ui.Rect) [2]BackdropShadow {
	if s == nil {
		return [2]BackdropShadow{}
	}
	if s.PairFn != nil {
		return s.PairFn(bounds)
	}
	if s.Fn != nil {
		return [2]BackdropShadow{s.Fn(bounds)}
	}
	return [2]BackdropShadow{}
}

// Backdrop lights a screen with an album's palette: two large blurred
// discs behind the content, as MyGo 云音乐's backdrop does with a cover's
// main color, drawn over the screen's ground (glow). A change of album
// eases from one palette to the next, and a screen with none (a
// transparent Light) eases the light out.
type Backdrop struct {
	// Ground is the screen's ground, opaque, which the discs light.
	Ground s.Color
	// Light and Deep are the two discs' colors: the palette's background
	// and a darker shade of it.
	Light, Deep s.Color
	// Strength scales the discs' opacity: about 0.55 on dark grounds,
	// 0.28 on light ones.
	Strength float32
	// Height bounds the lit band from the top.
	Height float32
	// From, while set, is the backdrop this one turns from, and Mix how
	// far, from 0 (From) to 1 (this one), as while a screen comes in over
	// another: the light shows mixed at once, moving with the screen
	// rather than on a clock of its own. The mix ends on one of the two,
	// which then shows without easing.
	From *Backdrop
	Mix  float32
	// Shadow, when non-nil, evaluates an optional float32-composited shadow in
	// backdrop-local DIP coordinates at paint time. Bump ShadowRev whenever
	// shadow geometry or opacity changes so cached opaque backdrops repaint
	// cleanly while steady frames stay 0-cost.
	Shadow    *BackdropShadowSource
	ShadowRev uint64
	// Flat leaves the discs out: the layer is built and eases as ever, but
	// draws nothing over the ground. The discs' shader is the costliest
	// thing a frame draws on the CPU, as a headless Tester does, for tests
	// that do not look at the light.
	Flat bool
}

type backdropState struct {
	mixed     bool
	lastMix   float32
	lastLight s.Color
	lastDeep  s.Color
}

type backdropPaint struct {
	ground    s.Color
	light     s.Color
	deep      s.Color
	flat      bool
	hasShadow bool
	shadowRev uint64
	shadow    *BackdropShadowSource
}

func (b *backdropPaint) unlit() bool {
	if b.hasShadow {
		return false
	}
	return b.flat || (b.light.A == 0 && b.deep.A == 0)
}

func (b *backdropPaint) equal(other backdropPaint) bool {
	return b.ground == other.ground &&
		b.light == other.light &&
		b.deep == other.deep &&
		b.flat == other.flat &&
		b.hasShadow == other.hasShadow &&
		b.shadowRev == other.shadowRev &&
		b.shadow == other.shadow
}

// Show builds the backdrop as a layer under its parent's other children.
func (b Backdrop) Show() {
	ShowBackdrop(func() Backdrop { return b })
}

// ShowBackdrop builds a reactive backdrop whose state follows read, easing
// between palettes and blending across flights without snapping or jumping.
// The returned Memo reports live whether the backdrop is currently painting
// non-ground pixels (glow discs or a hero shadow), including during ease-out.
func ShowBackdrop(read func() Backdrop) *ui.Memo[bool] {
	b0 := ui.Untrack(read)
	rawLight0, rawDeep0 := b0.discs()
	initH := b0.Height
	if b0.From != nil {
		initH = b0.From.Height + (b0.Height-b0.From.Height)*b0.Mix
	}
	st := &backdropState{
		mixed:     b0.From != nil,
		lastMix:   b0.Mix,
		lastLight: rawLight0,
		lastDeep:  rawDeep0,
	}
	lightAnim := ui.NewAnimatedColor(rawLight0, ui.Smooth)
	deepAnim := ui.NewAnimatedColor(rawDeep0, ui.Smooth)
	heightAnim := ui.NewAnimated(initH, ui.Smooth)

	ui.Watch(read, func(b, prev Backdrop) {
		rawLight, rawDeep := b.discs()
		// Text and ground switch together. Carrying glow colors from the
		// previous theme across that switch can obscure the new text.
		// Album changes on the same ground still ease as usual.
		if b.Ground != prev.Ground {
			lightAnim.Jump(rawLight)
			deepAnim.Jump(rawDeep)
		}
		if b.From != nil {
			if !st.mixed {
				// Entering a flight mix: snap to the destination's initial palette
				// when it differs from what was shown before so the destination
				// starts cleanly instead of easing from the previous screen, while
				// still easing smoothly if the palette arrives or changes mid-flight.
				if rawLight != st.lastLight || rawDeep != st.lastDeep {
					lightAnim.Jump(rawLight)
					deepAnim.Jump(rawDeep)
				}
				st.mixed = true
			}
			st.lastMix = b.Mix
			lightAnim.Set(rawLight)
			deepAnim.Set(rawDeep)
			heightAnim.Jump(b.From.Height + (b.Height-b.From.Height)*b.Mix)
		} else {
			if st.mixed {
				st.mixed = false
				if st.lastMix < 0.5 {
					// Returned to the From side (e.g. Back landed): reset so the
					// settled screen starts cleanly at its own color instead of
					// easing from the leaving page's palette.
					lightAnim.Jump(rawLight)
					deepAnim.Jump(rawDeep)
				}
			}
			lightAnim.Set(rawLight)
			deepAnim.Set(rawDeep)
			heightAnim.Set(b.Height)
		}
		st.lastLight, st.lastDeep = rawLight, rawDeep
	})

	paint := &backdropPaint{}
	opaqueGround := ui.NewMemo(func() bool {
		return read().Ground.A >= 128
	})
	host := ui.Box().Key("backdrop").Style(
		s.Position(s.Absolute),
		s.Top(0),
		s.Left(0),
		s.Right(0),
		s.Overflow(s.ClipX),
		s.Height(func() s.Length { return s.Px(heightAnim.Get()) }),
	).PassThrough(true)
	var layerOpaque, layerWall ui.Element
	hostBounds := func() ui.Rect { return host.Bounds() }
	host.Children(func() {
		ui.Show(opaqueGround.Get, func() {
			layerWall = ui.Element{}
			layerOpaque = ui.Box().Key("layer").Style(s.Width(s.Fill), s.Height(s.Fill)).Hidden(paint.unlit()).Cache().Draw(paint.drawGlow(hostBounds))
		}, func() {
			layerOpaque = ui.Element{}
			// Over a wallpaper, render uncached so glowOverBackdrop reads the
			// live wallpaper pixel via backdropAt and mixes in float32 without
			// translucent 8-bit alpha banding.
			layerWall = ui.Box().Key("layer-wall").Style(s.Width(s.Fill), s.Height(s.Fill)).Draw(paint.drawGlowOverBackdrop(hostBounds))
		})
	})
	ui.Effect(func() {
		b := read()
		light := lightAnim.Get()
		deep := deepAnim.Get()
		if b.From != nil {
			from, fromDeep := b.From.discs()
			light, deep = premix(from, light, b.Mix), premix(fromDeep, deep, b.Mix)
		}
		next := backdropPaint{
			ground:    b.Ground,
			light:     light,
			deep:      deep,
			flat:      b.Flat,
			hasShadow: b.Shadow.hasSource(),
			shadowRev: b.ShadowRev,
			shadow:    b.Shadow,
		}
		if !paint.equal(next) {
			*paint = next
			if layerOpaque.Valid() {
				// Even an empty cached layer renders into a full-size bitmap.
				// Follow the mixed colors so the last lit frame still draws.
				layerOpaque.Hidden(next.unlit()).Cache()
				layerOpaque.Repaint()
			}
			if layerWall.Valid() {
				layerWall.Repaint()
			}
		}
	})
	return ui.NewMemo(func() bool {
		b := read()
		if b.Shadow.hasSource() {
			return true
		}
		if b.Flat {
			return false
		}
		light := lightAnim.Get()
		deep := deepAnim.Get()
		if b.From != nil {
			from, fromDeep := b.From.discs()
			light, deep = premix(from, light, b.Mix), premix(fromDeep, deep, b.Mix)
		}
		return light.A > 0 || deep.A > 0
	})
}

// discs are the two discs' colors, Strength applied.
func (b Backdrop) discs() (light, deep s.Color) {
	if b.Light.A == 0 {
		return s.Transparent, s.Transparent
	}
	return b.Light.Alpha(b.Strength), b.Deep.Alpha(min(b.Strength*1.45, 1))
}

// premix is t of the way from a to b, mixed with premultiplied alpha as
// AnimateColor mixes, so that a light fading out keeps its hue.
func premix(a, b s.Color, t float32) s.Color {
	t = max(0, min(t, 1))
	aa, ba := float32(a.A)/255, float32(b.A)/255
	alpha := aa + (ba-aa)*t
	if alpha <= 0 {
		return s.Transparent
	}
	ch := func(x, y uint8) uint8 {
		return uint8(max(0, min((float32(x)*aa*(1-t)+float32(y)*ba*t)/alpha+0.5, 255)))
	}
	return s.RGBA(ch(a.R, b.R), ch(a.G, b.G), ch(a.B, b.B), alpha)
}
