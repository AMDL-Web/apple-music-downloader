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
	if len(v) > limit {
		v = strings.TrimRightFunc(TrimBytes(v, limit), isDotOrSpace)
	}
	if v == "" {
		return "_"
	}
	return v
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
			cleanSuffix := Clean(albumFolderSuffix)
			if strings.HasPrefix(albumFolderSuffix, " ") {
				cleanSuffix = " " + cleanSuffix
			}
			folders = append(folders, CleanCapped(expanded, MaxSegmentBytes-len(cleanSuffix))+cleanSuffix)
			continue
		}
		folders = append(folders, Clean(expanded))
	}
	return folders
}
