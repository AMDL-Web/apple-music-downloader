package ui

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// wallDrop is how far below their place the recent covers are as they go
// out and come back (wallShown).
const wallDrop = 14

// wallShown is how much the queue's recent covers show under a hero's
// page: coming in, they sink and fade over the first part of the way, as
// the page's parts start to show (inParts) and a little after; going out,
// they rise back into their row over the whole way the page's parts have
// left them, from outParts down, landing as the flight ends.
func (f *flight) wallShown() float32 {
	if f.out {
		return 1 - smoothstep(0, outParts, f.q)
	}
	return 1 - smoothstep(0, inParts+0.15, f.q)
}

// flightCopies builds over the album page the copy of each text of it
// that morphs and shows in its match's lines (flyText): its match built
// again where it is, as wide, then moved and scaled towards the page's
// text, its color turning to the page's; the quality tag's box as it
// morphs (flyTags), from its match's place, size, gilt and color to the
// page's, the one's text fading out in it as the other's fades in; and the
// label as it swaps (flyLabel). Where they have not moved, they are their
// matches, drawn as those are.
func (a *App) flightCopies(k *Tokens) {
	a.ensureSignals()
	f := &a.fly
	ui.Show(func() bool {
		_ = a.sig.fly.Get()
		return f.moving
	}, func() {
		over := ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0)).PassThrough(true)
		over.Children(func() {
			ui.Dynamic(func() {
				_ = a.sig.fly.Get()
				if !f.moving {
					return
				}
				o, t := over.LayoutBounds(), f.travel()
				if f.growing() {
					// Where the surface carries the layer in this frame, not where it
					// did in the frame before.
					ridePrev := f.laidRide()
					o.X, o.Y = o.X-ridePrev.X+f.ride.X, o.Y-ridePrev.Y+f.ride.Y
				}
				if f.paired[partTag] == morphs {
					src, dst := f.src[partTag], f.tag
					gilt := func(hi bool) float32 {
						if hi {
							return 1
						}
						return 0
					}
					box, ink := tagBox(k, lerp(gilt(src.hi), gilt(dst.hi), t), src.color.Mix(dst.fg, t))
					box.Key("tag-copy").Style(
						style.Position(style.Absolute),
						style.Left(lerp(src.box.X, dst.box.X, t)-o.X),
						style.Top(lerp(src.box.Y, dst.box.Y, t)-o.Y),
						style.Width(lerp(src.box.W, dst.box.W, t)),
						style.Overflow(style.Clip),
					)
					box.Children(func() {
						// Word by word (tagMorph), as wide as the wider tag, so that
						// the box cuts the text rather than the text ending in an
						// ellipsis.
						ui.Box().Key("words").Style(
							style.Position(style.Absolute), style.Left(6), style.Top(0), style.Bottom(0),
							style.Width(max(src.box.W, dst.box.W)), style.Align(style.Center),
						).Children(func() { tagMorph(src.text, dst.text, t, ink) })
					})
				}
				a.flyBadges(o, f.lead())
				// The recent covers under a hero's page: at rest they are drawn
				// over the hero cover's shadow, so the page's cover, flying to or
				// from the hero, casts none on them either. They go and come back
				// on their own, slower than the screen under the page (wallShown).
				shown := f.wallShown()
				for i, w := range f.wall {
					attrs := []style.Attr{
						style.Position(style.Absolute),
						style.Left(w.box.X - o.X),
						style.Top(w.box.Y - o.Y),
						style.Width(w.box.W),
						style.Height(w.box.H),
						ui.LiveOpacity(shown),
					}
					if !f.still {
						attrs = append(attrs, ui.LivePose(style.Transform{Y: wallDrop * (1 - shown)}))
					}
					ui.Box().Key(fmt.Sprint("wall", i)).Style(attrs...).Children(w.build)
				}
				if f.paired[partKicker] == swaps {
					src, dst := f.src[partKicker], f.label
					at := func(el ui.Element, w, op float32) ui.Element {
						return el.Style(
							style.Position(style.Absolute),
							style.Left(lerp(src.box.X, dst.box.X, t)-o.X),
							style.Top(lerp(src.box.Y, dst.box.Y, t)-o.Y),
							style.Width(w),
							ui.LiveOpacity(op),
						)
					}
					// The words it leaves fade out as it sets off, its own fade in
					// as it lands, as the quality tag's do.
					at(label(k, src.text).Style(style.TextColor(src.color)), src.box.W, 1-unit((t-0.2)/0.4))
					at(label(k, dst.text).Style(style.TextColor(dst.color)), dst.box.W, unit((t-0.4)/0.4))
				}
				for part, src := range f.src {
					if w := f.words[part]; w != nil {
						drawWords(flightPart(part), w, src, f.texts[part], o, t)
						continue
					}
					if f.paired[part] != morphs || f.own[part] || src.build == nil {
						continue
					}
					dst := f.texts[part]
					w := src.box.W
					sc := float32(1)
					if t > 0 && src.size > 0 {
						sc = lerp(1, dst.size/src.size, t)
					}
					if flightPart(part) == partArtist && dst.box.W > 0 {
						w = artistFlightWidth(src, dst, t, sc)
					}
					ui.Box().Key(flightPart(part)).Style(style.Position(style.Absolute), style.Top(0), style.Left(0)).Children(func() {
						attrs := []style.Attr{
							style.Position(style.Absolute),
							style.Left(src.box.X - o.X),
							style.Top(src.box.Y - o.Y),
							style.Width(w),
							style.TextColor(src.color.Mix(dst.color, t)),
						}
						if t > 0 {
							attrs = append(attrs, ui.LivePose(style.Transform{
								X:       t * (dst.box.X - src.box.X),
								Y:       t * (dst.box.Y - src.box.Y),
								Scale:   sc,
								OriginX: style.Frac(0),
								OriginY: style.Frac(0),
							}))
						}
						src.build().Style(attrs...)
					})
				}
			})
		})
	})
}

