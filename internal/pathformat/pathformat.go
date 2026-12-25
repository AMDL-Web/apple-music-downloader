// Package pathformat shares path template expansion and filename rules between
// the downloader and the desktop preview, including WebAssembly builds.
package pathformat

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"amdl/internal/config"
)

var invalidPathChars = regexp.MustCompile(`[\/\\<>:"|?*]`)
var templateVariablePattern = regexp.MustCompile(`\{([A-Za-z]+)(:([^}]*))?\}`)

// MaxSegmentBytes caps one cleaned path segment. 255 bytes is the per-name
// limit of every filesystem the downloads root realistically lives on; the
// remaining 15 bytes hold ".m4a", a ".ttml" sidecar extension and most of the
// staging suffix (stagingPrefix trims the rest).
const MaxSegmentBytes = 240

// Clean cleans one path segment: reserved characters become "_", dots and
// whitespace go from both ends (a leading dot would hide the file, a trailing
// one or a trailing space breaks Windows and SMB clients), and the result is
// capped at MaxSegmentBytes on a rune boundary. Output names depend on every
// rule here.
func Clean(v string) string { return CleanCapped(v, MaxSegmentBytes) }

// CleanCapped is Clean with a byte cap of limit instead of
// MaxSegmentBytes, for a segment something is appended to afterwards.
func CleanCapped(v string, limit int) string {
	v = invalidPathChars.ReplaceAllString(v, "_")
	v = strings.TrimFunc(v, isDotOrSpace)
	v = replaceControlBytes(v)
	if len(v) > limit {
		v = strings.TrimRightFunc(TrimBytes(v, limit), isDotOrSpace)
	}
	if v == "" {
		return "_"
	}
	if isWindowsReservedName(v) {
		return escapeWindowsReservedName(v, limit)
	}
	return v
}

func isWindowsReservedName(s string) bool {
	stem, _, _ := strings.Cut(s, ".")
	stem = strings.TrimRightFunc(stem, unicode.IsSpace)
	if len(stem) == 3 {
		return strings.EqualFold(stem, "CON") ||
			strings.EqualFold(stem, "PRN") ||
			strings.EqualFold(stem, "AUX") ||
			strings.EqualFold(stem, "NUL")
	}
	if len(stem) < 4 {
		return false
	}
	if !strings.EqualFold(stem[:3], "COM") && !strings.EqualFold(stem[:3], "LPT") {
		return false
	}
	r, size := utf8.DecodeRuneInString(stem[3:])
	if 3+size != len(stem) {
		return false
	}
	return (r >= '1' && r <= '9') || r == '¹' || r == '²' || r == '³'
}

func escapeWindowsReservedName(v string, limit int) string {
	if limit <= 1 {
		return "_"
	}
	if len(v)+1 <= limit {
		return "_" + v
	}
	trimmed := strings.TrimRightFunc(TrimBytes(v, limit-1), isDotOrSpace)
	return "_" + trimmed
}

func replaceControlBytes(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] < 0x20 || b[j] == 0x7f {
					b[j] = '_'
				}
			}
			return string(b)
		}
	}
	return s
}

func isDotOrSpace(r rune) bool { return r == '.' || unicode.IsSpace(r) }

// TrimBytes caps a UTF-8 string without splitting a rune.
func TrimBytes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// References reports whether a segment uses one of the given variables.
func References(segment string, names ...string) bool {
	for _, match := range templateVariablePattern.FindAllStringSubmatch(segment, -1) {
		if match[2] != "" && !validTemplateSpec(match[1], match[3]) {
			continue
		}
		for _, name := range names {
			if match[1] == name {
				return true
			}
		}
	}
	return false
}

func validTemplateSpec(name, spec string) bool {
	if name == "ReleaseDate" {
		return config.ValidReleaseDateLayout(spec)
	}
	return spec == "02d"
}

// Expand resolves one template segment, preserving unrecognized tokens.
func Expand(pattern string, lookup func(string) (string, bool)) string {
	return templateVariablePattern.ReplaceAllStringFunc(pattern, func(match string) string {
		parts := templateVariablePattern.FindStringSubmatch(match)
		if len(parts) != 4 {
			return match
		}
		value, ok := lookup(parts[1])
		if !ok {
			return match
		}
		if parts[2] == "" {
			return value
		}
		if parts[1] == "ReleaseDate" {
			formatted, ok := config.FormatReleaseDate(value, parts[3])
			if !ok {
				return match
			}
			return formatted
		}
		if parts[3] == "02d" {
			return fmt.Sprintf("%02d", atoi(value))
		}
		return match
	})
}

func atoi(v string) int {
	i, _ := strconv.Atoi(v)
	return i
}

// FoldPath normalizes a path into a Unicode-lowercased, forward-slash-cleaned
// key without trailing slashes so SQLite B-tree range lookups and in-memory
// album-directory claims agree across OSes and non-ASCII characters.
func FoldPath(p string) string {
	if p == "" {
		return ""
	}
	cleaned := path.Clean(strings.ReplaceAll(p, "\\", "/"))
	if cleaned == "." {
		return ""
	}
	return strings.ToLower(strings.TrimRight(cleaned, "/"))
}

// LibraryFolders applies the same cleaning, suffix placement and byte limits
// to the download and the rules preview.
func LibraryFolders(dirSegments []string, albumFolderSuffix string, lookup func(string) (string, bool)) []string {
	albumIdx := -1
	if albumFolderSuffix != "" {
		for i, segment := range dirSegments {
			if References(segment, "AlbumName", "AlbumId") {
				albumIdx = i
			}
		}
		if albumIdx < 0 && len(dirSegments) > 0 {
			albumIdx = len(dirSegments) - 1
		}
	}
	folders := make([]string, 0, len(dirSegments))
	for i, segment := range dirSegments {
		expanded := Expand(segment, lookup)
		if i == albumIdx && albumFolderSuffix != "" {
			hasLeadingSpace := strings.HasPrefix(albumFolderSuffix, " ")
			suffixCap := MaxSegmentBytes - 1
			if hasLeadingSpace {
				suffixCap--
			}
			cleanSuffix := CleanCapped(albumFolderSuffix, suffixCap)
			if hasLeadingSpace {
				cleanSuffix = " " + cleanSuffix
			}
			joined := CleanCapped(expanded, MaxSegmentBytes-len(cleanSuffix)) + cleanSuffix
			if isWindowsReservedName(joined) {
				joined = escapeWindowsReservedName(joined, MaxSegmentBytes)
			}
			folders = append(folders, joined)
			continue
		}
		folders = append(folders, Clean(expanded))
	}
	return folders
}
