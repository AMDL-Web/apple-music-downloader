package ui

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// tagPiece is a run of a tag's text: a word (letters, digits and dots, as
// "ALAC", "24" or "96") or what is between two, at rune offset at.
type tagPiece struct {
	text string
	at   int
	word bool
	// match is the index of the same word, or of the separator in the same
	// place (matchTagSeps), in the other tag, -1 for none.
	match int
}

func tagPieces(s string) []tagPiece {
	var out []tagPiece
	at := 0
	for len(s) > 0 {
		r, _ := utf8.DecodeRuneInString(s)
		word := isTagWord(r)
		n := 0
		for i, q := range s {
			if isTagWord(q) != word {
				break
			}
			n = i + utf8.RuneLen(q)
		}
		out = append(out, tagPiece{text: s[:n], at: at, word: word, match: -1})
		at += utf8.RuneCountInString(s[:n])
		s = s[n:]
	}
	return out
}

func isTagWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' }

// matchTagWords pairs the words two tags share, in their order: "ALAC
// 24/96" and "ALAC 24-bit · 96 kHz" share ALAC, 24 and 96.
func matchTagWords(a, b []tagPiece) {
	from := 0
	for i := range a {
		if !a[i].word {
			continue
		}
		for j := from; j < len(b); j++ {
			if b[j].word && b[j].text == a[i].text {
				a[i].match, b[j].match, from = j, i, j+1
				break
			}
		}
	}
}

// matchTagSeps pairs the separators that stand in the same place between
// two words paired in order: the last one before the second word in each
// tag, when both draw something. "/" in "24/96" pairs with " · " in
// "24-bit · 96", which both lead into 96; "-" binds "bit" to 24 and stays
// the page's own.
func matchTagSeps(a, b []tagPiece) {
	last := func(ps []tagPiece, from, to int) int {
		for j := to - 1; j > from; j-- {
			if !ps[j].word {
				if strings.TrimSpace(ps[j].text) == "" {
					return -1
				}
				return j
			}
		}
		return -1
	}
	prev := -1
	for i := range a {
		if !a[i].word || a[i].match < 0 {
			continue
		}
		if prev >= 0 {
			if si, sj := last(a, prev, i), last(b, a[prev].match, a[i].match); si >= 0 && sj >= 0 {
				a[si].match, b[sj].match = sj, si
			}
		}
		prev = i
	}
}

