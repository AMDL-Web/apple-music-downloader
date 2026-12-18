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

// MyGo shares immutable layouts while the text, font and shaping
// parameters match. The same pair needs only one line-break comparison
// per flight, even if it produces no word morph. Positions stay live.
type titleWrapKey struct {
	from, to                                 *ui.TextLayout
	srcW, srcH, dstW, dstH, srcSize, dstSize float32
	lines                                    int
}
type titleWrap struct {
	key   titleWrapKey
	words *wordFlight
}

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
	dst  bool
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

func (w *wordFlight) joinsLine() bool {
	return w != nil && len(w.src) == 2 && w.src[1].line == 1 && w.dst[1].line == 0
}

// Keep the shared first run in motion. The rest changes line at the
// midpoint, when its ink is transparent. Anchor each layout to the same
// moving baseline, preserving the shaper's offsets in ems. Interpolating
// individual x/y pairs would send a second line through other controls.
func (w *wordFlight) position(i int, src flightSrc, dst flightText, t float32) (x, baseline, size float32) {
	x = lerp(src.box.X+w.src[0].x, dst.box.X+w.dst[0].x, t)
	baseline = lerp(src.box.Y+w.src[0].baseline, dst.box.Y+w.dst[0].baseline, t)
	size = lerp(src.size, dst.size, t)
	if i == 0 {
		return
	}
	runs, em := w.src, src.size
	if t >= .5 {
		runs, em = w.dst, dst.size
	}
	if em > 0 {
		x += (runs[i].x - runs[0].x) * size / em
		baseline += (runs[i].baseline - runs[0].baseline) * size / em
	}
	return
}

// drawWords mounts two retained sets of chunk elements for a title morphing
// across line breaks—one shaped natively at initSrc.size (anchored at the
// source box) and one shaped natively at initDst.size (anchored at the
// destination box)—and swaps between them mid-flight via ownFn. Each layer
// animates via textFlightPose so both t=0 and t=1 collapse to an exact identity
// transform at native font size, eliminating MyGo rasterScale settle shakes,
// CoreText optical-size pops, and fractional-baseline jumps on handoff.
func drawWords(
	part flightPart,
	initW *wordFlight,
	initSrc flightSrc,
	initDst flightText,
	darkFn func() bool,
	ownFn func() bool,
	stateFn func() (*wordFlight, flightSrc, flightText, ui.Rect, float32),
) {
	c := ui.Current()
	shape := ui.ShapeText
	if c != nil {
		shape = c.ShapeText
	}
	dstSize := initDst.size
	if dstSize <= 0 {
		dstSize = initSrc.size
	}
	mountLayer := func(useDst bool) {
		baseSize := initSrc.size
		if useDst {
			baseSize = dstSize
		}
		st := displayStyleFor(initSrc.text, baseSize)
		singleSt := style.Of(st, style.SingleLine(true))
		for i := range initW.src {
			idx := i
			word := initW.src[i].text
			var chunkBase, chunkW float32
			if lay := shape(word, singleSt, 0); lay != nil && len(lay.Lines) > 0 {
				chunkBase = lay.Lines[0].Baseline
				chunkW = lay.Width
			}
			span := max(chunkW, baseSize)
			ui.Text(word).Key(wordKey{part: part, dst: useDst, i: idx}).Style(
				st,
				style.SingleLine(true),
				style.Position(style.Absolute),
				style.Invisible(func() bool {
					return ownFn() != useDst
				}),
				style.Left(func() style.Length {
					w, src, dst, o, _ := stateFn()
					if w == nil || idx >= len(w.src) || idx >= len(w.dst) {
						return style.Offset(0)
					}
					if useDst {
						return style.Offset(dst.box.X + w.dst[idx].x - o.X)
					}
					return style.Offset(src.box.X + w.src[idx].x - o.X)
				}),
				style.Top(func() style.Length {
					w, src, dst, o, _ := stateFn()
					if w == nil || idx >= len(w.src) || idx >= len(w.dst) {
						return style.Offset(0)
					}
					if useDst {
						return style.Offset(dst.box.Y + w.dst[idx].baseline - chunkBase - o.Y)
					}
					return style.Offset(src.box.Y + w.src[idx].baseline - chunkBase - o.Y)
				}),
				style.TextColor(func() style.Color {
					_, src, dst, _, t := stateFn()
					ink := mixResolvedFor(c, src.color, dst.color, t, darkFn())
					if idx == 0 {
						return ink
					}
					if t < .5 {
						return ink.Alpha(1 - smoothstep(.02, .5, t))
					}
					return ink.Alpha(smoothstep(.5, .91, t))
				}),
				ui.LivePose(func() style.Transform {
					w, src, dst, _, t := stateFn()
					if w == nil || idx >= len(w.src) || idx >= len(w.dst) {
						return style.Transform{}
					}
					if useDst && t >= 1 || !useDst && t <= 0 {
						return style.Transform{}
					}
					chunk, box := w.src[idx], src.box
					if useDst {
						chunk, box = w.dst[idx], dst.box
					}
					x, y, size := w.position(idx, src, dst, t)
					sc := float32(1)
					if baseSize > 0 {
						sc = size / baseSize
					}
					return textFlightPose(c, x-(box.X+chunk.x), y-(box.Y+chunk.baseline)+chunkBase*(1-sc), sc, span)
				}),
			)
		}
	}
	mountLayer(false)
	mountLayer(true)
}

// lines is how many lines words take.
func lines(words []wordAt) int {
	n := 0
	for _, w := range words {
		n = max(n, w.line+1)
	}
	return max(n, 1)
}
