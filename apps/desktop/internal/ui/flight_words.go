package ui

import (
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// titleLines is the most lines a title morphing word by word may take on
// either side: the queue hero's and the page's titles end in an ellipsis
// past two.
const titleLines = 2

// wordAt is one word of a title as display lays it out in lines: what it
// says with the spaces after it, its x on its line and the line.
type wordAt struct {
	text string
	x    float32
	line int
}

// wordFlight is a title that morphs word by word: its words where its
// match lays them out and where the page does, in the same order.
type wordFlight struct{ src, dst []wordAt }

type wordKey struct {
	part flightPart
	i    int
}

// titleWords lays text out as display sets it at size in lines at most
// width wide, breaking it as a head does (titleBreak) and each line as the
// text breaks: after a space, or between two characters of a CJK run,
// which has none. Nil past maxLines lines.
func titleWords(text string, size, width float32, maxLines int) []wordAt {
	if maxLines <= 0 {
		maxLines = titleLines
	}
	measure := func(s string) float32 { return titleWidth(s, size) }
	var out []wordAt
	line := 0
	for i, l := range strings.Split(titleBreak(text, size, width), "\n") {
		if i > 0 {
			line++
		}
		at := ""
		for _, p := range titlePieces(l) {
			if at != "" && measure(strings.TrimRight(at+p, " ")) > width+1 {
				line, at = line+1, ""
			}
			if line >= maxLines {
				return nil
			}
			out = append(out, wordAt{text: p, x: measure(at), line: line})
			at += p
		}
	}
	return out
}

// titlePieces cuts text where a line may break: a word with the spaces
// after it, or one character of a CJK run.
func titlePieces(text string) []string {
	var out []string
	for len(text) > 0 {
		r, n := utf8.DecodeRuneInString(text)
		if r >= 0x2E80 {
			out = append(out, text[:n])
			text = text[n:]
			continue
		}
		i := 0
		for i < len(text) {
			q, m := utf8.DecodeRuneInString(text[i:])
			if q == ' ' || q >= 0x2E80 {
				break
			}
			i += m
		}
		for i < len(text) && text[i] == ' ' {
			i++
		}
		if i == 0 {
			i = n
		}
		out = append(out, text[:i])
		text = text[i:]
	}
	return out
}

// wordMorph is the word-by-word morph of a title the page sets as span,
// laid out at dst, from its match src, when the two break it into lines
// differently: a copy that keeps its match's lines would have to jump to
// the page's at some point of the way, so each word goes from its place
// to its place instead. False when they break it alike, say different
// things, or take more than titleLines lines.
func wordMorph(src flightSrc, span ui.Span, dst ui.Rect) (*wordFlight, bool) {
	if src.text != span.Text {
		return nil, false
	}
	size := spanSize(span)
	from := titleWords(src.text, src.size, src.box.W, src.maxLines)
	to := titleWords(span.Text, size, dst.W, titleLines)
	if from == nil || to == nil || len(from) != len(to) {
		return nil, false
	}
	// Never split a box whose actual laid-out height is a single line across
	// multiple lines (which would divide a 1-line height by 2 and overlap text).
	if lines(from) > 1 && src.box.H < src.size*1.5 {
		return nil, false
	}
	if lines(to) > 1 && dst.H < size*1.5 {
		return nil, false
	}
	for i := range from {
		if from[i].line != to[i].line {
			return &wordFlight{src: from, dst: to}, true
		}
	}
	return nil, false
}

// drawWords mounts the retained word elements of a title morphing word by word
// once and animates each word smoothly via GPU LivePose and TextColor without
// rebuilding or re-shaping text on every flight frame.
func drawWords(part flightPart, initW *wordFlight, initSrc flightSrc, darkFn func() bool, stateFn func() (*wordFlight, flightSrc, flightText, ui.Rect, float32)) {
	for i := range initW.src {
		idx := i
		word := strings.TrimRight(initW.src[i].text, " ")
		display(word, initSrc.size).Key(wordKey{part: part, i: idx}).Style(
			style.SingleLine(true),
			style.Position(style.Absolute),
			style.Left(0),
			style.Top(0),
			style.TextColor(func() style.Color {
				_, src, dst, _, t := stateFn()
				return mixResolved(src.color, dst.color, t, darkFn())
			}),
			ui.LivePose(func() style.Transform {
				w, src, dst, o, t := stateFn()
				if w == nil || idx >= len(w.src) || idx >= len(w.dst) {
					return style.Transform{}
				}
				srcLine, dstLine := src.box.H/float32(lines(w.src)), dst.box.H/float32(lines(w.dst))
				s, d := w.src[idx], w.dst[idx]
				sx, sy := src.box.X+s.x, src.box.Y+float32(s.line)*srcLine
				dx, dy := dst.box.X+d.x, dst.box.Y+float32(d.line)*dstLine
				sc := float32(1)
				if initSrc.size > 0 {
					sc = lerp(src.size, dst.size, t) / initSrc.size
				}
				return style.Transform{
					X:       lerp(sx, dx, t) - o.X,
					Y:       lerp(sy, dy, t) - o.Y,
					Scale:   sc,
					OriginX: style.Frac(0),
					OriginY: style.Frac(0),
				}
			}),
		)
	}
}

// lines is how many lines words take.
func lines(words []wordAt) int {
	n := 0
	for _, w := range words {
		n = max(n, w.line+1)
	}
	return max(n, 1)
}
