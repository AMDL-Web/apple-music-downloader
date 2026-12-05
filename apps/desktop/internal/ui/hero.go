package ui

import (
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

// heroLayout is the head of the album screen: the cover's side, the
// title's size on one line and on two (title2), the room above and
// between, and the width of the column beside the cover.
type heroLayout struct {
	cover, title, title2, top, gap float32
	width                          float32
	compact                        bool
}

// pageHero is the head's layout on a page width wide: compact, keeping
// room for the tracks under a smaller head, exactly when the queue's hero
// is (App.heroCompact), so a title flying from the one to the other keeps
// its scale. The cover is as tall as the column beside it with a title of
// two lines, so that its top and bottom are the column's whatever the
// title.
func pageHero(page float32, compact bool) heroLayout {
	l := heroLayout{cover: pageCover, title: 52, title2: 36, top: 26, gap: 32}
	if compact {
		l = heroLayout{cover: 216, title: 34, title2: 26, top: 12, gap: 24, compact: true}
	}
	l.width = page - 2*heroPad - l.cover - l.gap
	return l
}

// heroPad is the room left and right of the head, and heroBottom under
// it; pageCover is the head's cover at its largest.
const heroPad, heroBottom, pageCover = 32, 22, 248

// height is the head's: its column never runs taller than the cover
// (titleSize).
func (l heroLayout) height() float32 { return l.top + l.cover + heroBottom }

// heroArtist is the size of the head's artists.
const heroArtist = 17

// titleFor is the title's size on one line: smaller as a title runs
// longer.
func (l heroLayout) titleFor(title string) float32 {
	switch n := utf8.RuneCountInString(title); {
	case n > 48:
		return l.title * 0.7
	case n > 26:
		return l.title * 0.84
	}
	return l.title
}

// titleSize is the title's size: titleFor's while the title fits one line
// beside the cover, else title2's, at which two lines fit the column.
// Only the title changes as a window's width takes it from one line to
// two; the cover and the figures stay.
func (l heroLayout) titleSize(c *ui.Context, title string) float32 {
	s := l.titleFor(title)
	if w, _ := c.MeasureText(0, displaySpan(title, s)); w <= l.width {
		return s
	}
	return min(s, l.title2)
}

// heroSpec is what one page puts in the head: the cover drawn at the
// layout's side, the label over the title, the title, the artists, the
// tags after them, the quality's first, gilt when hi, and the rest from
// tags, and what the page says under them (band). Its buttons are in the
// title bar (pageActions).
type heroSpec struct {
	cover         func(size float32) ui.Element
	kicker, title string
	artist        string
	onArtist      func()
	quality       string
	hi            bool
	tags, band    func()
	colors        heroColors
}

// collectionHero is the head of the album screen: the cover, then the
// label, title and artists at the cover's top and the page's band at its
// bottom, the column as tall as the cover whatever the title
// (heroLayout.titleSize). The cover flies in from what the page opened
// from (flyPage, as the cover places itself), the label swaps with its
// match (flyLabel), the title and artists morph (flyText), and the quality
// tag as one box (flyTags); the band rises in.
func (a *App) collectionHero(c *ui.Context, k *Tokens, l heroLayout, h heroSpec) {
	hc := h.colors
	ui.Row(c).Padding(l.top, heroPad, heroBottom, heroPad).Gap(l.gap).AlignItems(ui.Start).Children(func() {
		h.cover(l.cover)
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).MinHeight(l.cover).Gap(12).Justify(ui.SpaceBetween).Children(func() {
			ui.Column(c).Gap(12).MinWidth(0).Children(func() {
				kickerEl := label(c.Key("kicker:"+h.kicker), k, h.kicker).TextColor(hc.label)
				a.restFadeTransition(kickerEl)
				a.flyLabel(kickerEl, h.kicker, hc.label)
				size := l.titleSize(c, h.title)
				titleEl := display(c.Key("title:"+h.title), titleBreak(c, h.title, size, l.width), size).TextColor(hc.title).MaxLines(2).Ellipsis("…")
				a.restFadeTransition(titleEl)
				a.flyText(c, titleEl, partTitle, displaySpan(h.title, size), hc.title, l.width)
				ui.Row(c).Gap(10).AlignItems(ui.Center).Wrap().MinWidth(0).Children(func() {
					if h.artist != "" {
						ink := hc.title.Mix(hc.meta, 0.4)
						if h.onArtist != nil {
							btn := ui.ButtonBase(c.Key("artist-btn")).Radius(radiusInner).Label(locales.TileOpenItem(h.artist)).Tooltip(locales.TileOpenItem(h.artist)).Cursor(ui.CursorPointer).Shrink(1).MinWidth(0)
							if l.width > 0 {
								btn.MaxWidth(l.width)
							}
							if btn.Hovered() {
								ink = hc.title
							}
							if btn.Clicked() {
								h.onArtist()
							}
							btn.Children(func() {
								artistEl := ui.Text(c.Key("artist:"+h.artist), h.artist).FontSize(heroArtist).TextColor(ink).SingleLine().Ellipsis("…").Shrink(1).MinWidth(0)
								a.restFadeTransition(artistEl)
								a.flyText(c, artistEl, partArtist, ui.Span{Text: h.artist, Size: heroArtist}, ink, l.width)
							})
						} else {
							artistEl := ui.Text(c.Key("artist:"+h.artist), h.artist).FontSize(heroArtist).TextColor(ink).SingleLine().Ellipsis("…").Shrink(1).MinWidth(0)
							if l.width > 0 {
								artistEl.MaxWidth(l.width)
							}
							a.restFadeTransition(artistEl)
							a.flyText(c, artistEl, partArtist, ui.Span{Text: h.artist, Size: heroArtist}, ink, l.width)
						}
					}
					if h.quality != "" || h.tags != nil {
						var quality ui.Element
						row := ui.Row(c.Key("tags")).Gap(10).AlignItems(ui.Center)
						a.restFadeTransition(row)
						row.Children(func() {
							if h.quality != "" {
								quality = a.qualityTag(c, k, h.quality, h.hi, hc.meta)
							}
							if h.tags != nil {
								rest := ui.Row(c.Key("tags-rest")).Gap(10).AlignItems(ui.Center).Children(h.tags)
								if a.tagFlies() {
									a.flyFade(rest)
								} else {
									a.restFadeTransition(rest)
								}
							}
						})
						a.flyTags(row, quality, h.quality, h.hi, hc.meta)
					}
				})
			})
			if h.band != nil {
				// At rest the band glides to its place when the bar under
				// the figures opens or closes, which moves it up or down.
				band := ui.Column(c).Gap(12)
				if a.PageMotion && !a.fly.moving {
					band.Transition(ui.ElementTransition{Animation: &barIn, Position: true})
				}
				a.flyBand(band.Children(h.band))
			}
		})
	})
}

