package ui

import (
	"strings"
	"time"
	"unicode"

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
func label(s string) ui.Element {
	if isCJK() {
		return ui.Text(s).Style(stLabelCJK)
	}
	return ui.Text(strings.ToUpper(s)).Style(stLabelLatin)
}

func labelFn(text func() string) ui.Element {
	if isCJK() {
		return ui.Text(text).Style(stLabelCJK)
	}
	return ui.Text(func() string { return strings.ToUpper(text()) }).Style(stLabelLatin)
}

// mono sets an audio fact or a count in the monospace face with digits of
// one width.
func mono(s string, size float32) ui.Element {
	return ui.Text(s).Style(monoStyle(size))
}

// metaStyle returns the typography attributes of metaText at size.
func metaStyle(size float32) style.Attr {
	if isCJK() {
		return metaCJKStyle(size)
	}
	return monoStyle(size)
}

// metaText sets short metadata or status prose with tabular digits: monospace
// in Latin locales, and the system UI face in CJK locales so glyphs render
// natively without falling back out of JetBrains Mono.
func metaText(s string, size float32) ui.Element {
	return ui.Text(s).Style(metaStyle(size))
}

// hasCJK reports whether s contains Han, Hiragana, Katakana, or Hangul runes
// so CJK titles in Latin UI locales avoid tight negative Latin tracking.
func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			return true
		}
	}
	return false
}

// displayTextStyle returns the typography attributes of display at size for
// CJK or Latin script.
func displayTextStyle(size float32, cjk bool) style.Attr {
	if cjk {
		return style.Of(style.FontSize(size), style.FontWeight(700), style.LineHeight(1.12))
	}
	return style.Of(style.FontSize(size), style.FontWeight(800), style.LetterSpacing(-0.02*size), style.LineHeight(1.05))
}

// displayStyle returns the typography attributes of display at size.
func displayStyle(size float32) style.Attr {
	return displayTextStyle(size, isCJK())
}

// displayStyleFor returns display typography tailored to s's script so CJK
// album titles in a Latin UI locale keep clean neutral tracking and weight.
func displayStyleFor(s string, size float32) style.Attr {
	return displayTextStyle(size, isCJK() || hasCJK(s))
}

// display is a big title in the system font's heaviest weight, tracked tight
// in Latin locales and neutral for CJK locales or CJK text so glyphs do not crowd.
func display(s string, size float32) ui.Element {
	return ui.Text(s).Style(displayStyleFor(s, size))
}

// displaySpanStyle returns the span style used by displaySpan and titleWidth.
func displaySpanStyle(size float32, cjk bool) style.Attr {
	if cjk {
		return style.Of(style.FontSize(size), style.FontWeight(700))
	}
	return style.Of(style.FontSize(size), style.FontWeight(800), style.LetterSpacing(-0.02*size))
}

// displaySpan is s set as display sets it, to measure.
func displaySpan(s string, size float32) ui.Span {
	return ui.Span{Text: s, Style: displaySpanStyle(size, locales.IsCJK(locales.Current()) || hasCJK(s))}
}

