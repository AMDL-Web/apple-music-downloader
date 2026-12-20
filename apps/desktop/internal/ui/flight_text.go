package ui

import (
	"math"
	"runtime"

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
		if src.text == d.text {
			switch d.part {
			case partArtist:
				ft.resizeArtist = artistNeedsCopy(src, ft)
				ft.advance = textAdvance{src.box.W, dst.W}
				if ft.resizeArtist {
					f.own[d.part] = false
					// A clipped box measures available room, not tracking.
					c := a.uiCtx()
					ft.advance = textAdvance{
						c.ShapeText(src.text, style.FontSize(src.size), 0).Width,
						c.ShapeText(src.text, style.FontSize(ft.size), 0).Width,
					}
				}
			case partTitle:
				// A title stretches to fill its column. Only fit the actual
				// glyph run, and leave wrapping/ellipsis to the existing paths.
				c := a.uiCtx()
				from := c.ShapeText(src.text, displayStyleFor(src.text, src.size), 0)
				to := c.ShapeText(d.text, displayStyleFor(d.text, d.size), 0)
				if len(from.Lines) == 1 && len(to.Lines) == 1 && from.Width <= src.box.W && to.Width <= dst.W {
					ft.advance = textAdvance{from.Width, to.Width}
				} else {
					key := titleWrapKey{from, to, src.box.W, src.box.H, dst.W, dst.H, src.size, d.size, src.maxLines}
					if f.titleWrap.key != key {
						w, _ := wordMorphWith(c, src, d.span, dst)
						f.titleWrap = titleWrap{key: key, words: w}
					}
					f.words[d.part] = f.titleWrap.words
				}
			}
		}
		f.texts[d.part] = ft
	}
}

// artistNeedsCopy reports whether a morphing artist text must stay on the
// dynamically resized copy because either endpoint is ellipsized. When
// neither endpoint is truncated, partArtist follows the word-flight midpoint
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
// rasterscale unscaled() slack (~0.43%) and contributes less than half a
// physical pixel, align the residual translation to the device grid. Rounding
// whole DIPs instead makes slow landing frames jump two pixels at 2x.
func textFlightPose(c *ui.Context, dx, dy, sc, span float32) style.Transform {
	if sc == 0 {
		sc = 1
	}
	ds := math.Abs(float64(sc - 1))
	if ds < 0.0043 {
		px := float32(1)
		if c != nil {
			px = c.Scale().Get() * c.Zoom()
		}
		if ds*float64(max(span, 1)*px) < 0.5 {
			return style.Transform{
				X: float32(math.Round(float64(dx*px))) / px,
				Y: float32(math.Round(float64(dy*px))) / px,
			}
		}
	}
	return style.Transform{
		X:       dx,
		Y:       dy,
		Scale:   sc,
		OriginX: style.Frac(0),
		OriginY: style.Frac(0),
	}
}

// Both native layers must trace the same edges across the handoff. Optical
// tracking means a 15pt name scaled by 17/15 need not be as wide as at 17pt.
func morphTextPose(c *ui.Context, src flightSrc, dst flightText, t float32, useDst bool) style.Transform {
	box, size := src.box, src.size
	if useDst {
		box, size = dst.box, dst.size
	}
	sc := float32(1)
	if size > 0 {
		sc = lerp(src.size, dst.size, t) / size
	}
	dx := lerp(src.box.X, dst.box.X, t) - box.X
	dy := lerp(src.box.Y, dst.box.Y, t) - box.Y
	pose := textFlightPose(c, dx, dy, sc, max(box.W, box.H))
	if dst.advance.valid() && pose.Scale != 0 {
		pose.ScaleX = dst.advance.scale(t, useDst) / sc
	}
	return pose
}