// tagMorph builds the text of a tag morphing from src's text to dst's, t
// of the way, in ink: the words both say move from their place in the one
// to their place in the other, and a separator paired with the other's
// (matchTagSeps) moves likewise, its glyph fading into the other's on t;
// what only one says sits between the words around it, spread over the
// room they leave as they move, fading out or in, and units after the last
// word come with it, so those the page adds grow out of the box as it
// widens. Places are measured in the tag's own type.
// tagMorph builds the retained piece elements for a quality tag morphing from
// from to to: all piece widths and anchor positions are measured once on mount,
// and each frame only updates GPU LivePose/LiveOpacity/TextColor via tFn/inkFn.
func tagMorph(from, to string, tFn func() float32, inkFn func() style.Color) {
	a, b := tagPieces(from), tagPieces(to)
	matchTagWords(a, b)
	matchTagSeps(a, b)
	measure := func(s string) float32 {
		return ui.ShapeRichText([]ui.Span{tagSpan(s)}, style.Attr{}, 0).Width
	}
	bar := measure("|")
	width := func(s string) float32 {
		if s == "" {
			return 0
		}
		if strings.HasSuffix(s, " ") {
			return measure(s+"|") - bar
		}
		return measure(s)
	}
	// Precompute x and width of every piece once at mount time so per-frame
	// updates do pure arithmetic with zero text shaping.
	xa := make([]float32, len(a))
	wa := make([]float32, len(a))
	for i := range a {
		xa[i] = width(string([]rune(from)[:a[i].at]))
		wa[i] = width(a[i].text)
	}
	xb := make([]float32, len(b))
	wb := make([]float32, len(b))
	for i := range b {
		xb[i] = width(string([]rune(to)[:b[i].at]))
		wb[i] = width(b[i].text)
	}

	makePlaceFn := func(ps []tagPiece, xs, ws, oxs []float32, i int, src bool) func(t float32) float32 {
		before, after := -1, -1
		for j := i - 1; j >= 0 && before < 0; j-- {
			if ps[j].word && ps[j].match >= 0 {
				before = j
			}
		}
		for j := i + 1; j < len(ps) && after < 0; j++ {
			if ps[j].word && ps[j].match >= 0 {
				after = j
			}
		}
		p := xs[i]
		at := func(j int, t float32) float32 {
			here, there := xs[j], oxs[ps[j].match]
			if src {
				return lerp(here, there, t)
			}
			return lerp(there, here, t)
		}
		switch {
		case before >= 0 && after >= 0:
			bw := ws[before]
			f0, t0 := xs[before]+bw, xs[after]
			return func(t float32) float32 {
				now, next := at(before, t)+bw, at(after, t)
				if t0 <= f0 {
					return now
				}
				return now + (p-f0)*(next-now)/(t0-f0)
			}
		case before >= 0:
			off := p - xs[before]
			return func(t float32) float32 { return at(before, t) + off }
		case after >= 0:
			off := xs[after] - p
			return func(t float32) float32 { return at(after, t) - off }
		default:
			return func(_ float32) float32 { return p }
		}
	}

	mountPiece := func(key, text string, leftFn func(t float32) float32, opFn func(t float32) float32) {
		trimmed := strings.TrimLeft(text, " ")
		lead := width(text[:len(text)-len(trimmed)])
		if trimmed = strings.TrimRight(trimmed, " "); trimmed == "" {
			return
		}
		pw := measure(trimmed) + 2
		ui.Row().Key(key).Style(
			style.Position(style.Absolute), style.Left(0), style.Top(0), style.Bottom(0),
			style.Width(pw), style.Align(style.Center),
			ui.LivePose(func() style.Transform {
				return style.Transform{X: leftFn(tFn()) + lead}
			}),
			ui.LiveOpacity(func() float32 { return opFn(tFn()) }),
		).Children(func() {
			metaText(trimmed, 10).Style(style.FontWeight(600), style.TextColor(inkFn))
		})
	}

	gapAt := func(ps []tagPiece, xs, ws []float32, i, before, after int) float32 {
		s := ps[i].text
		trimmed := strings.TrimLeft(s, " ")
		c := xs[i] + width(s[:len(s)-len(trimmed)]) + width(strings.TrimRight(trimmed, " "))/2
		l, r := xs[before]+ws[before], xs[after]
		if r <= l {
			return 0.5
		}
		return (c - l) / (r - l)
	}

	for i, p := range a {
		if p.match >= 0 && !p.word {
			before, after := i-1, i+1
			for !a[before].word || a[before].match < 0 {
				before--
			}
			for !a[after].word || a[after].match < 0 {
				after++
			}
			q := b[p.match]
			l0, l1 := xa[before]+wa[before], xb[a[before].match]+wa[before]
			r0, r1 := xa[after], xb[a[after].match]
			g0 := gapAt(a, xa, wa, i, before, after)
			g1 := gapAt(b, xb, wb, p.match, a[before].match, a[after].match)
			atFn := func(t float32) float32 {
				l := lerp(l0, l1, t)
				r := lerp(r0, r1, t)
				return l + (r-l)*lerp(g0, g1, smoothstep(0.3, 0.6, t))
			}
			for _, g := range []struct {
				prefix, text string
				fadeOut      bool
			}{{"a", p.text, true}, {"s", q.text, false}} {
				glyph := strings.TrimSpace(g.text)
				gw := width(glyph)
				fadeOut := g.fadeOut
				mountPiece(g.prefix+strconv.Itoa(i), glyph,
					func(t float32) float32 { return atFn(t) - gw/2 },
					func(t float32) float32 {
						if fadeOut {
							return 1 - t
						}
						return t
					},
				)
			}
		} else if p.match >= 0 {
			x0, x1 := xa[i], xb[p.match]
			mountPiece("a"+strconv.Itoa(i), p.text,
				func(t float32) float32 { return lerp(x0, x1, t) },
				func(_ float32) float32 { return 1 },
			)
		} else {
			pfn := makePlaceFn(a, xa, wa, xb, i, true)
			mountPiece("a"+strconv.Itoa(i), p.text, pfn, func(t float32) float32 { return 1 - unit(t/0.5) })
		}
	}
	for i, p := range b {
		if p.match < 0 {
			pfn := makePlaceFn(b, xb, wb, xa, i, false)
			mountPiece("b"+strconv.Itoa(i), p.text, pfn, func(t float32) float32 { return unit((t - 0.4) / 0.5) })
		}
	}
}