// bigValue is a big number with its small unit after it, on one baseline.
func bigValue(value, unit string, size float32) ui.Element {
	return ui.Row().Style(style.Align(style.Baseline), style.Gap(3)).Children(func() {
		display(value, size).Style(style.SingleLine(true))
		if unit != "" {
			ui.Text(unit).Style(style.FontSize(size*0.44), style.FontWeight(600), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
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
func pill(kind pillKind, ic *ui.SVG, text string) ui.Element {
	bg, fg := adaptiveInk.AccentSoft, adaptiveInk.Accent
	switch kind {
	case pillOK:
		bg, fg = adaptiveInk.OKSoft, adaptiveInk.OK
	case pillBad:
		bg, fg = adaptiveInk.BadSoft, adaptiveInk.Bad
	case pillWait:
		bg, fg = adaptiveInk.Track, adaptiveInk.Muted
	case pillWarn:
		bg, fg = adaptiveInk.WarnSoft, adaptiveInk.Warn
	}
	return ui.Row().Style(stPillBase, style.Background(bg)).Children(func() {
		if ic != nil {
			ui.Icon(ic).Style(style.FontSize(11), style.TextColor(fg))
		}
		ui.Text(text).Style(stPillText, style.TextColor(fg))
	})
}

// tag is the small outlined label of an audio fact; hi gives Hi-Res its
// gold.
func tag(s string, hi bool, fg style.Color) ui.Element {
	gold := float32(0)
	if hi {
		gold = 1
	}
	el, ink := tagBox(gold, fg)
	el.Children(func() { tagText(s, ink) })
	return el
}

// tagFn is tag whose non-gilt outline and ink track a reactive color fg.
func tagFn(s string, hi bool, fg func() style.Color) ui.Element {
	if hi {
		return tag(s, true, style.Color{})
	}
	col := func() style.Color {
		c := fg()
		if c.A == 0 {
			return adaptiveInk.Muted
		}
		return c
	}
	el := ui.Row().Style(
		stTagBase,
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
func warnTag(s string) ui.Element {
	el := ui.Row().Style(stWarnTag)
	el.Children(func() {
		tagText(s, adaptiveInk.Warn)
	})
	return el
}

// The stationary tag and its moving copy share one gradient and outline.
func tagSurface(gold float32, fg style.Color) style.Attr {
	var attrs []style.Attr
	if gold > 0 {
		attrs = append(attrs, ui.GradientFill(ui.LinearGradient{
			From: style.Hex("#c9b27a").Alpha(gold), To: style.Hex("#e9d7a6").Alpha(gold), Angle: 90,
		}))
	}
	if gold < 1 {
		attrs = append(attrs, style.BorderWidth(1), style.BorderColor(fg.Alpha(0.3*(1-gold))))
	}
	return style.Of(attrs...)
}

// tagBox is a tag's box, outlined in fg (Muted for none), gilt as gold
// says, from 0 to 1, as the album page's flight turns one tag into
// another; ink is the color its text takes.
func tagBox(gold float32, fg style.Color) (el ui.Element, ink style.Color) {
	if fg.A == 0 {
		fg = adaptiveInk.Muted
	}
	el = ui.Row().Style(stTagBase, tagSurface(gold, fg))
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
		return stTagTextMono
	}
	return stTagTextCJK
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
func chip(s string, fg style.Color) ui.Element {
	if fg.A == 0 {
		fg = adaptiveInk.Muted
	}
	return ui.Row().Style(stChipBase).Children(func() {
		metaText(s, 11).Style(style.FontWeight(600), style.TextColor(fg), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
	})
}

// chipF is chip formatted reactively via ui.Textf so numeric counters update
// in place without rebuilding the chip element.
func chipF(fg style.Color, format string, args ...any) ui.Element {
	if fg.A == 0 {
		fg = adaptiveInk.Muted
	}
	return ui.Row().Style(stChipBase).Children(func() {
		ui.Textf(format, args...).Style(metaStyle(11), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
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
	// buttonOnArt sits on an album-colored hero or queue backdrop: translucent fg-tinted glass.
	buttonOnArt
)

// button is the design's button; attach an action with .OnClick.
func button(kind buttonKind, text string, ic *ui.SVG) ui.Element {
	return buttonOff(kind, text, ic, false)
}

// buttonOff is button, disabled when off.
func buttonOff(kind buttonKind, text string, ic *ui.SVG, off bool) ui.Element {
	return buttonRoom(kind, text, text, ic, off)
}

// buttonRoom is buttonOff for a button whose words change, "Log in" and
// "Logging in…": it keeps the room of room, the widest of them, so the
// words changing moves neither the button's edges nor what sits beside it.
func buttonRoom(kind buttonKind, text, room string, ic *ui.SVG, off bool) ui.Element {
	return buttonRooms(kind, text, ic, off, room)
}

// buttonRooms is buttonOff whose label keeps the width of the widest string
// among text and every candidate in rooms. Passing all states (e.g. idle and
// busy) guarantees symmetric width regardless of which state is wider in a
// given locale.
func buttonRooms(kind buttonKind, text string, ic *ui.SVG, off bool, rooms ...string) ui.Element {
	c := ui.Current()
	var btnStyle style.Attr
	fg := adaptiveInk.Fg
	switch kind {
	case buttonPrimary:
		btnStyle = stBtnPrimary
		fg = adaptiveInk.AccentInk
	case buttonGhost:
		btnStyle = stBtnGhost
		fg = adaptiveInk.Muted
	case buttonPill:
		btnStyle = stBtnPill
		fg = adaptiveInk.PillInk
	case buttonOnArt:
		btnStyle = stBtnOnArt
	default:
		btnStyle = stBtnPlain
	}
	b := ui.ButtonBase().Disabled(off).Style(btnStyle)
	if kind == buttonGhost {
		b.Group()
	}
	b.Children(func() {
		if ic != nil {
			if kind == buttonGhost {
				ui.Icon(ic).Style(style.FontSize(14), stGhostChildInk)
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
			if kind == buttonGhost {
				colAttr = stGhostChildInk
			}
			needRoom := false
			for _, r := range rooms {
				if r != "" && r != text {
					needRoom = true
					break
				}
			}
			if !needRoom {
				ui.Text(text).Style(style.FontSize(size), style.FontWeight(style.Weight(w)), colAttr, style.SingleLine(true))
				return
			}
			fontStyle := style.Of(style.FontSize(size), style.FontWeight(style.Weight(w)))
			minW := c.ShapeText(text, fontStyle, 0).Width
			for _, r := range rooms {
				if r != "" && r != text {
					minW = max(minW, c.ShapeText(r, fontStyle, 0).Width)
				}
			}
			ui.Text(text).Style(style.FontSize(size), style.FontWeight(style.Weight(w)), colAttr, style.SingleLine(true), style.TextAlign(style.Center), style.MinWidth(minW))
		}
	})
	return b
}

// segmented is the design's segmented control, every switch between
// options in the app: a capsule track whose chosen segment is filled, as
// the search's tabs. colors may tint a segment's label, as Failed in red.
func segmented(key string, selected *ui.Signal[int], labels []string, colors map[int]style.Color) (track, active ui.Element) {
	return segmentedRoom(key, selected, labels, labels, colors)
}

// segmentedRoom is segmented for labels that carry a number: each segment
// keeps the room of its room label, the widest the label gets, in tabular
// digits, so a count changing moves neither the other segments nor the
// track's edge.
func segmentedRoom(key string, selected *ui.Signal[int], labels, room []string, colors map[int]style.Color) (track, active ui.Element) {
	return segmentedTips(key, selected, labels, room, colors, nil)
}

// segmentSlide is how the fill goes from the segment left to the one
// chosen, and the labels' colors with it.
var segmentSlide = ui.Animation{Spring: ui.SpringOptions{Duration: 300 * time.Millisecond, Bounce: 0.05}}

// segmentedTips is segmentedRoom with a tooltip on each segment that has
// one in tips. The fill is painted on the track, under the labels, and
// slides to the chosen segment's box; a segment not laid out yet fills itself.
// It returns the track and the currently selected segment.
func segmentedTips(key string, selected *ui.Signal[int], labels, room []string, colors map[int]style.Color, tips []string) (track, active ui.Element) {
	return segmentedWithMotion(key, selected, labels, room, colors, tips, segmentSlide)
}

func segmentedWithMotion(key string, selected *ui.Signal[int], labels, room []string, colors map[int]style.Color, tips []string, motion ui.Animation) (track, active ui.Element) {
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
	return segmentedTipsFn(key, selected, labelFns, roomFns, colorFn, tips, motion)
}

// segmentedRoomFn is segmentedRoom whose segment labels, room sizers, and tint
// colors update reactively in place without remounting the track or
// interrupting its pill slide animation.
func segmentedRoomFn(key string, selected *ui.Signal[int], labels, room []func() string, colors func(int) style.Color) (track, active ui.Element) {
	return segmentedTipsFn(key, selected, labels, room, colors, nil, segmentSlide)
}

func segmentedTipsFn(key string, selected *ui.Signal[int], labels, room []func() string, colors func(int) style.Color, tips []string, motion ui.Animation) (track, active ui.Element) {
	c := ui.Current()
	parts := ui.SegmentedBase(selected)
	track = parts.Group.Key(key).Style(
		style.Height(groupRow), style.Padding(3), style.Gap(4),
		style.Radius(radiusFull), style.Background(adaptiveInk.Wash), style.Align(style.Center),
	)
	segs := make([]ui.Element, len(labels))
	var pillX, pillW *ui.Animated
	var pillY, pillH float32
	pillReady := ui.NewSignal(false)
	xAnim := ui.NewAnimated(0, motion)
	wAnim := ui.NewAnimated(0, motion)
	pillX, pillW = xAnim, wAnim

	selIdx := ui.NewSelector(selected)
	track.Children(func() {
		for i, lFn := range labels {
			idx := i
			labelFn := lFn
			isSel := func() bool { return selIdx.Is(idx) }
			seg := parts.Segment().Style(
				style.Height(groupRow-6), style.Padding(0, 12), style.Radius(radiusFull),
				style.Align(style.Center), style.Cursor(style.CursorPointer),
				style.When(func() bool { return isSel() && !pillReady.Get() }, style.Background(adaptiveInk.Pill)),
				style.When(func() bool { return !isSel() }, style.Hover(style.Background(adaptiveInk.Track))),
			)
			segs[idx] = seg
			if idx < len(tips) && tips[idx] != "" {
				seg.Tooltip(tips[idx])
			}
			if idx == selected.Peek() {
				active = seg
			}
			targetInk := func() style.Color {
				if isSel() {
					return adaptiveInk.PillInk
				}
				if colors != nil {
					if col := colors(idx); col.A > 0 {
						return col
					}
				}
				return adaptiveInk.Muted
			}
			ink := ui.NewAnimatedColor(ui.Untrack(targetInk), motion)
			ui.Watch(targetInk, func(col, _ style.Color) {
				ink.Animate(col, ctxSlowed(c, motion))
			})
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
			anim := ctxSlowed(c, motion)
			pillX.Animate(v[0], anim)
			pillW.Animate(v[1], anim)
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
					p.Fill(ui.Rect{X: r.X + chosen.X - at.X, Y: r.Y + pillY, W: chosen.W, H: pillH}, adaptiveInk.Pill, radiusFull)
				}
			}
			return
		}
		p.Fill(ui.Rect{X: r.X + pillX.Peek(), Y: r.Y + pillY, W: pillW.Peek(), H: pillH}, adaptiveInk.Pill, radiusFull)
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

const switchWidth = 34

// controlSlide keeps the track, thumb and settings selection pill in sync.
var controlSlide = ui.Animation{Duration: 240 * time.Millisecond, Ease: ui.EaseInOut}

// toggle is a switch in the design's look.
func toggle(key string, on *ui.Signal[bool], name string) ui.Element {
	// Move the thumb in paint space. Animating Left forces layout and
	// rounds the slowing thumb to whole pixels before its final step.
	trackCol := ui.AnimateColorTo(func() style.Color {
		if on.Get() {
			return adaptiveInk.Accent
		}
		return adaptiveInk.Track
	}, controlSlide)
	knobX := ui.AnimateTo(func() float32 {
		return pick[float32](on.Get(), 14, 0)
	}, controlSlide)
	sw := ui.SwitchBase(on).Key(key).Label(name).Style(
		style.Width(switchWidth), style.Height(20), style.Radius(radiusFull),
		style.Background(trackCol.Get), style.Cursor(style.CursorPointer),
	)
	sw.Children(func() {
		ui.Box().Style(
			style.Width(16), style.Height(16),
			style.Radius(radiusFull), style.Background(style.RGB(255, 255, 255)),
			style.Position(style.Absolute), style.Top(2),
			style.Left(2), style.X(knobX.Get),
		)
	})
	return sw
}

// moreIconButton renders the standard trailing overflow menu button using
// engine-level Group + GroupHover (0 Go bindings on hover).
func moreIconButton(key string, menu func(*ui.Menu)) ui.Element {
	more := ui.ButtonBase().Key(key).Style(stMoreBtn).Group()
	more.PopoverMenuButton(menu)
	more.Children(func() {
		ui.Icon(icMore).Style(stMoreIcon)
	})
	return more
}

// card is the Mole card: large radius, no border.
func card() ui.Element {
	return ui.Column().Style(stCard)
}

func artButtonFn(text string, bg, fg func() style.Color) ui.Element {
	b := ui.ButtonBase().Style(stArtBtnBase, style.Background(bg))
	b.Children(func() {
		ui.Text(text).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(fg), style.SingleLine(true))
	})
	return b
}

// styleSelectItem styles a SelectBase popup option so focus (Accent +
// AccentInk) always wins over the checked fill (Raise + Fg); MyGo applies
// style.Checked after style.Focused, which would otherwise paint Raise behind
// AccentInk text when the currently selected option is focused.
func styleSelectItem(item ui.Element, label string, checked func() bool) {
	item.Style(
		style.Height(28), style.Padding(0, 10, 0, 10),
		style.Radius(radiusControl), style.Align(style.Center),
		style.Cursor(style.CursorPointer),
		style.Background(func() style.Color {
			if item.Focused() {
				return adaptiveInk.Accent
			}
			if checked() {
				return adaptiveInk.Raise
			}
			return style.Color{}
		}),
	)
	item.Children(func() {
		ui.Text(label).Style(
			style.FontSize(12.5),
			style.TextColor(func() style.Color {
				if item.Focused() {
					return adaptiveInk.AccentInk
				}
				return adaptiveInk.Fg
			}),
			style.SingleLine(true),
		)
	})
}
