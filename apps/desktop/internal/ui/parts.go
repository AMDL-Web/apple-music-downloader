package ui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

// isCJK reports whether the active UI language is CJK (Chinese, Japanese, or Korean).
func isCJK(c *ui.Context) bool {
	if c != nil && c.Locale() != "" {
		return locales.IsCJK(c.Locale())
	}
	return locales.IsCJK(locales.Current())
}

// label is the design's small caps label: 11 px, uppercase, spaced out in
// Latin locales; CJK locales keep natural casing and tighter tracking.
func label(c *ui.Context, k *Tokens, s string) ui.Element {
	if isCJK(c) {
		return ui.Text(c, s).FontSize(11).FontWeight(600).LetterSpacing(0.2).TextColor(k.Faint).SingleLine()
	}
	return ui.Text(c, strings.ToUpper(s)).FontSize(11).FontWeight(600).LetterSpacing(0.77).TextColor(k.Faint).SingleLine()
}

// mono sets an audio fact or a count in the monospace face with digits of
// one width.
func mono(c *ui.Context, s string, size float32) ui.Element {
	return ui.Text(c, s).Font(MonoFont).FontSize(size).FontWeight(500).FontFeatures("tnum").SingleLine()
}

// metaText sets short metadata or status prose with tabular digits: monospace
// in Latin locales, and the system UI face in CJK locales so glyphs render
// natively without falling back out of JetBrains Mono.
func metaText(c *ui.Context, s string, size float32) ui.Element {
	if isCJK(c) {
		return ui.Text(c, s).FontSize(size).FontWeight(500).FontFeatures("tnum").SingleLine()
	}
	return mono(c, s, size)
}

// display is a big title in the system font's heaviest weight, tracked tight
// in Latin locales and neutral in CJK locales so glyphs do not crowd.
func display(c *ui.Context, s string, size float32) ui.Element {
	if isCJK(c) {
		return ui.Text(c, s).FontSize(size).FontWeight(700).LineHeight(1.12)
	}
	return ui.Text(c, s).FontSize(size).FontWeight(800).LetterSpacing(-0.02 * size).LineHeight(1.05)
}

// displaySpan is s set as display sets it, to measure.
func displaySpan(s string, size float32) ui.Span {
	if locales.IsCJK(locales.Current()) {
		return ui.Span{Text: s, Size: size, Weight: 700}
	}
	return ui.Span{Text: s, Size: size, Weight: 800, LetterSpacing: -0.02 * size}
}

// bigValue is a big number with its small unit after it, on one baseline.
func bigValue(c *ui.Context, k *Tokens, value, unit string, size float32) ui.Element {
	return ui.Row(c).AlignItems(ui.Baseline).Gap(3).Children(func() {
		display(c, value, size).SingleLine()
		if unit != "" {
			ui.Text(c, unit).FontSize(size * 0.44).FontWeight(600).TextColor(k.Muted).SingleLine()
		}
	})
}

// pillKind colors a status pill.
type pillKind int

const (
	pillRun pillKind = iota
	pillOK
	pillBad
	pillWait
	pillWarn
)

// pill is a status: icon, word and color together, never color alone. Its
// corners are a tag's (radiusInner), as every label's in the app.
func pill(c *ui.Context, k *Tokens, kind pillKind, ic *ui.SVG, text string) ui.Element {
	bg, fg := k.AccentSoft, k.Accent
	switch kind {
	case pillOK:
		bg, fg = k.OKSoft, k.OK
	case pillBad:
		bg, fg = k.BadSoft, k.Bad
	case pillWait:
		bg, fg = k.Track, k.Muted
	case pillWarn:
		bg, fg = k.WarnSoft, k.Warn
	}
	return ui.Row(c).Height(20).PaddingX(8).Gap(5).Radius(radiusInner).Background(bg).AlignItems(ui.Center).Children(func() {
		if ic != nil {
			ui.Icon(c, ic).FontSize(11).TextColor(fg)
		}
		ui.Text(c, text).FontSize(11).FontWeight(600).TextColor(fg).SingleLine()
	})
}

// tag is the small outlined label of an audio fact; hi gives Hi-Res its
// gold.
func tag(c *ui.Context, k *Tokens, s string, hi bool, fg ui.Color) ui.Element {
	gold := float32(0)
	if hi {
		gold = 1
	}
	el, ink := tagBox(c, k, gold, fg)
	el.Children(func() { tagText(c, s, ink) })
	return el
}

