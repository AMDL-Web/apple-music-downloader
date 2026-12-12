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

// wordAt is one contiguous chunk of a title laid out by the platform text
// shaper on a line: its exact text, its top-left x and baseline y inside the
// title box, its line index, and its rune span [start, end) in the shaped
// wrapped layout.
type wordAt struct {
	text       string
	x          float32
	baseline   float32
	line       int
	start, end int
}

// wordFlight is a title that morphs chunk by chunk: consecutive pieces that
// stay on the same (src.line, dst.line) are merged into a single shaped run so
// native kerning, proportional kana, punctuation spacing, and CJK-Latin
// auto-spacing never jump when the flight takes over or settles.
type wordFlight struct{ src, dst []wordAt }

type wordKey struct {
	part flightPart
	i    int
}

// titleWords shapes text once with the exact typography and titleBreak wrapping
// used by ui.Text and reads each visible piece's exact Caret x and line
// baseline directly from the platform layout (preserving CoreText/HarfBuzz
// kerning, CJK-Latin auto-spacing, and punctuation metrics). Nil when text
// exceeds maxLines, truncates, or wraps mid-piece.
func titleWords(c *ui.Context, text string, size, width float32, maxLines int) ([]wordAt, []rune) {
	if maxLines <= 0 {
		maxLines = titleLines
	}
	wrapped := titleBreakWith(c, text, size, width)
	st := style.Of(displayStyleFor(text, size), style.MaxLines(maxLines), style.Ellipsis("…"))
	shape := ui.ShapeText
	if c != nil {
		shape = c.ShapeText
	}
	lay := shape(wrapped, st, width)
	if lay == nil || lay.Truncated || len(lay.Lines) == 0 || len(lay.Lines) > maxLines {
		return nil, nil
	}

	var out []wordAt
	pos := 0
	for _, p := range titlePieces(text) {
		vis := strings.TrimSpace(p)
		if vis == "" {
			continue
		}
		for pos < len(lay.Runes) && (lay.Runes[pos] == ' ' || lay.Runes[pos] == '\n') {
			pos++
		}
		visRunes := []rune(vis)
		if pos+len(visRunes) > len(lay.Runes) {
			return nil, nil
		}
		for k, r := range visRunes {
			if lay.Runes[pos+k] != r {
				return nil, nil
			}
		}
		start, end := pos, pos+len(visRunes)
		li := lay.LineAt(start)
		if li < 0 || li >= len(lay.Lines) || lay.LineAt(end-1) != li {
			return nil, nil
		}
		x, _, _ := lay.Caret(start)
		out = append(out, wordAt{
			text:     vis,
			x:        x,
			baseline: lay.Lines[li].Baseline,
			line:     li,
			start:    start,
			end:      end,
		})
		pos = end
	}
	return out, lay.Runes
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
	return wordMorphWith(nil, src, span, dst)
}

func wordMorphWith(c *ui.Context, src flightSrc, span ui.Span, dst ui.Rect) (*wordFlight, bool) {
	if src.text != span.Text {
		return nil, false
	}
	size := spanSize(span)
	from, srcRunes := titleWords(c, src.text, src.size, src.box.W, src.maxLines)
	to, dstRunes := titleWords(c, span.Text, size, dst.W, titleLines)
	if len(from) == 0 || len(from) != len(to) {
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
	diffLine := false
	for i := range from {
		if from[i].line != to[i].line {
			diffLine = true
			break
		}
	}
	if !diffLine {
		return nil, false
	}

	// Merge consecutive pieces that stay together on the same (src.line,
	// dst.line) into a single contiguous run so the platform shaper keeps all
	// native intra-run kerning, punctuation spacing, and CJK-Latin spacing.
	var mSrc, mDst []wordAt
	for i := 0; i < len(from); {
		j := i + 1
		for j < len(from) &&
			from[j].line == from[i].line &&
			to[j].line == to[i].line &&
			string(srcRunes[from[i].start:from[j].end]) == string(dstRunes[to[i].start:to[j].end]) {
			j++
		}
		chunkText := string(srcRunes[from[i].start:from[j-1].end])
		s := from[i]
		s.text = chunkText
		s.end = from[j-1].end
		d := to[i]
		d.text = chunkText
		d.end = to[j-1].end
		mSrc = append(mSrc, s)
		mDst = append(mDst, d)
		i = j
	}
	return &wordFlight{src: mSrc, dst: mDst}, true
}

// drawWords mounts the retained chunk elements of a title morphing across line
// breaks once and animates each chunk smoothly via GPU LivePose and TextColor
// without rebuilding or re-shaping text on every flight frame.
func drawWords(part flightPart, initW *wordFlight, initSrc flightSrc, darkFn func() bool, stateFn func() (*wordFlight, flightSrc, flightText, ui.Rect, float32)) {
	c := ui.Current()
	st := displayStyleFor(initSrc.text, initSrc.size)
	singleSt := style.Of(st, style.SingleLine(true))
	shape := ui.ShapeText
	if c != nil {
		shape = c.ShapeText
	}
	for i := range initW.src {
		idx := i
		word := initW.src[i].text
		var chunkBase float32
		if lay := shape(word, singleSt, 0); lay != nil && len(lay.Lines) > 0 {
			chunkBase = lay.Lines[0].Baseline
		}
		ui.Text(word).Key(wordKey{part: part, i: idx}).Style(
			st,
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
				s, d := w.src[idx], w.dst[idx]
				dstScale := float32(1)
				if initSrc.size > 0 && dst.size > 0 {
					dstScale = dst.size / initSrc.size
				}
				sx, sy := src.box.X+s.x, src.box.Y+s.baseline-chunkBase
				dx, dy := dst.box.X+d.x, dst.box.Y+d.baseline-chunkBase*dstScale
				sc := float32(1)
				if initSrc.size > 0 {
					sc = lerp(src.size, dst.size, t) / initSrc.size
				}
				px := lerp(sx, dx, t) - o.X
				py := lerp(sy, dy, t) - o.Y
				if sc == 1 {
					return style.Transform{X: px, Y: py}
				}
				return style.Transform{
					X:       px,
					Y:       py,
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
