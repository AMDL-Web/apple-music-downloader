package ui

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// flySource marks el as part of the element from on the screen under the
// page: while the page moves, the page's part flies from it, and it hides
// as long as that part flies or morphs. It reports whether el is the part's
// source in this frame: several elements can go by one name, as two tiles
// of one album, and only one is, the one where the source was in the frame
// before (sourceNearer); only that one hides.
func (a *App) flySource(el ui.Element, from string, part flightPart, text string, size float32) bool {
	return a.markSource(el, from, part, text, size, true)
}

// markSource is flySource, hiding el while its part flies only if hide.
func (a *App) markSource(el ui.Element, from string, part flightPart, text string, size float32, hide bool) bool {
	return a.registerSource(&flightSourceReg{
		el:   el,
		from: from,
		part: part,
		text: text,
		size: size,
		hide: hide,
		tone: 1,
	})
}

// registerSource records a mounted source element on a.fly.sources so
// stepFlight evaluates its bounds each frame, attaches its reactive
// visibility binding, and removes it when its component unmounts.
func (a *App) registerSource(reg *flightSourceReg) bool {
	a.ensureSignals()
	f := &a.fly
	f.sources = append(f.sources, reg)
	ui.OnCleanup(func() {
		for i, x := range f.sources {
			if x == reg {
				f.sources = append(f.sources[:i], f.sources[i+1:]...)
				break
			}
		}
	})
	if reg.hide {
		reg.el.Style(s.Invisible(func() bool {
			_ = a.sig.fly.Get()
			return reg.hidden
		}))
	}
	return a.evalSourceReg(reg)
}

// evalSourceReg updates f.src[reg.part] if reg is the best mounted source for
// the active flight.
func (a *App) evalSourceReg(reg *flightSourceReg) bool {
	f := &a.fly
	if !reg.el.Valid() || reg.from == "" || reg.from != f.from {
		return false
	}
	if reg.part == partCover && !f.moving && f.q == 0 && f.pick.W <= 0 && a.Screen == ScreenAlbum {
		// The frame of the click: the tile clicked names the page as it
		// builds, and its cover is the first of that name built after.
		f.pick = reg.el.Bounds()
	}
	if !f.moving || f.still {
		return false
	}
	box := reg.el.Bounds()
	if cur := f.src[reg.part]; cur.ok && !f.sourceNearer(reg.part, box, cur.box) {
		return false
	}
	ink := float32(0)
	if reg.hasSpan && box.W > 0 {
		ink = ui.ShapeRichText([]ui.Span{reg.span}, s.Attr{}, box.W).Width
	}
	f.src[reg.part] = flightSrc{
		box:      box,
		text:     reg.text,
		size:     reg.size,
		maxLines: reg.maxLines,
		color:    reg.color,
		ink:      ink,
		build:    reg.build,
		hi:       reg.hi,
		ok:       true,
		tone:     reg.tone,
		dim:      reg.dim,
		shadow:   reg.shadow,
	}
	return true
}

// sourceNearer reports whether box, an element going by the name the page
// flies from, is a better source for part than cur, one before it: nearer
// where the source was in the frame before, or, in a flight's first frame
// or one after a screen built anew, whose elements had no place yet, nearer
// the cover clicked (pick); with neither, shown where cur is not, as a tile
// on the screen is against one of the same album scrolled out of it.
func (f *flight) sourceNearer(part flightPart, box, cur ui.Rect) bool {
	was := f.srcWas[part].box
	if !f.srcWas[part].ok || was.W <= 0 {
		was = ui.Rect{}
		if part == partCover {
			was = f.pick
		}
	}
	if was.W > 0 {
		return centerDist(box, was) < centerDist(cur, was)
	}
	return f.onScreen(box) && !f.onScreen(cur)
}

// onScreen reports whether some of box shows: in the main column, and not
// cut off whole by the list that holds it (flightClip).
func (f *flight) onScreen(box ui.Rect) bool {
	m := f.main
	if box.X+box.W <= m.X || box.X >= m.X+m.W || box.Y+box.H <= m.Y || box.Y >= m.Y+m.H {
		return false
	}
	top, bottom := f.flightClip(box)
	return top+bottom < box.H
}

func centerDist(a, b ui.Rect) float32 {
	dx, dy := a.X+a.W/2-(b.X+b.W/2), a.Y+a.H/2-(b.Y+b.H/2)
	return dx*dx + dy*dy
}

// flySourceLabel marks el, a label of the element from on the screen under
// the page saying text in color, as flySource does, for the page's label
// to swap with (flyLabel), as part.
func (a *App) flySourceLabel(el ui.Element, from string, part flightPart, text string, color s.Color) {
	a.registerSource(&flightSourceReg{
		el:    el,
		from:  from,
		part:  part,
		text:  text,
		color: color,
		hide:  true,
		tone:  1,
	})
}