// qualityTag is the head's quality tag, keyed by what it says: when that
// changes on an open page, as the album's own hint gives way to its stream's
// spec once the run knows it (specKnown) or arrives on SearchReady, the old
// tag goes and the new one comes as a switch's content does (switchOut,
// switchIn), not at once. While the tag itself flies from a match under the
// page, flyTags owns it.
func (a *App) qualityTag(c *ui.Context, k *Tokens, q string, hi bool, fg ui.Color) ui.Element {
	el := tag(c.Key("quality:"+q), k, q, hi, fg)
	if a.PageMotion {
		if !a.pageCanSwapFade() || a.tagFlies() {
			el.Transition(ui.ElementTransition{Duration: -1, Colors: true})
		} else {
			el.Transition(swapMotion(el, fadeOut))
		}
	}
	return el
}

// barMotion is the head's progress bar's Transition: it opens under the
// figures as a download of the page's record starts, fading in and rising
// as the room it takes opens, and closes the same way, in a switch's time.
// It opens at once, not after switchIn's wait: during a wait the room is
// already taken, and the figures above it would jump up.
func (a *App) barMotion(el ui.Element) ui.ElementTransition {
	if fresh(el) {
		return ui.ElementTransition{Animation: &barIn, Enter: &barGone, Exit: &barGone}
	}
	return ui.ElementTransition{Animation: &switchOut, Exit: &barGone}
}

// barIn is how the head's bar opens: switchIn's time and ease, at once.
var barIn = ui.Animation{Duration: switchIn.Duration, Ease: switchIn.Ease}

// barGone is the head's bar where it is not: no room, risen a little, clear.
var barGone = ui.Motion{Y: 6, Collapse: true}

// swapMotion is the Transition of el, a part of a page at rest that comes
// and goes as what the page holds changes, with gone where it is not: one
// new in this frame comes in with switchIn, once what it replaces has gone
// with switchOut.
func swapMotion(el ui.Element, gone ui.Motion) ui.ElementTransition {
	if fresh(el) {
		return ui.ElementTransition{Animation: &switchIn, Enter: &gone, Exit: &gone}
	}
	return ui.ElementTransition{Animation: &switchOut, Exit: &gone}
}

// fadeSwapMotion fades el in and out in place without animating layout
// position or size, matching swapMotion's out-then-in timing.
func fadeSwapMotion(el ui.Element) ui.ElementTransition {
	t := swapMotion(el, fadeOut)
	t.Colors = true
	return t
}

// pageCanSwapFade reports whether the album page is open and laid out so
// async SearchReady updates (stats, tags, tracklist) fade smoothly instead of
// snapping, while suppressing Enter/Exit on initial invisible layout frames
// (!f.ready), ReduceMotion fade-ins (f.still), and Back/exit flights so
// leaving the page never creates exit ghosts.
func (a *App) pageCanSwapFade() bool {
	if !a.PageMotion || a.Screen != ScreenAlbum {
		return false
	}
	f := &a.fly
	if f.out {
		return false
	}
	return !f.moving || (f.ready && !f.still)
}

// restFadeTransition registers a fade transition on el while the album page is
// open and laid out, and keeps it registered without Enter/Exit during initial
// layout or Back flights so pressing Back never triggers exit ghosts.
// Containers whose states both render real content (e.g. local job items ->
// enriched catalog ready) must share one c.Key(...) so the subtree updates in
// place instead of unmounting and flickering out-then-in.
func (a *App) restFadeTransition(el ui.Element) {
	if !a.PageMotion {
		return
	}
	if !a.pageCanSwapFade() {
		el.Transition(ui.ElementTransition{Duration: -1, Colors: true})
		return
	}
	el.Transition(fadeSwapMotion(el))
}
