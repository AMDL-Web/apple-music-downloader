package ui

import (
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// spanSize extracts the resolved font size from a MyGo 1.0 ui.Span's style.
func spanSize(span ui.Span) float32 {
	return style.Resolve(span.Style).FontSize()
}

func (a *App) registerDest(d *flightDestReg) {
	f := &a.fly
	if d.kind == destText && d.part == partArtist && d.el.Valid() {
		d.trunc = d.el.Truncated()
	}
	f.dests = append(f.dests, d)
	ui.OnCleanup(func() {
		for i, x := range f.dests {
			if x == d {
				f.dests = append(f.dests[:i], f.dests[i+1:]...)
				break
			}
		}
	})
	if f.moving {
		a.evalDestReg(d)
	}
}

func (a *App) evalDestReg(d *flightDestReg) {
	f := &a.fly
	if !d.el.Valid() {
		return
	}
	switch d.kind {
	case destLabel:
		dst, src := d.el.LayoutBounds(), f.src[partKicker]
		if dst.W > 0 {
			f.matched = true
		}
		if f.still || !src.ok || dst.W <= 0 || src.box.W <= 0 {
			f.paired[partKicker] = unpaired
			return
		}
		f.paired[partKicker] = swaps
		f.label = flightLabel{box: dst, text: d.text, color: d.destColor()}

	case destTag:
		src := f.src[partTag]
		qual, text, hi := d.quality, d.text, d.hi
		if d.tagFn != nil {
			qual, text, hi = d.tagFn()
		}
		dst := ui.Rect{}
		if text != "" && qual.Valid() {
			dst = qual.LayoutBounds()
		}
		if dst.W > 0 {
			f.matched = true
		}
		if !a.tagFlies() || dst.W <= 0 || src.box.W <= 0 {
			f.paired[partTag] = unpaired
			return
		}
		f.paired[partTag] = morphs
		f.tag = flightTag{box: dst, text: text, hi: hi, fg: d.destColor()}

	case destPill:
		src := f.src[d.part]
		dst := d.el.LayoutBounds()
		if dst.W > 0 {
			f.matched = true
		}
		if f.still || f.grow || !src.ok || dst.W <= 0 || src.box.W <= 0 || src.text == "" || src.text != d.text {
			f.paired[d.part] = unpaired
			return
		}
		f.paired[d.part] = flies
		f.pills[d.part] = flightTag{box: dst, text: d.text, hi: d.hi, fg: d.destColor()}

	case destText:
		dst, src := d.el.LayoutBounds(), f.src[d.part]
		if dst.W > 0 {
			f.matched = true
		}
		if f.still || !src.ok || dst.W <= 0 || src.box.W <= 0 {
			f.paired[d.part] = unpaired
			return
		}
		col := d.destColor()
		ft := flightText{box: dst, size: d.size, color: col}
		if d.trunc != nil {
			ft.truncated = d.trunc.Peek()
			ft.truncKnown = true
		}
		if src.build == nil || !sameText(src.text, d.text) {
			p := flies
			if d.text != src.text {
				p = crosses
			}
			f.paired[d.part] = p
			f.texts[d.part] = ft
			return
		}
		f.paired[d.part] = morphs
		f.texts[d.part] = ft
		if d.part == partTitle {
			if w, ok := wordMorph(src, d.span, dst); ok {
				f.words[d.part] = w
				return
			}
		}
		if d.part == partArtist && src.text == d.text && artistNeedsCopy(src, ft) {
			f.own[d.part] = false
		}
	}
}

// artistNeedsCopy reports whether a morphing artist text must stay on the
// dynamically resized source copy because either endpoint is ellipsized. When
// neither endpoint is truncated, partArtist follows the standard textSwap
// handoff so native 15pt/17pt glyphs swap mid-flight instead of popping at
// rest or on the first close frame.
func artistNeedsCopy(src flightSrc, dst flightText) bool {
	srcTrunc := src.truncated
	if !src.truncKnown && src.size > 0 && src.box.W > 0 {
		srcTrunc = ui.ShapeText(src.text, style.FontSize(src.size), 0).Width > src.box.W+0.5
	}
	dstTrunc := dst.truncated
	if !dst.truncKnown && dst.size > 0 && dst.box.W > 0 {
		dstTrunc = ui.ShapeText(src.text, style.FontSize(dst.size), 0).Width > dst.box.W+0.5
	}
	return srcTrunc || dstTrunc
}

// textFlightPose builds the LivePose transform for a flying/morphing text at
// offset (dx, dy) and scale sc over a box of width span. Once sc enters MyGo's
// rasterscale unscaled() slack (~0.43%) and contributes less than half a DIP
// across the text, it drops Scale to 1 and integer-aligns the residual
// translation so MyGo does not drop glyph supersampling and bilinear-blur the
// 1x glyph atlas on the final landing frames.
func textFlightPose(dx, dy, sc, span float32) style.Transform {
	if sc == 0 {
		sc = 1
	}
	ds := math.Abs(float64(sc - 1))
	if ds < 0.0043 && ds*float64(max(span, 1)) < 0.5 {
		sc = 1
	}
	if sc == 1 {
		rx, ry := float32(math.Round(float64(dx))), float32(math.Round(float64(dy)))
		if rx == 0 && ry == 0 {
			return style.Transform{}
		}
		return style.Transform{X: rx, Y: ry}
	}
	return style.Transform{
		X:       dx,
		Y:       dy,
		Scale:   sc,
		OriginX: style.Frac(0),
		OriginY: style.Frac(0),
	}
}

// updateTextOwnLines updates f.own[part] for morphing texts using the current
// frame's travel progress and measured line widths.
func (a *App) updateTextOwnLines() {
	f := &a.fly
	t := f.travel()
	in := a.Screen == ScreenAlbum
	for _, d := range f.dests {
		if d.kind != destText || f.paired[d.part] != morphs || f.words[d.part] != nil {
			continue
		}
		src := f.src[d.part]
		if d.part == partArtist && src.text == d.text {
			if artistNeedsCopy(src, f.texts[d.part]) {
				f.own[d.part] = false
			} else if in && t >= 1-textSwap || !in && t <= textSwap {
				f.own[d.part] = in
			}
			continue
		}
		dst := f.texts[d.part].box
		if dst.W <= 0 || src.size <= 0 || d.size <= 0 {
			continue
		}
		// The lines it left grow with it: past the page's room, it takes the
		// lines it goes to sooner.
		x := lerp(src.box.X, dst.X, t)
		w := src.ink * lerp(1, d.size/src.size, t)
		if f.own[d.part] {
			ink := ui.ShapeRichText([]ui.Span{d.span}, style.Attr{}, dst.W).Width
			w = ink * lerp(src.size/d.size, 1, t)
		}
		if over := x+w > dst.X+d.destRoom()+0.5; in && (over || t >= 1-textSwap) || !in && (over || t <= textSwap) {
			f.own[d.part] = in
		}
	}
}

// flyLabel shows el, the album page's label saying text in colorFn, as this
// frame of a flight has it: it swaps with its match under the page; with
// no match, it rises in. What the match's element has with no place on the
// page, as the queue hero's track count, fades with its screen where it
// is.
func (a *App) flyLabel(el ui.Element, text string, colorFn func() style.Color) {
	a.ensureSignals()
	f := &a.fly
	a.registerDest(&flightDestReg{
		el:      el,
		part:    partKicker,
		text:    text,
		colorFn: colorFn,
		kind:    destLabel,
	})
	el.Style(
		style.Invisible(func() bool {
			_ = a.sig.fly.Get()
			return f.moving && f.paired[partKicker] == swaps
		}),
		ui.LiveOpacity(func() float32 {
			_ = a.sig.fly.Get()
			if !f.moving || f.paired[partKicker] == swaps {
				return 1
			}
			if f.growing() {
				return a.lateShown()
			}
			from := f.partsFrom()
			return unit((f.q - from) / (1 - from))
		}),
		ui.LivePose(func() style.Transform {
			_ = a.sig.fly.Get()
			if !f.moving || f.paired[partKicker] == swaps || f.growing() || f.still {
				return style.Transform{}
			}
			return style.Transform{Y: flightRise * (1 - f.travel())}
		}),
	).Blur(func() float64 {
		_ = a.sig.fly.Get()
		if !f.moving || f.paired[partKicker] == swaps || f.growing() || f.still || f.grow {
			return 0
		}
		from := f.partsFrom()
		op := unit((f.q - from) / (1 - from))
		if op > 0 && op < 1 {
			return float64(flightBlur * (1 - op))
		}
		return 0
	})
}

// tagFlies reports whether the album page's quality tag flies, as one box,
// from its match under the page in this frame (flyTags).
func (a *App) tagFlies() bool {
	f := &a.fly
	return f.moving && !f.still && f.src[partTag].ok
}

// flyTags shows the album page's row of tags as this frame of a flight has
// it: its first, quality, morphs from its match under the page as one box,
// which flightCopies draws, its text changing inside it, and the rest of the
// row moves with it; with no match, the row rises.
func (a *App) flyTags(row ui.Element, tagFn func() (ui.Element, string, bool), fgFn func() style.Color) {
	a.ensureSignals()
	f := &a.fly
	a.registerDest(&flightDestReg{
		el:      row,
		part:    partTag,
		tagFn:   tagFn,
		colorFn: fgFn,
		kind:    destTag,
	})
	row.Style(
		ui.LiveOpacity(func() float32 {
			_ = a.sig.fly.Get()
			if !f.moving || f.paired[partTag] == morphs {
				return 1
			}
			if f.growing() {
				return a.lateShown()
			}
			from := f.partsFrom()
			return unit((f.q - from) / (1 - from))
		}),
		ui.LivePose(func() style.Transform {
			_ = a.sig.fly.Get()
			if !f.moving {
				return style.Transform{}
			}
			if f.paired[partTag] == morphs {
				src := f.src[partTag].box
				dst := f.tag.box
				t := f.travel()
				curRight := lerp(src.X, dst.X, t) + lerp(src.W, dst.W, f.tagExpand())
				return style.Transform{
					X: curRight - (dst.X + dst.W),
					Y: lerp(src.Y, dst.Y, t) - dst.Y,
				}
			}
			if !f.growing() && !f.still {
				return style.Transform{Y: flightRise * (1 - f.travel())}
			}
			return style.Transform{}
		}),
	).Blur(func() float64 {
		_ = a.sig.fly.Get()
		if !f.moving || f.paired[partTag] == morphs || f.growing() || f.still || f.grow {
			return 0
		}
		from := f.partsFrom()
		op := unit((f.q - from) / (1 - from))
		if op > 0 && op < 1 {
			return float64(flightBlur * (1 - op))
		}
		return 0
	})
}

// flyPill pairs a trailing status pill on the album page (partALAC or
// partFallback) with its matching pill on the queue hero so it glides cleanly
// between their boxes via flightCopies without blurring or fading out.
func (a *App) flyPill(el ui.Element, part flightPart, text string, warn bool, fgFn func() style.Color) {
	a.ensureSignals()
	f := &a.fly
	a.registerDest(&flightDestReg{
		el:      el,
		part:    part,
		text:    text,
		hi:      warn,
		colorFn: fgFn,
		kind:    destPill,
	})
	el.Style(style.Invisible(func() bool {
		_ = a.sig.fly.Get()
		return f.moving && f.paired[part] == flies
	}))
}

// flyHeroTrailTags keeps the queue hero's non-flying sibling tags (such as the
// track-count capsule beside the quality tag) aligned on the same row and
// spaced clear of the morphing quality tag's live right edge throughout a hero
// flight, and fades them out before a flying trailing pill (such as an ALAC
// integrity badge) closes the slot on Open or fades them in once the slot opens
// on Close.
func (a *App) flyHeroTrailTags(el ui.Element, from string) {
	a.ensureSignals()
	f := &a.fly
	el.Style(
		ui.LivePose(func() style.Transform {
			_ = a.sig.fly.Get()
			if !f.moving || f.still || f.grow || f.from != from || f.paired[partTag] != morphs {
				return style.Transform{}
			}
			src, dst := f.src[partTag].box, f.tag.box
			if !f.src[partTag].ok || src.W <= 0 || dst.W <= 0 {
				return style.Transform{}
			}
			t := f.travel()
			if t <= 0 {
				return style.Transform{}
			}
			curRight := lerp(src.X, dst.X, t) + lerp(src.W, dst.W, f.tagExpand())
			return style.Transform{
				X: curRight - (src.X + src.W),
				Y: lerp(src.Y, dst.Y, t) - src.Y,
			}
		}),
		ui.LiveOpacity(func() float32 {
			_ = a.sig.fly.Get()
			if !f.moving || f.still || f.grow || f.from != from || f.paired[partTag] != morphs {
				return 1
			}
			nextX, ok := f.firstFlyingTrailPillX()
			if !ok {
				return 1
			}
			b := el.LayoutBounds()
			if b.W <= 0 {
				return 1
			}
			src, dst := f.src[partTag].box, f.tag.box
			t := f.travel()
			curRight := lerp(src.X, dst.X, t) + lerp(src.W, dst.W, f.tagExpand())
			slot := nextX - (curRight + 10)
			return smoothstep(b.W+2, b.W+10, slot)
		}),
	)
}

// flyHeroUnpairedPill keeps a hero trailing pill aligned beside the morphing
// quality tag only when it did not pair into a direct flight (f.paired[part] != flies).
func (a *App) flyHeroUnpairedPill(el ui.Element, from string, part flightPart) {
	a.ensureSignals()
	f := &a.fly
	el.Style(ui.LivePose(func() style.Transform {
		_ = a.sig.fly.Get()
		if !f.moving || f.still || f.grow || f.from != from || f.paired[partTag] != morphs || f.paired[part] == flies {
			return style.Transform{}
		}
		src, dst := f.src[partTag].box, f.tag.box
		if !f.src[partTag].ok || src.W <= 0 || dst.W <= 0 {
			return style.Transform{}
		}
		t := f.travel()
		if t <= 0 {
			return style.Transform{}
		}
		curRight := lerp(src.X, dst.X, t) + lerp(src.W, dst.W, f.tagExpand())
		return style.Transform{
			X: curRight - (src.X + src.W),
			Y: lerp(src.Y, dst.Y, t) - src.Y,
		}
	}))
}

// flyText shows el, a text of the album page set as span in colorFn, at
// most roomFn() wide, as this frame of a flight has it: when its match under
// the page says the same, or begins the same, it morphs, shown here in its
// own lines and as a copy of its match before (flightCopies); otherwise as
// flyPage shows a part.
func (a *App) flyText(el ui.Element, part flightPart, span ui.Span, colorFn func() style.Color, roomFn func() float32) {
	a.ensureSignals()
	f := &a.fly
	size := spanSize(span)
	a.registerDest(&flightDestReg{
		el:      el,
		part:    part,
		text:    span.Text,
		size:    size,
		colorFn: colorFn,
		span:    span,
		roomFn:  roomFn,
		kind:    destText,
	})
	el.Style(
		style.Invisible(func() bool {
			_ = a.sig.fly.Get()
			return f.moving && f.paired[part] == morphs && (f.words[part] != nil || !f.own[part])
		}),
		style.TextColor(func() style.Color {
			_ = a.sig.fly.Get()
			col := colorFn()
			if f.moving && f.paired[part] == morphs && f.words[part] == nil && f.own[part] {
				return f.src[part].color.Mix(col, f.travel())
			}
			return col
		}),
		ui.LiveOpacity(func() float32 {
			_ = a.sig.fly.Get()
			if !f.moving {
				return 1
			}
			switch f.paired[part] {
			case unpaired:
				if f.growing() {
					return a.lateShown()
				}
				from := f.partsFrom()
				return unit((f.q - from) / (1 - from))
			case crosses:
				return unit((f.q - f.partsFrom()) / 0.45)
			default:
				return 1
			}
		}),
		ui.LivePose(func() style.Transform {
			_ = a.sig.fly.Get()
			if !f.moving || f.still {
				return style.Transform{}
			}
			switch f.paired[part] {
			case unpaired:
				if !f.growing() {
					return style.Transform{Y: flightRise * (1 - f.travel())}
				}
				return style.Transform{}
			case flies, crosses:
				src := f.src[part]
				dst := f.texts[part].box
				if !src.ok || dst.W <= 0 {
					return style.Transform{}
				}
				t := f.travel()
				sc := float32(1)
				if (part == partTitle || part == partArtist) && size > 0 {
					sc = lerp(src.size/size, 1, t)
				}
				return textFlightPose(lerp(src.box.X, dst.X, t)-dst.X, lerp(src.box.Y, dst.Y, t)-dst.Y, sc, max(dst.W, dst.H))
			case morphs:
				if f.words[part] != nil || !f.own[part] {
					return style.Transform{}
				}
				src := f.src[part]
				dst := f.texts[part].box
				if !src.ok || dst.W <= 0 || size <= 0 {
					return style.Transform{}
				}
				t := f.travel()
				sc := lerp(src.size/size, 1, t)
				return textFlightPose(lerp(src.box.X, dst.X, t)-dst.X, lerp(src.box.Y, dst.Y, t)-dst.Y, sc, max(dst.W, dst.H))
			default:
				return style.Transform{}
			}
		}),
	).Blur(func() float64 {
		_ = a.sig.fly.Get()
		if !f.moving || f.still || f.grow {
			return 0
		}
		var op float32 = 1
		switch f.paired[part] {
		case unpaired:
			from := f.partsFrom()
			op = unit((f.q - from) / (1 - from))
		case crosses:
			op = unit((f.q - f.partsFrom()) / 0.45)
		}
		if op > 0 && op < 1 {
			return float64(flightBlur * (1 - op))
		}
		return 0
	})
}