// flyBadges draws the badges of the cover the page flew from, its quality
// hint and its mark, each at its corner of the flying cover and as large as
// it was, fading out as the cover leaves it and, going out, in with the
// screen under it, whose own badges take over where these are when the
// flight ends; o is the copies' layer.
func (a *App) flyBadges(o ui.Rect, t float32) {
	f := &a.fly
	from := f.src[partCover].box
	if !f.src[partCover].ok || f.cover.W <= 0 || from.W <= 0 {
		return
	}
	at := ui.Rect{X: lerp(from.X, f.cover.X, t), Y: lerp(from.Y, f.cover.Y, t), W: lerp(from.W, f.cover.W, t), H: lerp(from.H, f.cover.H, t)}
	for _, part := range []flightPart{partHint, partMark} {
		src := f.src[part]
		if !src.ok || src.build == nil {
			continue
		}
		x := at.X + src.box.X - from.X
		if src.box.X+src.box.W/2 > from.X+from.W/2 {
			x = at.X + at.W - (from.X + from.W - src.box.X)
		}
		y := at.Y + at.H - (from.Y + from.H - src.box.Y)
		op := 1 - unit(t/0.35)
		switch {
		case f.growing():
			op = 1 - smoothstep(0, 0.3, t)
		case f.out:
			op = f.underShown()
		}
		f.fade(ui.Box().Key(part+flightParts).Style(style.Position(style.Absolute), style.Left(x-o.X), style.Top(y-o.Y)), op).
			Children(func() { src.build() })
	}
}

// artistFlightWidth returns the unscaled layout width of the morphing
// single-line artist copy at progress t and scale s so its visual width glides
// smoothly between src.box.W and dst.box.W without colliding with sibling tags
// or introducing a spurious ellipsis on an untruncated artist.
func artistFlightWidth(src flightSrc, dst flightText, t, s float32) float32 {
	if src.size <= 0 || s <= 0 {
		return src.box.W
	}
	fullSrc := ui.ShapeText(src.text, style.FontSize(src.size), 0).Width
	fullDst := ui.ShapeText(src.text, style.FontSize(dst.size), 0).Width
	srcTrunc := fullSrc > src.box.W+0.5
	dstTrunc := fullDst > dst.box.W+0.5
	if !srcTrunc && !dstTrunc {
		return max(src.box.W, fullSrc+1)
	}
	endVis := dst.box.W
	if !dstTrunc {
		endVis = max(endVis, (fullSrc+1)*(dst.size/src.size))
	}
	return lerp(src.box.W, endVis, t) / s
}

// sameText reports whether a text of the page and its match say the same,
// or one begins with the other, as a title with its " - Single" does.
func sameText(a, b string) bool {
	return a != "" && b != "" && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}