// warnTag is a compact amber warning pill matching tag's height for source
// integrity notices such as Apple Music ALAC escape-frame damage.
func warnTag(c *ui.Context, k *Tokens, s string) ui.Element {
	el := ui.Row(c).Height(18).PaddingX(6).Gap(4).Radius(radiusInner).AlignItems(ui.Center).Shrink(0).
		Background(k.Warn.Alpha(0.18)).Border(1, k.Warn.Alpha(0.55))
	el.Children(func() {
		ui.Icon(c, icWarn).FontSize(10).TextColor(k.Warn)
		tagText(c, s, k.Warn)
	})
	return el
}

// tagBox is a tag's box, outlined in fg (Muted for none), gilt as gold
// says, from 0 to 1, as the album page's flight turns one tag into
// another; ink is the color its text takes.
func tagBox(c *ui.Context, k *Tokens, gold float32, fg ui.Color) (el ui.Element, ink ui.Color) {
	el = ui.Row(c).Height(18).PaddingX(6).Radius(radiusInner).AlignItems(ui.Center).Shrink(0)
	if fg.A == 0 {
		fg = k.Muted
	}
	if gold > 0 {
		el.LinearGradient(ui.LinearGradient{Stops: []ui.GradientStop{{Color: ui.Hex("#c9b27a").Alpha(gold), At: 0}, {Color: ui.Hex("#e9d7a6").Alpha(gold), At: 1}}, Angle: 90})
	}
	if gold < 1 {
		el.Border(1, fg.Alpha(0.3*(1-gold)))
	}
	return el, fg.Mix(ui.Hex("#2a2210"), gold)
}

// tagText is what a tag says, in ink.
func tagText(c *ui.Context, s string, ink ui.Color) ui.Element {
	return metaText(c, s, 10).FontWeight(600).TextColor(ink)
}

// tagSpan is s set as tagText sets it, to measure.
func tagSpan(c *ui.Context, s string) ui.Span {
	span := ui.Span{Text: s, Size: 10, Weight: 600, Features: "tnum"}
	if !isCJK(c) {
		span.Font = MonoFont
	}
	return span
}

// chip is the Mole card's small tag at the right of a heading.
func chip(c *ui.Context, k *Tokens, s string, fg ui.Color) ui.Element {
	if fg.A == 0 {
		fg = k.Muted
	}
	return ui.Row(c).PaddingX(7).PaddingY(2).Radius(radiusInner).Background(k.Track).Children(func() {
		metaText(c, s, 11).FontWeight(600).TextColor(fg).SingleLine().Ellipsis("…").Shrink(1)
	})
}

// buttonKind styles a button.
type buttonKind int

const (
	buttonPlain buttonKind = iota
	buttonPrimary
	buttonGhost
	// buttonPill is Mole's big white pill, the one action of a bar.
	buttonPill
	// buttonOnArt sits on an album-colored hero: translucent white.
	buttonOnArt
)

// button is the design's button; it returns the base, whose Clicked reports
// a press.
func button(c *ui.Context, k *Tokens, kind buttonKind, text string, ic *ui.SVG) ui.Element {
	return buttonOff(c, k, kind, text, ic, false)
}

// buttonOff is button, disabled when off. A button disabled after it is
// built still reports the hover and press it styles itself by, so a button
// that can be disabled is built with this.
func buttonOff(c *ui.Context, k *Tokens, kind buttonKind, text string, ic *ui.SVG, off bool) ui.Element {
	return buttonRoom(c, k, kind, text, text, ic, off)
}

