//go:build !js

package listening

import (
	"cmp"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/lyrics"
)

// Line retains the SDK's timing provenance (Sung) and syllables. This
// data stays in the desktop; it never travels to the audio process.
type Line = lyrics.ResolvedLine

func readLyrics(ctx context.Context, id string, paths []string, language string, catalog func(context.Context, string) (string, error)) []Line {
	for _, path := range paths {
		for _, ext := range []string{".ttml", ".lrc"} {
			if ctx.Err() != nil {
				return nil
			}
			name := strings.TrimSuffix(path, filepath.Ext(path)) + ext
			fi, err := os.Stat(name)
			if err != nil || !fi.Mode().IsRegular() || fi.Size() > 4<<20 {
				continue
			}
			f, err := os.Open(name)
			if err != nil {
				continue
			}
			raw, err := io.ReadAll(io.LimitReader(f, 4<<20))
			f.Close()
			if err == nil {
				if lines := parseLyrics(string(raw), language); len(lines) > 0 {
					return lines
				}
			}
		}
	}
	if catalog != nil && ctx.Err() == nil {
		if raw, err := catalog(ctx, id); err == nil {
			if timed := parseLyrics(raw, language); len(timed) != 0 || lyrics.IsTTML(raw) {
				return timed
			}
			// The catalog can also return plain text. Do not make a malformed
			// sidecar or a metadata-only LRC file shadow catalog lyrics.
			var plain []Line
			for row := range strings.SplitSeq(strings.TrimPrefix(raw, "\ufeff"), "\n") {
				if text := strings.TrimSpace(row); text != "" {
					plain = append(plain, Line{Text: text})
				}
			}
			return plain
		}
	}
	return nil
}

var wordStamp = regexp.MustCompile(`<\d+:\d+(?:\.\d+)?>`)

func parseLyrics(raw, language string) []Line {
	var out []Line
	if lyrics.IsTTML(raw) {
		doc, err := lyrics.ParseTTML(raw)
		if err != nil {
			return nil
		}
		return lyrics.ResolveLines(doc, language)
	}
	for row := range strings.SplitSeq(strings.TrimPrefix(raw, "\ufeff"), "\n") {
		var times []time.Duration
		for strings.HasPrefix(row, "[") {
			before, after, ok := strings.Cut(row[1:], "]")
			if !ok {
				break
			}
			at, err := lyrics.ParseTimestamp(before)
			if err != nil || !strings.Contains(before, ":") {
				break
			}
			times, row = append(times, at), after
		}
		if text := strings.TrimSpace(wordStamp.ReplaceAllString(row, "")); text != "" {
			for _, at := range times {
				line := Line{At: at, Text: text}
				if len(times) == 1 {
					line.Words = lrcWords(row)
					if len(line.Words) > 0 {
						line.Sung = true
						line.End = line.Words[len(line.Words)-1].End
					}
				}
				out = append(out, line)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Line) int { return cmp.Compare(a.At, b.At) })
	return out
}

// Enhanced LRC from a completed download has a final end marker. Without
// one, keep line sync rather than inventing a duration for the last word.
func lrcWords(row string) []lyrics.Word {
	marks := wordStamp.FindAllStringIndex(row, -1)
	if len(marks) < 2 || strings.TrimSpace(row[:marks[0][0]]) != "" || strings.TrimSpace(row[marks[len(marks)-1][1]:]) != "" {
		return nil
	}
	var words []lyrics.Word
	var prev time.Duration
	for i, mark := range marks {
		at, err := lyrics.ParseTimestamp(row[mark[0]+1 : mark[1]-1])
		if err != nil || at < prev {
			return nil
		}
		if i > 0 {
			text := row[marks[i-1][1]:mark[0]]
			if strings.TrimSpace(text) != "" {
				words = append(words, lyrics.Word{Text: text, Start: prev, End: at})
			}
		}
		prev = at
	}
	return words
}
