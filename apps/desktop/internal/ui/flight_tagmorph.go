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
// "ALAC", "24" or "44.1") or what is between two, at rune offset at.
type tagPiece struct {
	text string
	at   int
	word bool
	// match is the index of the same word, or of a pure separator paired across
	// a word-free gap (matchTagSeps), in the other tag, -1 for none.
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
// 16/44.1" and "ALAC 16-bit · 44.1 kHz" share ALAC, 16 and 44.1.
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

func hasTagWord(ps []tagPiece, start, end int) bool {
	for j := start; j < end; j++ {
		if ps[j].word {
			return true
		}
	}
	return false
}

// matchTagSeps pairs visible separators standing between two consecutive paired
// words only when neither side inserts extra words in that gap (such as
// "24/96" ↔ "24 · 96"). Gaps that insert words (such as "16/44.1" ↔
// "16-bit · 44.1") stay unpaired so "/" never drags across "-bit".
func matchTagSeps(a, b []tagPiece) {
	onlySep := func(ps []tagPiece, from, to int) int {
		if hasTagWord(ps, from+1, to) {
			return -1
		}
		for j := to - 1; j > from; j-- {
			if !ps[j].word && strings.TrimSpace(ps[j].text) != "" {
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
			if si, sj := onlySep(a, prev, i), onlySep(b, a[prev].match, a[i].match); si >= 0 && sj >= 0 {
				a[si].match, b[sj].match = sj, si
			}
		}
		prev = i
	}
}

// tagMorphExpand eases a morphing tag's box width and anchor-word positions
// ahead of newly revealed pieces when widening (and holds room open until
// departing pieces fade out when narrowing) so inserted runs such as
// "-bit · " and " kHz" never collide with neighbors or clip against the border
// in either Open or Close directions.
func tagMorphExpand(fromW, toW, t float32) float32 {
	t = unit(t)
	if toW > fromW+0.5 {
		u := 1 - t
		return 1 - u*u
	}
	if fromW > toW+0.5 {
		return t * t
	}
	return t
}

// tagMorphFade returns strictly non-overlapping (outOp, inOp) opacities for
// departing (from-only) and arriving (to-only) runs across t in [0, 1],
// ensuring old and new glyphs never double-expose on top of each other.
func tagMorphFade(t float32, widening, narrowing bool) (outOp, inOp float32) {
	t = unit(t)
	switch {
	case widening:
		return 1 - smoothstep(0.06, 0.42, t), smoothstep(0.50, 0.88, t)
	case narrowing:
		return 1 - smoothstep(0.12, 0.50, t), smoothstep(0.58, 0.94, t)
	default:
		return 1 - smoothstep(0.08, 0.44, t), smoothstep(0.56, 0.92, t)
	}
}

type tagAnchor struct {
	aIdx, bIdx int
}

type tagRun struct {
	text      string
	leftX     float32
	width     float32
	singleSep bool
	pairedSep int
}

// tagMorph builds the retained piece elements for a quality tag morphing from
// from to to: all piece widths and anchor positions are measured once on mount,
// and each frame only updates GPU LivePose/LiveOpacity/TextColor and gap clip
// bounds via tFn/expandFn/inkFn.
//
// Shared words glide along expandFn from their source x to their destination x.
// Contiguous non-shared runs between or beside shared words stay shaped as
// single rigid strings (so "-bit · " never compresses onto itself), clip to
// their live inter-anchor gap when bounded on both sides, and fade with
// strictly non-overlapping out-then-in windows (tagMorphFade).
func tagMorph(from, to string, tFn, expandFn func() float32, inkFn func() style.Color) {
	tagMorphStyled(from, to, tagTextStyle(), tFn, expandFn, inkFn)
}

func tagMorphStyled(from, to string, st style.Attr, tFn, expandFn func() float32, inkFn func() style.Color) {
	a, b := tagPieces(from), tagPieces(to)
	matchTagWords(a, b)
	matchTagSeps(a, b)

	// Shape each endpoint once with st on ShapeRichText's base style (and an
	// unstyled span) so MyGo keeps KeepSpaces=true AND propagates OpenType
	// FontFeatures ("tnum") into text.Params.Style; ui.Span.Style drops
	// FontFeatures, which caused proportional system fonts (SF Pro on macOS,
	// Adwaita Sans on Linux) to measure narrow '1's while rendering wide
	// tabular '1's. Reading piece offsets from CaretAt on the full shaped
	// string also eliminates prefix-shaping kerning drift and trailing-space
	// workarounds.
	shape := func(s string) (float32, func(int) float32) {
		if s == "" {
			return 0, func(int) float32 { return 0 }
		}
		l := ui.ShapeRichText([]ui.Span{{Text: s}}, st, 0)
		return l.Width, func(idx int) float32 {
			x, _, _ := l.CaretAt(ui.TextCaretPosition{Index: idx, Affinity: ui.TextDownstream})
			return x
		}
	}
	measurePiece := func(s string) float32 {
		if s == "" {
			return 0
		}
		return ui.ShapeRichText([]ui.Span{{Text: s}}, st, 0).Width
	}

	fromRunes := []rune(from)
	toRunes := []rune(to)
	fromW, fromCaret := shape(from)
	toW, toCaret := shape(to)
	widening := toW > fromW+0.5
	narrowing := fromW > toW+0.5
	if expandFn == nil {
		expandFn = func() float32 { return tagMorphExpand(fromW, toW, tFn()) }
	}

	// Precompute x and width of every piece once at mount time so per-frame
	// updates do pure arithmetic with zero text shaping.
	xa := make([]float32, len(a))
	wa := make([]float32, len(a))
	for i := range a {
		xa[i] = fromCaret(a[i].at)
		wa[i] = fromCaret(a[i].at+utf8.RuneCountInString(a[i].text)) - xa[i]
	}
	xb := make([]float32, len(b))
	wb := make([]float32, len(b))
	for i := range b {
		xb[i] = toCaret(b[i].at)
		wb[i] = toCaret(b[i].at+utf8.RuneCountInString(b[i].text)) - xb[i]
	}

	var anchors []tagAnchor
	for i, p := range a {
		if p.word && p.match >= 0 {
			anchors = append(anchors, tagAnchor{aIdx: i, bIdx: p.match})
		}
	}

	mountPiece := func(key, text string, leftFn func() float32, opFn func() float32) {
		if text == "" {
			return
		}
		pw := measurePiece(text) + 2
		ui.Row().Key(key).Style(
			style.Position(style.Absolute), style.Left(0), style.Top(0), style.Bottom(0),
			style.Width(pw), style.Align(style.Center),
			ui.LivePose(func() style.Transform {
				return style.Transform{X: leftFn()}
			}),
			ui.LiveOpacity(opFn),
		).Children(func() {
			ui.Text(text).Style(st, style.SingleLine(true), style.TextColor(inkFn))
		})
	}

	mountClippedGap := func(key, text string, nowFn, nextFn, relXFn, opFn func() float32) {
		if text == "" {
			return
		}
		pw := measurePiece(text) + 2
		ui.Box().Key(key).Style(
			style.Position(style.Absolute), style.Top(0), style.Bottom(0),
			style.Left(func() style.Length { return style.Offset(nowFn()) }),
			style.Width(func() style.Length { return style.Px(max(0, nextFn()-nowFn())) }),
			style.Overflow(style.Clip),
		).Children(func() {
			ui.Row().Style(
				style.Position(style.Absolute), style.Left(0), style.Top(0), style.Bottom(0),
				style.Width(pw), style.Align(style.Center),
				ui.LivePose(func() style.Transform {
					return style.Transform{X: relXFn()}
				}),
				ui.LiveOpacity(opFn),
			).Children(func() {
				ui.Text(text).Style(st, style.SingleLine(true), style.TextColor(inkFn))
			})
		})
	}

	extractRun := func(runes []rune, ps []tagPiece, start, end int, caret func(int) float32) (tagRun, bool) {
		if start >= end {
			return tagRun{}, false
		}
		rStart := ps[start].at
		rEnd := ps[end-1].at + utf8.RuneCountInString(ps[end-1].text)
		raw := string(runes[rStart:rEnd])
		trimL := strings.TrimLeft(raw, " ")
		leadRunes := utf8.RuneCountInString(raw) - utf8.RuneCountInString(trimL)
		trimmed := strings.TrimRight(trimL, " ")
		if trimmed == "" {
			return tagRun{}, false
		}
		trimStart := rStart + leadRunes
		trimEnd := trimStart + utf8.RuneCountInString(trimmed)
		leftX := caret(trimStart)
		pairedSep := -1
		singleSep := !hasTagWord(ps, start, end)
		if singleSep {
			for j := start; j < end; j++ {
				if !ps[j].word && ps[j].match >= 0 {
					pairedSep = ps[j].match
					break
				}
			}
		}
		return tagRun{
			text:      trimmed,
			leftX:     leftX,
			width:     caret(trimEnd) - leftX,
			singleSep: singleSep,
			pairedSep: pairedSep,
		}, true
	}

	outOpFn := func() float32 {
		out, _ := tagMorphFade(tFn(), widening, narrowing)
		return out
	}
	inOpFn := func() float32 {
		_, in := tagMorphFade(tFn(), widening, narrowing)
		return in
	}

	// Mount shared anchor words first.
	for _, anc := range anchors {
		x0, x1 := xa[anc.aIdx], xb[anc.bIdx]
		mountPiece("w"+strconv.Itoa(anc.aIdx), a[anc.aIdx].text,
			func() float32 { return lerp(x0, x1, expandFn()) },
			func() float32 { return 1 },
		)
	}

	// Mount each non-shared region partitioned by the shared anchor words.
	for r := 0; r <= len(anchors); r++ {
		aStart, bStart := 0, 0
		if r > 0 {
			aStart = anchors[r-1].aIdx + 1
			bStart = anchors[r-1].bIdx + 1
		}
		aEnd, bEnd := len(a), len(b)
		if r < len(anchors) {
			aEnd = anchors[r].aIdx
			bEnd = anchors[r].bIdx
		}
		runA, okA := extractRun(fromRunes, a, aStart, aEnd, fromCaret)
		runB, okB := extractRun(toRunes, b, bStart, bEnd, toCaret)
		if !okA && !okB {
			continue
		}

		hasBefore := r > 0
		hasAfter := r < len(anchors)
		keySuffix := strconv.Itoa(r)

		switch {
		case hasBefore && hasAfter:
			ba, bb := anchors[r-1].aIdx, anchors[r-1].bIdx
			aa, ab := anchors[r].aIdx, anchors[r].bIdx
			l0, l1 := xa[ba]+wa[ba], xb[bb]+wb[bb]
			r0, r1 := xa[aa], xb[ab]
			nowFn := func() float32 { return lerp(l0, l1, expandFn()) }
			nextFn := func() float32 { return lerp(r0, r1, expandFn()) }

			gapFrac := func(run tagRun, l, r float32) float32 {
				if r <= l {
					return 0.5
				}
				return (run.leftX + run.width/2 - l) / (r - l)
			}

			if okA && okB && runA.singleSep && runB.singleSep && runA.pairedSep >= 0 {
				g0 := gapFrac(runA, l0, r0)
				g1 := gapFrac(runB, l1, r1)
				centerFn := func() float32 {
					e := expandFn()
					l, rr := lerp(l0, l1, e), lerp(r0, r1, e)
					return l + (rr-l)*lerp(g0, g1, smoothstep(0.3, 0.6, e))
				}
				wA, wB := runA.width, runB.width
				mountPiece("sa"+keySuffix, runA.text, func() float32 { return centerFn() - wA/2 }, outOpFn)
				mountPiece("sb"+keySuffix, runB.text, func() float32 { return centerFn() - wB/2 }, inOpFn)
				continue
			}

			mountGapSide := func(key string, run tagRun, f0, t0 float32, opFn func() float32) {
				if run.singleSep {
					g := gapFrac(run, f0, t0)
					rw := run.width
					mountPiece(key, run.text, func() float32 {
						l, rr := nowFn(), nextFn()
						return l + (rr-l)*g - rw/2
					}, opFn)
					return
				}
				relX := run.leftX - f0
				mountClippedGap(key, run.text, nowFn, nextFn, func() float32 { return relX }, opFn)
			}
			if okA {
				mountGapSide("ga"+keySuffix, runA, l0, r0, outOpFn)
			}
			if okB {
				mountGapSide("gb"+keySuffix, runB, l1, r1, inOpFn)
			}

		case hasBefore:
			ba, bb := anchors[r-1].aIdx, anchors[r-1].bIdx
			x0, x1 := xa[ba], xb[bb]
			if okA {
				off := runA.leftX - x0
				mountPiece("ta"+keySuffix, runA.text, func() float32 { return lerp(x0, x1, expandFn()) + off }, outOpFn)
			}
			if okB {
				off := runB.leftX - x1
				mountPiece("tb"+keySuffix, runB.text, func() float32 { return lerp(x0, x1, expandFn()) + off }, inOpFn)
			}

		case hasAfter:
			aa, ab := anchors[r].aIdx, anchors[r].bIdx
			x0, x1 := xa[aa], xb[ab]
			if okA {
				off := x0 - runA.leftX
				mountPiece("ha"+keySuffix, runA.text, func() float32 { return lerp(x0, x1, expandFn()) - off }, outOpFn)
			}
			if okB {
				off := x1 - runB.leftX
				mountPiece("hb"+keySuffix, runB.text, func() float32 { return lerp(x0, x1, expandFn()) - off }, inOpFn)
			}

		default:
			if okA {
				x := runA.leftX
				mountPiece("ua"+keySuffix, runA.text, func() float32 { return x }, outOpFn)
			}
			if okB {
				x := runB.leftX
				mountPiece("ub"+keySuffix, runB.text, func() float32 { return x }, inOpFn)
			}
		}
	}
}