// buttonRoom is buttonOff for a button whose words change, "Log in" and
// "Logging in…": it keeps the room of room, the widest of them, so the
// words changing moves neither the button's edges nor what sits beside it.
func buttonRoom(c *ui.Context, k *Tokens, kind buttonKind, text, room string, ic *ui.SVG, off bool) ui.Element {
	b := ui.ButtonBase(c).Disabled(off).Height(30).PaddingX(12).Gap(6).Radius(radiusControl).AlignItems(ui.Center).Justify(ui.Center)
	fg := k.Fg
	switch kind {
	case buttonPrimary:
		b.Background(k.Accent)
		fg = k.AccentInk
	case buttonGhost:
		// No fill at rest, so the fill is the only sign of a hover or a
		// press, as the sidebar's toggle has it.
		fg = k.Muted
		switch {
		case b.Pressed():
			b.Background(k.Track.Mix(k.Fg, 0.08))
			fg = k.Fg
		case b.Hovered():
			b.Background(k.Track)
			fg = k.Fg
		}
	case buttonPill:
		b.Height(44).PaddingX(34).Radius(radiusFull).Background(k.Pill)
		fg = k.PillInk
	case buttonOnArt:
		b.Background(ui.RGBA(255, 255, 255, 0.08)).Border(1, ui.RGBA(247, 235, 246, 0.16))
	default:
		b.Background(k.Raise).Border(1, k.Line2)
	}
	if b.Hovered() && kind != buttonGhost {
		b.Opacity(0.92)
	}
	b.Cursor(ui.CursorPointer).Children(func() {
		if ic != nil {
			ui.Icon(c, ic).FontSize(14).TextColor(fg)
		}
		if text != "" {
			w := 500
			if kind == buttonPrimary || kind == buttonPill {
				w = 650
			}
			size := float32(12.5)
			if kind == buttonPill {
				size = 14
			}
			if room == text {
				ui.Text(c, text).FontSize(size).FontWeight(w).TextColor(fg).SingleLine()
				return
			}
			ui.Box(c).Children(func() {
				ui.Text(c, room).FontSize(size).FontWeight(w).SingleLine().Invisible()
				ui.Text(c, text).FontSize(size).FontWeight(w).TextColor(fg).SingleLine().TextAlign(ui.Center).
					Absolute().Top(0).Left(0).Right(0)
			})
		}
	})
	return b
}

// segmented is the design's segmented control, every switch between
// options in the app: a capsule track whose chosen segment is filled, as
// the search's tabs. colors may tint a segment's label, as Failed in red.
func segmented(c *ui.Context, k *Tokens, key string, selected *int, labels []string, colors map[int]ui.Color) (track, active ui.Element) {
	return segmentedRoom(c, k, key, selected, labels, labels, colors)
}

// segmentedRoom is segmented for labels that carry a number: each segment
// keeps the room of its room label, the widest the label gets, in tabular
// digits, so a count changing moves neither the other segments nor the
// track's edge.
func segmentedRoom(c *ui.Context, k *Tokens, key string, selected *int, labels, room []string, colors map[int]ui.Color) (track, active ui.Element) {
	return segmentedTips(c, k, key, selected, labels, room, colors, nil)
}

// segmentSlide is how the fill goes from the segment left to the one
// chosen, and the labels' colors with it.
var segmentSlide = ui.Animation{Spring: ui.SpringOptions{Duration: 300 * time.Millisecond, Bounce: 0.05}}

// segmentedTips is segmentedRoom with a tooltip on each segment that has
// one in tips. The fill is painted on the track, under the labels, and
// slides to the chosen segment's box as the last frame laid it out; a
// segment not laid out yet fills itself. It returns the track and the
// currently selected segment.
func segmentedTips(c *ui.Context, k *Tokens, key string, selected *int, labels, room []string, colors map[int]ui.Color, tips []string) (track, active ui.Element) {
	s := ui.SegmentedBase(c.Key(key), selected, len(labels))
	track = s.Track.Height(groupRow).Padding(3).Gap(4).Radius(radiusFull).Background(k.Wash).AlignItems(ui.Center)
	var chosen ui.Rect
	track.Children(func() {
		for i, l := range labels {
			seg := s.Segment(i).Height(groupRow - 6).PaddingX(12).Radius(radiusFull).AlignItems(ui.Center)
			if i < len(tips) && tips[i] != "" {
				seg.Tooltip(tips[i])
			}
			fg := k.Muted
			if col, ok := colors[i]; ok {
				fg = col
			}
			switch {
			case i == *selected:
				active = seg
				fg = k.PillInk
				if chosen = seg.LayoutBounds(); chosen.W <= 0 {
					seg.Background(k.Pill)
				}
			default:
				paintHoverBg(seg, ui.Transparent, k.Track, ui.Transparent, radiusFull)
			}
			fg = seg.AnimateColor("ink", fg, segmentSlide)
			// Each segment keeps the width of its widest label.
			seg.Cursor(ui.CursorPointer).Children(func() {
				ui.Box(c).Children(func() {
					ui.Text(c, room[i]).FontSize(13.5).FontWeight(600).FontFeatures("tnum").SingleLine().Invisible()
					ui.Text(c, l).FontSize(13.5).FontWeight(600).FontFeatures("tnum").TextColor(fg).SingleLine().TextAlign(ui.Center).
						Absolute().Top(0).Left(0).Right(0)
				})
			})
		}
	})
	if at := track.LayoutBounds(); chosen.W > 0 && at.W > 0 {
		x := track.AnimateTo("x", chosen.X-at.X, segmentSlide)
		w := track.AnimateTo("w", chosen.W, segmentSlide)
		y, h := chosen.Y-at.Y, chosen.H
		track.Draw(func(p *ui.Painter, r ui.Rect) {
			p.Fill(ui.Rect{X: r.X + x, Y: r.Y + y, W: w, H: h}, k.Pill, radiusFull)
		})
	}
	return track, active
}