// updateTextOwnLines updates f.own[part] for morphing texts using the current
// frame's travel progress and measured line widths.
func (a *App) updateTextOwnLines() {
	f := &a.fly
	t := f.travel()
	in := a.Screen == ScreenAlbum
	for _, d := range f.dests {
		if d.kind != destText || f.paired[d.part] != morphs {
			continue
		}
		if f.texts[d.part].resizeArtist {
			continue
		}
		if f.words[d.part] != nil || f.texts[d.part].advance.valid() {
			if in && t >= 0.5 || !in && t <= 0.5 {
				f.own[d.part] = in
			}
			continue
		}
		src := f.src[d.part]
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
	)
	if runtime.GOOS != "js" {
		el.Blur(func() float64 {
			_ = a.sig.fly.Get()
			if !f.moving || f.paired[partKicker] == swaps || f.growing() || f.still || f.grow {
				return 0
			}
			from := f.partsFrom()
			op := unit((f.q - from) / (1 - from))
			return flightBlurRadius(op)
		})
	}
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
	)
	if runtime.GOOS != "js" {
		row.Blur(func() float64 {
			_ = a.sig.fly.Get()
			if !f.moving || f.paired[partTag] == morphs || f.growing() || f.still || f.grow {
				return 0
			}
			from := f.partsFrom()
			op := unit((f.q - from) / (1 - from))
			return flightBlurRadius(op)
		})
	}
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

// flyHeroTrailTags keeps the queue hero's non-flying trailing tags (the
// track-count capsule at the end of the tag row) aligned on the same row and
// spaced 10 DIPs clear of the rightmost flying pill (or morphing quality tag)
// throughout a hero flight.
func (a *App) flyHeroTrailTags(el ui.Element, from string) {
	a.ensureSignals()
	f := &a.fly
	el.Style(
		ui.LivePose(func() style.Transform {
			_ = a.sig.fly.Get()
			if !f.moving || f.still || f.grow || f.from != from {
				return style.Transform{}
			}
			dx, dy, ok := f.heroAnchorDelta(partFallback, partALAC, partTag)
			if !ok {
				return style.Transform{}
			}
			return style.Transform{X: dx, Y: dy}
		}),
	)
}

// flyHeroUnpairedPill keeps a hero trailing pill aligned beside its preceding
// flying pill (or morphing quality tag) only when it did not pair into a direct
// flight (f.paired[part] != flies).
func (a *App) flyHeroUnpairedPill(el ui.Element, from string, part flightPart) {
	a.ensureSignals()
	f := &a.fly
	var anchors []flightPart
	if part == partFallback {
		anchors = []flightPart{partALAC, partTag}
	} else {
		anchors = []flightPart{partTag}
	}
	el.Style(ui.LivePose(func() style.Transform {
		_ = a.sig.fly.Get()
		if !f.moving || f.still || f.grow || f.from != from || f.paired[part] == flies {
			return style.Transform{}
		}
		dx, dy, ok := f.heroAnchorDelta(anchors...)
		if !ok {
			return style.Transform{}
		}
		return style.Transform{X: dx, Y: dy}
	}))
}

// flyText shows el, a text of the album page set as span in colorFn, at
// most roomFn() wide, as this frame of a flight has it: when its match under
// the page says the same, or begins the same, it morphs, shown here in its
// own lines and as a copy of its match before (flightCopies); otherwise as
// flyPage shows a part.
func (a *App) flyText(el ui.Element, part flightPart, span ui.Span, colorFn func() style.Color, roomFn func() float32) {
	a.ensureSignals()
	c := ui.Current()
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
				return mixResolvedFor(c, f.src[part].color, col, f.travel(), a.isDark(c))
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
				return textFlightPose(c, lerp(src.box.X, dst.X, t)-dst.X, lerp(src.box.Y, dst.Y, t)-dst.Y, sc, max(dst.W, dst.H))
			case morphs:
				if f.words[part] != nil || !f.own[part] {
					return style.Transform{}
				}
				src := f.src[part]
				dst := f.texts[part]
				if !src.ok || dst.box.W <= 0 || size <= 0 {
					return style.Transform{}
				}
				return morphTextPose(c, src, dst, f.travel(), true)
			default:
				return style.Transform{}
			}
		}),
	)
	if runtime.GOOS != "js" {
		el.Blur(func() float64 {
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
			return flightBlurRadius(op)
		})
	}
}
