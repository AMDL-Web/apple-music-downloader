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

func readLyrics(ctx context.Context, id string, paths []string, catalog func(context.Context, string) (string, error)) []Line {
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
				if lines := parseLyrics(string(raw)); len(lines) > 0 {
					return lines
				}
			}
		}
	}
	if catalog != nil && ctx.Err() == nil {
		if raw, err := catalog(ctx, id); err == nil {
			return parseLyrics(raw)
		}
	}
	return nil
}

var wordStamp = regexp.MustCompile(`<\d+:\d+(?:\.\d+)?>`)

func parseLyrics(raw string) []Line {
	var out []Line
	if lyrics.IsTTML(raw) {
		doc, err := lyrics.ParseTTML(raw)
		if err != nil {
			return nil
		}
		for _, l := range lyrics.ResolveLines(doc, "") {
			if l.Text != "" {
				out = append(out, Line{l.At, l.Text})
			}
		}
		return out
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
				out = append(out, Line{at, text})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Line) int { return cmp.Compare(a.At, b.At) })
	return out
}
