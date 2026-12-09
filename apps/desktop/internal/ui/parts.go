package ui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

// isCJK reports whether the active UI language is CJK (Chinese, Japanese, or Korean).
func isCJK() bool {
	return locales.IsCJK(locales.Current())
}

// label is the design's small caps label: 11 px, uppercase, spaced out in
// Latin locales; CJK locales keep natural casing and tighter tracking.
func label(k *Ink, s string) ui.Element {
	if isCJK() {
		return ui.Text(s).Style(style.FontSize(11), style.FontWeight(600), style.LetterSpacing(0.2), style.TextColor(k.Faint), style.SingleLine(true))
	}
	return ui.Text(strings.ToUpper(s)).Style(style.FontSize(11), style.FontWeight(600), style.LetterSpacing(0.77), style.TextColor(k.Faint), style.SingleLine(true))
}

func labelFn(k *Ink, text func() string) ui.Element {
	if isCJK() {
		return ui.Text(text).Style(style.FontSize(11), style.FontWeight(600), style.LetterSpacing(0.2), style.TextColor(k.Faint), style.SingleLine(true))
	}
	return ui.Text(func() string { return strings.ToUpper(text()) }).Style(style.FontSize(11), style.FontWeight(600), style.LetterSpacing(0.77), style.TextColor(k.Faint), style.SingleLine(true))
}

// mono sets an audio fact or a count in the monospace face with digits of
// one width.
func mono(s string, size float32) ui.Element {
	return ui.Text(s).Style(style.Font(MonoFont), style.FontSize(size), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true))
}

// metaText sets short metadata or status prose with tabular digits: monospace
// in Latin locales, and the system UI face in CJK locales so glyphs render
// natively without falling back out of JetBrains Mono.
func metaText(s string, size float32) ui.Element {
	if isCJK() {
		return ui.Text(s).Style(style.FontSize(size), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true))
	}
	return mono(s, size)
}

// display is a big title in the system font's heaviest weight, tracked tight
// in Latin locales and neutral in CJK locales so glyphs do not crowd.
func display(s string, size float32) ui.Element {
	if isCJK() {
		return ui.Text(s).Style(style.FontSize(size), style.FontWeight(700), style.LineHeight(1.12))
	}
	return ui.Text(s).Style(style.FontSize(size), style.FontWeight(800), style.LetterSpacing(-0.02*size), style.LineHeight(1.05))
}

// displaySpan is s set as display sets it, to measure.
func displaySpan(s string, size float32) ui.Span {
	if locales.IsCJK(locales.Current()) {
		return ui.Span{Text: s, Style: style.Of(style.FontSize(size), style.FontWeight(700))}
	}
	return ui.Span{Text: s, Style: style.Of(style.FontSize(size), style.FontWeight(800), style.LetterSpacing(-0.02*size))}
}