// flySourceText builds a text of the element from on the screen under the
// page with build, set as span and in color, clamped to at most maxLines lines,
// and marks it as flySource does: build also builds the copy of it that morphs
// into the page's (flightCopies).
func (a *App) flySourceText(build func() ui.Element, span ui.Span, from string, part flightPart, color s.Color, maxLines int) ui.Element {
	el := build()
	a.registerSource(&flightSourceReg{
		el:       el,
		from:     from,
		part:     part,
		text:     span.Text,
		size:     spanSize(span),
		maxLines: maxLines,
		color:    color,
		build:    build,
		span:     span,
		hasSpan:  true,
		hide:     true,
		tone:     1,
	})
	return el
}

// flySourceTag marks el, the quality tag of the element from on the screen
// under the page, saying text, gilt when hi, in fg: the page's flies from
// it as one box (flyTags).
func (a *App) flySourceTag(el ui.Element, from, text string, hi bool, fg s.Color) {
	a.registerSource(&flightSourceReg{
		el:    el,
		from:  from,
		part:  partTag,
		text:  text,
		color: fg,
		hi:    hi,
		hide:  true,
		tone:  1,
	})
}

// fliesFrom reports whether the album page is flying from or back to the
// element from in this frame, whose parts then mark themselves.
func (a *App) fliesFrom(from string) bool {
	f := &a.fly
	return f.moving && !f.still && from != "" && from == f.from
}

// flySourceBadge marks el, a badge on the cover of the element from, as
// part, which build builds again: a copy of it rides the flying cover's
// corner, fading out as the cover leaves and in as it lands, while el
// hides (flightCopies). Only a badge on the cover the page flies from is
// one (flySource): another element of the same name keeps its own.
func (a *App) flySourceBadge(el ui.Element, from string, part flightPart, build func() ui.Element) {
	a.ensureSignals()
	f := &a.fly
	reg := &flightBadgeReg{el: el, from: from, part: part, build: build}
	f.badges = append(f.badges, reg)
	ui.OnCleanup(func() {
		for i, x := range f.badges {
			if x == reg {
				f.badges = append(f.badges[:i], f.badges[i+1:]...)
				break
			}
		}
	})
	el.Style(s.Invisible(func() bool {
		_ = a.sig.fly.Get()
		return reg.hidden
	}))
	a.evalBadgeReg(reg)
}

func (a *App) evalBadgeReg(reg *flightBadgeReg) {
	if !a.fliesFrom(reg.from) || !reg.el.Valid() {
		return
	}
	f := &a.fly
	cover := f.srcWas[partCover]
	if !cover.ok {
		cover = f.src[partCover]
	}
	b := reg.el.Bounds()
	if cx, cy := b.X+b.W/2, b.Y+b.H/2; cover.ok && (cx < cover.box.X || cx > cover.box.X+cover.box.W || cy < cover.box.Y || cy > cover.box.Y+cover.box.H) {
		return
	}
	f.src[reg.part] = flightSrc{box: b, build: reg.build, ok: true}
}

// flySourceCover marks el, the cover of the element from with corners of
// radius, as flySource does, with its tone and dim (widgets.Cover's Color
// and Dim) and how much of a hero cover's shadow it drops: the page's cover
// leaves and lands with them (flyCover), not with its own.
func (a *App) flySourceCover(el ui.Element, from string, radius, tone, dim, shadow float32) {
	a.registerSource(&flightSourceReg{
		el:     el,
		from:   from,
		part:   partCover,
		size:   radius,
		hide:   true,
		tone:   tone,
		dim:    dim,
		shadow: shadow,
	})
}

// flySourceCoverShown is flySourceCover for a cover that stays in view
// beside the page, the sidebar card's: the page's cover leaves it and lands
// on it, and it shows all the while.
func (a *App) flySourceCoverShown(el ui.Element, from string, radius float32) {
	a.registerSource(&flightSourceReg{
		el:   el,
		from: from,
		part: partCover,
		size: radius,
		hide: false,
		tone: 1,
	})
}

// flySourceCard marks el, a whole card of the element from with corners of
// radius, as what the page grows out of (flight.card), when it opens from
// from.
func (a *App) flySourceCard(el ui.Element, from string, radius float32) {
	f := &a.fly
	reg := &flightCardReg{el: el, from: from, radius: radius}
	f.cards = append(f.cards, reg)
	ui.OnCleanup(func() {
		for i, x := range f.cards {
			if x == reg {
				f.cards = append(f.cards[:i], f.cards[i+1:]...)
				break
			}
		}
	})
	if f.moving && !f.still && from != "" && from == f.from && el.Valid() {
		f.card = flightSrc{box: el.Bounds(), size: radius, ok: true}
	}
}
