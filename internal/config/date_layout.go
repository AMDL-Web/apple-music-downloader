package config

import (
	"regexp"
	"strings"
)

const maxReleaseDateLayoutBytes = 32

// DateLayoutPart is one token in a parsed {ReleaseDate:<layout>} spec,
// carrying the separator literal that precedes it (always empty on the first
// part).
type DateLayoutPart struct {
	Sep   string
	Token string // "YYYY", "YY", "MM", or "DD"
}

var isoReleaseDatePattern = regexp.MustCompile(`^(\d{4})(?:-(\d{2})(?:-(\d{2}))?)?(?:$|T)`)

// ParseReleaseDateLayout parses a {ReleaseDate:<layout>} format spec.
// A valid layout is a non-empty sequence of distinct date tokens (YYYY or YY
// for year, MM for month, DD for day) separated by optional '-', '.', '_', or
// ASCII space characters, with no leading or trailing separators.
func ParseReleaseDateLayout(layout string) ([]DateLayoutPart, bool) {
	if layout == "" || len(layout) > maxReleaseDateLayoutBytes {
		return nil, false
	}
	var (
		parts                  []DateLayoutPart
		seenYear, seenM, seenD bool
		i                      int
	)
	for i < len(layout) {
		var sep string
		if len(parts) > 0 {
			start := i
			for i < len(layout) && isDateLayoutSep(layout[i]) {
				i++
			}
			sep = layout[start:i]
			if i >= len(layout) {
				// Trailing separator with no following token.
				return nil, false
			}
		}
		var tok string
		switch {
		case strings.HasPrefix(layout[i:], "YYYY"):
			if seenYear {
				return nil, false
			}
			seenYear = true
			tok = "YYYY"
		case strings.HasPrefix(layout[i:], "YY"):
			if seenYear {
				return nil, false
			}
			seenYear = true
			tok = "YY"
		case strings.HasPrefix(layout[i:], "MM"):
			if seenM {
				return nil, false
			}
			seenM = true
			tok = "MM"
		case strings.HasPrefix(layout[i:], "DD"):
			if seenD {
				return nil, false
			}
			seenD = true
			tok = "DD"
		default:
			return nil, false
		}
		i += len(tok)
		parts = append(parts, DateLayoutPart{Sep: sep, Token: tok})
	}
	return parts, len(parts) > 0
}

// ValidReleaseDateLayout reports whether layout is an accepted {ReleaseDate}
// format specifier.
func ValidReleaseDateLayout(layout string) bool {
	_, ok := ParseReleaseDateLayout(layout)
	return ok
}

// FormatReleaseDate formats an ISO-8601 release date (YYYY-MM-DD, YYYY-MM,
// YYYY, or timestamped YYYY-MM-DDTHH:MM:SSZ) according to layout. Missing
// date components are omitted together with their adjacent separator so
// partial dates degrade cleanly without dangling separators. It returns
// ("", false) when layout is invalid.
func FormatReleaseDate(raw, layout string) (string, bool) {
	parts, ok := ParseReleaseDateLayout(layout)
	if !ok {
		return "", false
	}
	m := isoReleaseDatePattern.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", true
	}
	year, month, day := m[1], m[2], m[3]
	var out strings.Builder
	for _, p := range parts {
		var val string
		switch p.Token {
		case "YYYY":
			val = year
		case "YY":
			if len(year) >= 2 {
				val = year[len(year)-2:]
			}
		case "MM":
			val = month
		case "DD":
			val = day
		}
		if val == "" {
			continue
		}
		if out.Len() > 0 {
			out.WriteString(p.Sep)
		}
		out.WriteString(val)
	}
	return out.String(), true
}

func isDateLayoutSep(b byte) bool {
	return b == '-' || b == '.' || b == '_' || b == ' '
}