// bigValue is a big number with its small unit after it, on one baseline.
func bigValue(k *Ink, value, unit string, size float32) ui.Element {
	return ui.Row().Style(style.Align(style.Baseline), style.Gap(3)).Children(func() {
		display(value, size).Style(style.SingleLine(true))
		if unit != "" {
			ui.Text(unit).Style(style.FontSize(size*0.44), style.FontWeight(600), style.TextColor(k.Muted), style.SingleLine(true))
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
func pill(k *Ink, kind pillKind, ic *ui.SVG, text string) ui.Element {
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
	return ui.Row().Style(style.Height(20), style.Padding(0, 8, 0, 8), style.Gap(5), style.Radius(radiusInner), style.Background(bg), style.Align(style.Center)).Children(func() {
		if ic != nil {
			ui.Icon(ic).Style(style.FontSize(11), style.TextColor(fg))
		}
		ui.Text(text).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
	})
}

// tag is the small outlined label of an audio fact; hi gives Hi-Res its
// gold.
func tag(k *Ink, s string, hi bool, fg style.Color) ui.Element {
	gold := float32(0)
	if hi {
		gold = 1
	}
	el, ink := tagBox(k, gold, fg)
	el.Children(func() { tagText(s, ink) })
	return el
}

// tagFn is tag whose non-gilt outline and ink track a reactive color fg.
func tagFn(k *Ink, s string, hi bool, fg func() style.Color) ui.Element {
	if hi {
		return tag(k, s, true, style.Color{})
	}
	col := func() style.Color {
		c := fg()
		if c.A == 0 {
			return k.Muted
		}
		return c
	}
	el := ui.Row().Style(
		style.Height(18), style.Padding(0, 6, 0, 6), style.Radius(radiusInner),
		style.Align(style.Center), style.NoShrink(true),
		style.BorderWidth(1),
		style.BorderColor(func() style.Color { return col().Alpha(0.3) }),
	)
	el.Children(func() {
		ui.Text(s).Style(tagTextStyle(), style.SingleLine(true), style.TextColor(col))
	})
	return el
}

// warnTag is a compact amber warning pill matching tag's height for source
// integrity notices such as Apple Music ALAC escape-frame damage.
func warnTag(k *Ink, s string) ui.Element {
	el := ui.Row().Style(style.Height(18), style.Padding(0, 6, 0, 6), style.Radius(radiusInner), style.Align(style.Center), style.NoShrink(true), style.Background(k.Warn.Alpha(0.18)), style.BorderWidth(1), style.BorderColor(k.Warn.Alpha(0.55)))
	el.Children(func() {
		tagText(s, k.Warn)
	})
	return el
}

// tagBox is a tag's box, outlined in fg (Muted for none), gilt as gold
// says, from 0 to 1, as the album page's flight turns one tag into
// another; ink is the color its text takes.
func tagBox(k *Ink, gold float32, fg style.Color) (el ui.Element, ink style.Color) {
	attrs := []style.Attr{style.Height(18), style.Padding(0, 6, 0, 6), style.Radius(radiusInner), style.Align(style.Center), style.NoShrink(true)}
	if fg.A == 0 {
		fg = k.Muted
	}
	if gold > 0 {
		attrs = append(attrs, ui.GradientFill(ui.LinearGradient{Stops: []ui.GradientStop{{Color: style.Hex("#c9b27a").Alpha(gold), At: 0}, {Color: style.Hex("#e9d7a6").Alpha(gold), At: 1}}, Angle: 90}))
	}
	if gold < 1 {
		attrs = append(attrs, style.BorderWidth(1), style.BorderColor(fg.Alpha(0.3*(1-gold))))
	}
	el = ui.Row().Style(attrs...)
	if gold >= 1 {
		return el, style.Hex("#2a2210")
	}
	return el, fg
}

// tagTextStyle returns the typography attributes shared by tagText, tagFn,
// tagMorph, and tag width measurement, including OpenType tabular numerals
// ("tnum") so proportional system UI fonts (e.g. SF Pro on macOS, Adwaita Sans
// on Linux) render and measure identical digit advances.
func tagTextStyle() style.Attr {
	if !isCJK() {
		return style.Of(style.Font(MonoFont), style.FontSize(10), style.FontWeight(600), style.FontFeatures("tnum"))
	}
	return style.Of(style.FontSize(10), style.FontWeight(600), style.FontFeatures("tnum"))
}

// tagText is what a tag says, in ink.
func tagText(s string, ink style.Color) ui.Element {
	return ui.Text(s).Style(tagTextStyle(), style.SingleLine(true), style.TextColor(ink))
}

// tagSpan is s set as tagText sets it, to measure.
func tagSpan(s string) ui.Span {
	return ui.Span{Text: s, Style: tagTextStyle()}
}

// tagTextWidth measures s with the exact typography of tagText. Passing
// tagTextStyle as ShapeRichText's base style (with an unstyled span) preserves
// both KeepSpaces and FontFeatures("tnum"), which ui.Span.Style alone drops.
func tagTextWidth(s string) float32 {
	if s == "" {
		return 0
	}
	return ui.ShapeRichText([]ui.Span{{Text: s}}, tagTextStyle(), 0).Width
}

// chip is the Mole card's small tag at the right of a heading.
func chip(k *Ink, s string, fg style.Color) ui.Element {
	if fg.A == 0 {
		fg = k.Muted
	}
	return ui.Row().Style(style.Padding(2, 7, 2, 7), style.Radius(radiusInner), style.Background(k.Track)).Children(func() {
		metaText(s, 11).Style(style.FontWeight(600), style.TextColor(fg), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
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

// button is the design's button; attach an action with .OnClick.
func button(k *Ink, kind buttonKind, text string, ic *ui.SVG) ui.Element {
	return buttonOff(k, kind, text, ic, false)
}

// buttonOff is button, disabled when off.
func buttonOff(k *Ink, kind buttonKind, text string, ic *ui.SVG, off bool) ui.Element {
	return buttonRoom(k, kind, text, text, ic, off)
}

// buttonRoom is buttonOff for a button whose words change, "Log in" and
// "Logging in…": it keeps the room of room, the widest of them, so the
// words changing moves neither the button's edges nor what sits beside it.
func buttonRoom(k *Ink, kind buttonKind, text, room string, ic *ui.SVG, off bool) ui.Element {
	c := ui.Current()
	attrs := []style.Attr{
		style.Height(30), style.Padding(0, 12, 0, 12), style.Gap(6),
		style.Radius(radiusControl), style.Align(style.Center), style.Justify(style.Center),
		style.Cursor(style.CursorPointer),
	}
	fg := k.Fg
	switch kind {
	case buttonPrimary:
		attrs = append(attrs, style.Background(k.Accent), style.Hover(style.Opacity(0.92)))
		fg = k.AccentInk
	case buttonGhost:
		fg = k.Muted
		attrs = append(attrs,
			style.TextColor(k.Muted),
			style.Hover(style.Background(k.Track), style.TextColor(k.Fg)),
			style.Pressed(style.Background(k.TrackPressed), style.TextColor(k.Fg)),
		)
	case buttonPill:
		attrs = append(attrs, style.Height(44), style.Padding(0, 34), style.Radius(radiusFull), style.Background(k.Pill), style.Hover(style.Opacity(0.92)))
		fg = k.PillInk
	case buttonOnArt:
		attrs = append(attrs, style.Background(style.RGBA(255, 255, 255, 0.08)), style.BorderWidth(1), style.BorderColor(style.RGBA(247, 235, 246, 0.16)), style.Hover(style.Opacity(0.92)))
	default:
		attrs = append(attrs, style.Background(k.Raise), style.BorderWidth(1), style.BorderColor(k.Line2), style.Hover(style.Opacity(0.92)))
	}
	b := ui.ButtonBase().Disabled(off).Style(attrs...)
	var ghostHot *ui.Signal[bool]
	if kind == buttonGhost {
		ghostHot = ui.NewSignal(false)
		b.OnHover(func(in bool) { ghostHot.Set(in) })
	}
	b.Children(func() {
		if ic != nil {
			if ghostHot != nil {
				ui.Icon(ic).Style(style.FontSize(14), style.TextColor(func() style.Color {
					if ghostHot.Get() {
						return k.Fg
					}
					return k.Muted
				}))
			} else {
				ui.Icon(ic).Style(style.FontSize(14), style.TextColor(fg))
			}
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
			colAttr := style.TextColor(fg)
			if ghostHot != nil {
				colAttr = style.TextColor(func() style.Color {
					if ghostHot.Get() {
						return k.Fg
					}
					return k.Muted
				})
			}
			if room == "" || room == text {
				ui.Text(text).Style(style.FontSize(size), style.FontWeight(style.Weight(w)), colAttr, style.SingleLine(true))
				return
			}
			fontStyle := style.Of(style.FontSize(size), style.FontWeight(style.Weight(w)))
			minW := max(
				c.ShapeText(text, fontStyle, 0).Width,
				c.ShapeText(room, fontStyle, 0).Width,
			)
			ui.Text(text).Style(style.FontSize(size), style.FontWeight(style.Weight(w)), colAttr, style.SingleLine(true), style.TextAlign(style.Center), style.MinWidth(minW))
		}
	})
	return b
}

// segmented is the design's segmented control, every switch between
// options in the app: a capsule track whose chosen segment is filled, as
// the search's tabs. colors may tint a segment's label, as Failed in red.
func segmented(k *Ink, key string, selected *ui.Signal[int], labels []string, colors map[int]style.Color) (track, active ui.Element) {
	return segmentedRoom(k, key, selected, labels, labels, colors)
}

// segmentedRoom is segmented for labels that carry a number: each segment
// keeps the room of its room label, the widest the label gets, in tabular
// digits, so a count changing moves neither the other segments nor the
// track's edge.
func segmentedRoom(k *Ink, key string, selected *ui.Signal[int], labels, room []string, colors map[int]style.Color) (track, active ui.Element) {
	return segmentedTips(k, key, selected, labels, room, colors, nil)
}

// segmentSlide is how the fill goes from the segment left to the one
// chosen, and the labels' colors with it.
var segmentSlide = ui.Animation{Spring: ui.SpringOptions{Duration: 300 * time.Millisecond, Bounce: 0.05}}

// segmentedTips is segmentedRoom with a tooltip on each segment that has
// one in tips. The fill is painted on the track, under the labels, and
// slides to the chosen segment's box; a segment not laid out yet fills itself.
// It returns the track and the currently selected segment.
func segmentedTips(k *Ink, key string, selected *ui.Signal[int], labels, room []string, colors map[int]style.Color, tips []string) (track, active ui.Element) {
	labelFns := make([]func() string, len(labels))
	roomFns := make([]func() string, len(labels))
	for i, l := range labels {
		s := l
		labelFns[i] = func() string { return s }
		if i < len(room) && room[i] != l && room[i] != "" {
			r := room[i]
			roomFns[i] = func() string { return r }
		}
	}
	var colorFn func(int) style.Color
	if len(colors) > 0 {
		colorFn = func(i int) style.Color { return colors[i] }
	}
	return segmentedTipsFn(k, key, selected, labelFns, roomFns, colorFn, tips)
}

// segmentedRoomFn is segmentedRoom whose segment labels, room sizers, and tint
// colors update reactively in place without remounting the track or
// interrupting its pill slide animation.
func segmentedRoomFn(k *Ink, key string, selected *ui.Signal[int], labels, room []func() string, colors func(int) style.Color) (track, active ui.Element) {
	return segmentedTipsFn(k, key, selected, labels, room, colors, nil)
}

func segmentedTipsFn(k *Ink, key string, selected *ui.Signal[int], labels, room []func() string, colors func(int) style.Color, tips []string) (track, active ui.Element) {
	parts := ui.SegmentedBase(selected)
	track = parts.Group.Key(key).Style(
		style.Height(groupRow), style.Padding(3), style.Gap(4),
		style.Radius(radiusFull), style.Background(k.Wash), style.Align(style.Center),
	)
	segs := make([]ui.Element, len(labels))
	var pillX, pillW *ui.Animated
	var pillY, pillH float32
	pillReady := ui.NewSignal(false)
	xAnim := ui.NewAnimated(0, segmentSlide)
	wAnim := ui.NewAnimated(0, segmentSlide)
	pillX, pillW = xAnim, wAnim

	track.Children(func() {
		for i, lFn := range labels {
			idx := i
			labelFn := lFn
			seg := parts.Segment().Style(
				style.Height(groupRow-6), style.Padding(0, 12), style.Radius(radiusFull),
				style.Align(style.Center), style.Cursor(style.CursorPointer),
				style.Dynamic(func() style.Attr {
					if selected.Get() == idx {
						if !pillReady.Get() {
							return style.Background(k.Pill)
						}
						return style.Attr{}
					}
					return style.Hover(style.Background(k.Track))
				}),
			)
			segs[idx] = seg
			if idx < len(tips) && tips[idx] != "" {
				seg.Tooltip(tips[idx])
			}
			if idx == selected.Peek() {
				active = seg
			}
			ink := ui.AnimateColorTo(func() style.Color {
				if selected.Get() == idx {
					return k.PillInk
				}
				if colors != nil {
					if col := colors(idx); col.A > 0 {
						return col
					}
				}
				return k.Muted
			}, segmentSlide)
			// Each segment keeps the width of its widest label.
			seg.Children(func() {
				if idx >= len(room) || room[idx] == nil {
					ui.Text(labelFn).Style(style.FontSize(13.5), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(ink.Get), style.SingleLine(true))
					return
				}
				roomFn := room[idx]
				ui.Box().Children(func() {
					ui.Text(roomFn).Style(style.FontSize(13.5), style.FontWeight(600), style.FontFeatures("tnum"), style.SingleLine(true), style.Invisible(true))
					ui.Text(labelFn).Style(style.FontSize(13.5), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(ink.Get), style.SingleLine(true), style.TextAlign(style.Center), style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0))
				})
			})
		}
	})

	trackSize := track.Size()
	ui.Watch(func() [2]float32 {
		sel := selected.Get()
		_ = trackSize.Get()
		if sel < 0 || sel >= len(segs) {
			return [2]float32{}
		}
		at := track.LayoutBounds()
		chosen := segs[sel].LayoutBounds()
		if chosen.W <= 0 || at.W <= 0 {
			return [2]float32{}
		}
		pillY, pillH = chosen.Y-at.Y, chosen.H
		return [2]float32{chosen.X - at.X, chosen.W}
	}, func(v, _ [2]float32) {
		if v[1] <= 0 {
			return
		}
		if !pillReady.Peek() {
			pillReady.Set(true)
			pillX.Jump(v[0])
			pillW.Jump(v[1])
		} else {
			pillX.Set(v[0])
			pillW.Set(v[1])
		}
	})

	ui.Effect(func() {
		_ = pillX.Get()
		_ = pillW.Get()
		_ = selected.Get()
		track.Repaint()
	})

	track.Draw(func(p *ui.Painter, r ui.Rect) {
		if !pillReady.Peek() {
			sel := selected.Peek()
			if sel >= 0 && sel < len(segs) {
				at := track.LayoutBounds()
				chosen := segs[sel].LayoutBounds()
				if chosen.W > 0 && at.W > 0 {
					pillY, pillH = chosen.Y-at.Y, chosen.H
					p.Fill(ui.Rect{X: r.X + chosen.X - at.X, Y: r.Y + pillY, W: chosen.W, H: pillH}, k.Pill, radiusFull)
				}
			}
			return
		}
		p.Fill(ui.Rect{X: r.X + pillX.Peek(), Y: r.Y + pillY, W: pillW.Peek(), H: pillH}, k.Pill, radiusFull)
	})
	return track, active
}

func pick[T any](cond bool, t, f T) T {
	if cond {
		return t
	}
	return f
}

// paintHoverBg styles an element's resting, hover, and pressed fills using
// MyGo 1.0 state attributes.
func paintHoverBg(el ui.Element, rest, hover, down style.Color, radius float32) {
	attrs := []style.Attr{style.Radius(radius)}
	if rest.A > 0 {
		attrs = append(attrs, style.Background(rest))
	}
	if hover.A > 0 && hover != rest {
		attrs = append(attrs, style.Hover(style.Background(hover)))
	}
	if down.A > 0 {
		attrs = append(attrs, style.Pressed(style.Background(down)))
	}
	el.Style(attrs...)
}

// paintRowHover paints a list row's translucent hover highlight in the paint
// pass, inset past its bottom divider and optional left accent stripe.
func paintRowHover(row ui.Element, col style.Color, leftInset float32) {
	hovered := false
	row.OnHover(func(in bool) {
		if hovered != in {
			hovered = in
			row.Repaint()
		}
	})
	row.Draw(func(p *ui.Painter, r ui.Rect) {
		if hovered {
			p.Fill(ui.Rect{X: r.X + leftInset, Y: r.Y, W: max(0, r.W-leftInset), H: max(0, r.H-1)}, col, 0)
		}
	})
}

// paintRowHoverFn is paintRowHover whose left inset tracks reactive state.
func paintRowHoverFn(row ui.Element, col style.Color, leftInset func() float32) {
	hovered := false
	inset := ui.Untrack(leftInset)
	ui.Effect(func() {
		next := leftInset()
		if next != inset {
			inset = next
			if hovered {
				row.Repaint()
			}
		}
	})
	row.OnHover(func(in bool) {
		if hovered != in {
			hovered = in
			row.Repaint()
		}
	})
	row.Draw(func(p *ui.Painter, r ui.Rect) {
		if hovered {
			p.Fill(ui.Rect{X: r.X + inset, Y: r.Y, W: max(0, r.W-inset), H: max(0, r.H-1)}, col, 0)
		}
	})
}

// toggle is a switch in the design's look.
func toggle(k *Ink, key string, on *ui.Signal[bool], name string) ui.Element {
	trackCol := ui.AnimateColorTo(func() style.Color {
		if on.Get() {
			return k.Accent
		}
		return k.Track
	}, ui.Snappy)
	knobX := ui.AnimateTo(func() float32 {
		return pick[float32](on.Get(), 16, 2)
	}, ui.Snappy)
	sw := ui.SwitchBase(on).Key(key).Label(name).Style(
		style.Width(34), style.Height(20), style.Radius(radiusFull),
		style.Background(trackCol.Get), style.Cursor(style.CursorPointer),
	)
	sw.Children(func() {
		ui.Box().Style(
			style.Width(16), style.Height(16),
			style.Radius(radiusFull), style.Background(style.RGB(255, 255, 255)),
			style.Position(style.Absolute), style.Top(2),
			style.Left(func() style.Length { return style.Px(knobX.Get()) }),
		)
	})
	return sw
}

// card is the Mole card: large radius, no border.
func card(k *Ink) ui.Element {
	return ui.Column().Style(style.Padding(padCard), style.Gap(10), style.Radius(radiusCard), style.Background(k.Raise))
}

// artButton is a solid button in an album's colors, as the hero's Details.
func artButton(text string, bg, fg style.Color) ui.Element {
	b := ui.ButtonBase().Style(
		style.Height(30), style.Padding(0, 12, 0, 12), style.Radius(radiusControl),
		style.Align(style.Center), style.Justify(style.Center),
		style.Background(bg), style.Hover(style.Opacity(0.92)), style.Cursor(style.CursorPointer),
	)
	b.Children(func() {
		ui.Text(text).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(fg), style.SingleLine(true))
	})
	return b
}

func artButtonFn(text string, bg, fg func() style.Color) ui.Element {
	b := ui.ButtonBase().Style(
		style.Height(30), style.Padding(0, 12, 0, 12), style.Radius(radiusControl),
		style.Align(style.Center), style.Justify(style.Center),
		style.Background(bg), style.Hover(style.Opacity(0.92)), style.Cursor(style.CursorPointer),
	)
	b.Children(func() {
		ui.Text(text).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(fg), style.SingleLine(true))
	})
	return b
}

// styleSelectItem styles a SelectBase popup option so focus (Accent +
// AccentInk) always wins over the checked fill (Raise + Fg); MyGo applies
// style.Checked after style.Focused, which would otherwise paint Raise behind
// AccentInk text when the currently selected option is focused.
func styleSelectItem(k *Ink, item ui.Element, label string, checked func() bool) {
	item.Style(
		style.Height(28), style.Padding(0, 10, 0, 10),
		style.Radius(radiusControl), style.Align(style.Center),
		style.Cursor(style.CursorPointer),
		style.Background(func() style.Color {
			if item.Focused() {
				return k.Accent
			}
			if checked() {
				return k.Raise
			}
			return style.Color{}
		}),
	)
	item.Children(func() {
		ui.Text(label).Style(
			style.FontSize(12.5),
			style.TextColor(func() style.Color {
				if item.Focused() {
					return k.AccentInk
				}
				return k.Fg
			}),
			style.SingleLine(true),
		)
	})
}