func pick[T any](cond bool, t, f T) T {
	if cond {
		return t
	}
	return f
}

// paintHoverBg paints an element's resting, hover, and pressed fills inside a
// Draw callback so MyGo resolves pointer hover in its paint-only fast path
// (repaintFrame) instead of rebuilding and re-laying out the whole window.
func paintHoverBg(el ui.Element, rest, hover, down ui.Color, radius float32) {
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		col := rest
		switch {
		case down.A > 0 && el.Pressed():
			col = down
		case hover.A > 0 && hover != rest && el.Hovered():
			col = hover
		}
		if col.A > 0 {
			p.Fill(r, col, radius)
		}
	})
}

// paintRowHover paints a list row's translucent hover highlight in the paint
// pass, inset past its bottom divider and optional left accent stripe.
func paintRowHover(row ui.Element, col ui.Color, leftInset float32) {
	row.Draw(func(p *ui.Painter, r ui.Rect) {
		if row.Hovered() {
			p.Fill(ui.Rect{X: r.X + leftInset, Y: r.Y, W: max(0, r.W-leftInset), H: max(0, r.H-1)}, col, 0)
		}
	})
}

// toggle is a switch in the design's look.
func toggle(c *ui.Context, k *Tokens, key string, on *bool, name string) ui.Element {
	sw := ui.SwitchBase(c.Key(key), on).Width(34).Height(20).Radius(radiusFull).Label(name)
	// The track's color moves with the knob, on the same curve.
	track := k.Track
	if *on {
		track = k.Accent
	}
	sw.Background(sw.AnimateColor("track", track, ui.Snappy))
	x := sw.AnimateTo("knob", pick[float32](*on, 16, 2), ui.Snappy)
	sw.Cursor(ui.CursorPointer).Children(func() {
		ui.Box(c).Size(16, 16).Radius(radiusFull).Background(ui.RGB(255, 255, 255)).Absolute().Top(2).Left(x)
	})
	return sw
}

// focusRing draws the platform's focus ring, MyGo's own, around el rounded
// by radius: for a box whose focused element is a part of it, as a field's
// input, and for the result the arrow keys chose while the field keeps the
// keyboard. A text field rings whenever it has the focus, as macOS's do;
// other controls only for focus from the keyboard, as MyGo's ring does.
func focusRing(el ui.Element, radius float32) {
	el.DrawOver(func(p *ui.Painter, r ui.Rect) { p.FocusRing(r, [4]float32{radius, radius, radius, radius}) })
}

// card is the Mole card: large radius, no border.
func card(c *ui.Context, k *Tokens) ui.Element {
	return ui.Column(c).Padding(padCard).Gap(10).Radius(radiusCard).Background(k.Raise)
}

// artButton is a solid button in an album's colors, as the hero's Details.
func artButton(c *ui.Context, text string, bg, fg ui.Color) ui.Element {
	b := ui.ButtonBase(c).Height(30).PaddingX(12).Radius(radiusControl).AlignItems(ui.Center).Justify(ui.Center).Background(bg)
	if b.Hovered() {
		b.Opacity(0.92)
	}
	b.Cursor(ui.CursorPointer).Children(func() {
		ui.Text(c, text).FontSize(12.5).FontWeight(650).TextColor(fg).SingleLine()
	})
	return b
}
