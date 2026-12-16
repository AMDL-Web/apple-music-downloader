package outputrule

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const (
	maxRegexPatternBytes = 256
	// Apply the same limit to each generated value, including chained replacements.
	maxValueBytes = 64 << 10
)

// OutputMetadata holds the text fields an output-stage processor may transform.
// Both path expansion and tag writing derive from this projection while leaving
// canonical catalog records untouched.
type OutputMetadata struct {
	Artists, AlbumArtists []string
	AlbumID, ReleaseDate  string
	// Join rules change display credits only, preserving Apple sort and performer tags.
	ArtistSort, AlbumArtistSort string
	Title                       string
	Artist                      string
	Album                       string
	AlbumArtist                 string
	Genre                       string
}

// A rewritten credit no longer corresponds to the individual names. Drop the
// list from this projection so a later join cannot undo the edit. Conditions
// and multi-value tags still have the original credits.
func rewriteCredit(display, sort *string, credits *[]string, value string) {
	if value != *display {
		*display, *sort, *credits = value, value, nil
	}
}

// TagContext carries immutable source metadata and runtime audio facts for
// tags-stage processors.
type TagContext struct {
	BitDepth, SampleRate int
	Composer             string
	Raw                  OutputMetadata
	Transformed          OutputMetadata
	ReleaseDate          string
	TrackReleaseDate     string
	RecordLabel          string
	ISRC                 string
	UPC                  string
	Copyright            string
	Codec                string
	Quality              string
	ALACBroken           string
	ALACStatus           string
	ALACFrames           string
	ALACBad              string
	ALACFormat           string
}

// TagSet is the mutable tag view passed through tags-stage processors before
// container encoding (MP4 or FLAC) and disabled_tags filtering.
type TagSet struct {
	// Removed records explicit omissions for containers that preserve unspecified tags.
	Removed         []string
	Title           string
	Artist          string
	Album           string
	AlbumArtist     string
	Composer        string
	Genre           string
	Date            string
	Copyright       string
	Publisher       string
	TitleSort       string
	ArtistSort      string
	AlbumSort       string
	AlbumArtistSort string
	ComposerSort    string
	Custom          map[string]string
}

// Get reads a standard or custom tag value (case-insensitive for standard keys
// and custom keys).
func (t *TagSet) Get(key string) string {
	upper := strings.ToUpper(strings.TrimSpace(key))
	switch upper {
	case "TITLE":
		return t.Title
	case "ARTIST":
		return t.Artist
	case "ALBUM":
		return t.Album
	case "ALBUMARTIST":
		return t.AlbumArtist
	case "COMPOSER":
		return t.Composer
	case "GENRE":
		return t.Genre
	case "DATE":
		return t.Date
	case "COPYRIGHT":
		return t.Copyright
	case "PUBLISHER":
		return t.Publisher
	case "TITLESORT":
		return t.TitleSort
	case "ARTISTSORT":
		return t.ArtistSort
	case "ALBUMSORT":
		return t.AlbumSort
	case "ALBUMARTISTSORT":
		return t.AlbumArtistSort
	case "COMPOSERSORT":
		return t.ComposerSort
	}
	if t.Custom == nil {
		return ""
	}
	if v, ok := t.Custom[key]; ok {
		return v
	}
	for k, v := range t.Custom {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// Set writes a standard or custom tag value. Standard keys update their
// dedicated struct field; all other keys write into Custom.
func (t *TagSet) Set(key, value string) {
	trimmed := strings.TrimSpace(key)
	upper := strings.ToUpper(trimmed)
	switch upper {
	case "TITLE":
		t.Title = value
		return
	case "ARTIST":
		t.Artist = value
		return
	case "ALBUM":
		t.Album = value
		return
	case "ALBUMARTIST":
		t.AlbumArtist = value
		return
	case "COMPOSER":
		t.Composer = value
		return
	case "GENRE":
		t.Genre = value
		return
	case "DATE":
		t.Date = value
		return
	case "COPYRIGHT":
		t.Copyright = value
		return
	case "PUBLISHER":
		t.Publisher = value
		return
	case "TITLESORT":
		t.TitleSort = value
		return
	case "ARTISTSORT":
		t.ArtistSort = value
		return
	case "ALBUMSORT":
		t.AlbumSort = value
		return
	case "ALBUMARTISTSORT":
		t.AlbumArtistSort = value
		return
	case "COMPOSERSORT":
		t.ComposerSort = value
		return
	}
	// Canonicalize standard custom tag keys so disabled_tags filtering and
	// round-tripping stay consistent across MP4 and FLAC regardless of input case.
	switch upper {
	case "ISRC", "UPC", "LABEL", "RELEASETIME", "PERFORMER":
		trimmed = upper
	}
	if t.Custom == nil {
		t.Custom = map[string]string{}
	}
	// Replace any case-folded duplicate so custom tags never accumulate two
	// spellings of the same key.
	for k := range t.Custom {
		if k != trimmed && strings.EqualFold(k, trimmed) {
			delete(t.Custom, k)
		}
	}
	if value == "" {
		delete(t.Custom, trimmed)
		return
	}
	t.Custom[trimmed] = value
}

type compiledProcessor struct {
	stage        Stage
	affectsPaths bool
	affectsAlbum bool
	affectsTags  bool
	match        predicate
	applyOutput  func(meta *OutputMetadata, raw OutputMetadata, forPaths bool)
	applyTags    func(tags *TagSet, ctx TagContext)
}

// Values come from a template or a matched portion of the current text.
// The destination alone determines the stage and the fields that are updated.
type valueFunc func(string, OutputMetadata, TagContext) (string, bool)

func compileValue(p map[string]string, evaluate valueFunc) (compiledProcessor, error) {
	field := p["field"]
	if field == FieldTag {
		key, mode := strings.TrimSpace(p["tag_key"]), p["mode"]
		useOriginal := p["on_empty"] == "original"
		return compiledProcessor{stage: StageTags, affectsTags: true, applyTags: func(tags *TagSet, ctx TagContext) {
			existing := tags.Get(key)
			if mode == "if_empty" && existing != "" {
				return
			}
			if useOriginal && strings.TrimSpace(existing) == "" {
				initial := ctx.Tags(ctx.TrackReleaseDate)
				existing = initial.Get(key)
			}
			current := OutputMetadata{Album: tags.Album, Artist: tags.Artist, AlbumArtist: tags.AlbumArtist, Title: tags.Title, Genre: tags.Genre}
			ctx.ReleaseDate, ctx.TrackReleaseDate = tags.Date, tags.Get("RELEASETIME")
			ctx.Copyright = tags.Copyright
			ctx.RecordLabel, ctx.ISRC, ctx.UPC = tags.Get("LABEL"), tags.Get("ISRC"), tags.Get("UPC")
			value, ok := evaluate(existing, current, ctx)
			if !ok || value == "" {
				return
			}
			if mode == "append" && existing != "" {
				if len(existing)+2+len(value) > maxValueBytes || containsSemicolonToken(existing, value) {
					return
				}
				value = existing + "; " + value
			}
			tags.Set(key, value)
		}}, nil
	}
	paths, tags := p["apply_to"] != ApplyTags && field != "genre", p["apply_to"] != ApplyPaths
	if !paths && !tags {
		return compiledProcessor{}, fmt.Errorf("apply_to: genre is only available in tags")
	}
	return compiledProcessor{stage: StageOutput, affectsPaths: paths, affectsTags: tags, affectsAlbum: paths && (field == "album" || field == "album_artist"),
		applyOutput: func(m *OutputMetadata, raw OutputMetadata, forPaths bool) {
			if forPaths && !paths || !forPaths && !tags {
				return
			}
			var dst *string
			switch field {
			case "album":
				dst = &m.Album
			case "title":
				dst = &m.Title
			case "artist":
				dst = &m.Artist
			case "album_artist":
				dst = &m.AlbumArtist
			case "genre":
				dst = &m.Genre
			}
			value, ok := evaluate(*dst, *m, TagContext{Raw: raw})
			if !ok || (value == "" && field != "genre") {
				return
			}
			switch field {
			case "artist":
				rewriteCredit(dst, &m.ArtistSort, &m.Artists, value)
			case "album_artist":
				rewriteCredit(dst, &m.AlbumArtistSort, &m.AlbumArtists, value)
			default:
				*dst = value
			}
		}}, nil
}

func compileSet(p map[string]string) (compiledProcessor, error) {
	tpl, err := parseTemplate(p["template"], p["field"] != FieldTag)
	if err != nil {
		return compiledProcessor{}, fmt.Errorf("template: %w", err)
	}
	if (Action{Processor: ProcessorSet, Params: p}).AffectsAlbumFolder() {
		for _, part := range tpl {
			if trackOnly(strings.TrimSuffix(part.field, "_raw")) {
				return compiledProcessor{}, fmt.Errorf("template: {%s} varies by track and cannot name an album folder", part.field)
			}
		}
	}
	return compileValue(p, func(_ string, m OutputMetadata, ctx TagContext) (string, bool) {
		value := tpl.expand(m, ctx)
		return value, value != ""
	})
}

func compileTextReplace(p map[string]string) (compiledProcessor, error) {
	mode, pattern, replacement := p["match_mode"], p["pattern"], p["replacement"]
	if len(replacement) > 4096 {
		return compiledProcessor{}, fmt.Errorf("replacement: must be at most 4096 bytes")
	}
	var re *regexp.Regexp
	if mode == "regex" {
		if len(pattern) > maxRegexPatternBytes {
			return compiledProcessor{}, fmt.Errorf("pattern: must be at most %d bytes", maxRegexPatternBytes)
		}
		var err error
		re, err = regexp.Compile(pattern)
		if err != nil {
			return compiledProcessor{}, fmt.Errorf("pattern: invalid regular expression: %w", err)
		}
	}
	return compileValue(p, func(val string, _ OutputMetadata, _ TagContext) (string, bool) {
		if val == "" || len(val) > maxValueBytes {
			return "", false
		}
		var next string
		switch mode {
		case "suffix":
			if !strings.HasSuffix(val, pattern) {
				return "", false
			}
			next = val[:len(val)-len(pattern)] + replacement
		case "prefix":
			if !strings.HasPrefix(val, pattern) {
				return "", false
			}
			next = replacement + val[len(pattern):]
		case "literal":
			count := strings.Count(val, pattern)
			if growth := len(replacement) - len(pattern); count == 0 || growth > 0 && count > (maxValueBytes-len(val))/growth {
				return "", false
			}
			next = strings.ReplaceAll(val, pattern, replacement)
		case "regex":
			if !re.MatchString(val) {
				return "", false
			}
			next = boundedRegexReplace(re, val, replacement)
		}
		if len(next) > maxValueBytes {
			return "", false
		}
		if next != val {
			next = strings.TrimSpace(next)
		}
		return next, true
	})
}

// Stop expanding before a series of replacements can multiply a field
// without bound. For deletion the result cannot exceed the input size.
func boundedRegexReplace(re *regexp.Regexp, val, replacement string) string {
	if replacement == "" {
		return re.ReplaceAllString(val, "")
	}
	var matches [][]int
	if strings.Contains(replacement, "$") {
		matches = re.FindAllStringSubmatchIndex(val, -1)
	} else {
		matches = re.FindAllStringIndex(val, -1)
	}
	if len(matches) == 0 {
		return val
	}
	var out []byte
	last := 0
	for _, m := range matches {
		out = append(out, val[last:m[0]]...)
		out = re.ExpandString(out, replacement, val, m)
		if len(out) > maxValueBytes {
			return val
		}
		last = m[1]
	}
	return string(append(out, val[last:]...))
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func containsSemicolonToken(existing, val string) bool {
	for _, part := range strings.Split(existing, ";") {
		if strings.TrimSpace(part) == val {
			return true
		}
	}
	return false
}

// managedTagKeys are container-structural, multi-valued, or diagnostic keys
// owned directly by AMDL's MP4/FLAC writers and therefore not writable as
// text tags by any rule action.
var managedTagKeys = map[string]bool{
	"TRACKNUMBER":     true,
	"TRACKTOTAL":      true,
	"TOTALTRACKS":     true,
	"DISCNUMBER":      true,
	"DISCTOTAL":       true,
	"TOTALDISCS":      true,
	"ALACBROKEN":      true,
	"LYRICS":          true,
	"UNSYNCEDLYRICS":  true,
	"ARTISTS":         true,
	"ALBUMARTISTS":    true,
	"MEDIA_TYPE":      true,
	"COMPILATION":     true,
	"EXPLICIT":        true,
	"ITUNESADVISORY":  true,
	"ITUNESALBUMID":   true,
	"ITUNESARTISTID":  true,
	"ITUNESCATALOGID": true,
	"ALBUMID":         true,
	"SONGID":          true,
	"ARTISTID":        true,
}

func validateTagKey(key string) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("cannot be empty")
	}
	if len(key) > 64 {
		return fmt.Errorf("must be at most 64 characters")
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == ' '
		if !ok {
			return fmt.Errorf("contains invalid character %q; use letters, digits, spaces, _ or -", c)
		}
	}
	upper := strings.ToUpper(strings.TrimSpace(key))
	if managedTagKeys[upper] || strings.HasPrefix(upper, "REPLAYGAIN_") {
		return fmt.Errorf("%q is managed directly by the container writer; use a custom key (e.g. ROONTRACKTAG or ORIGINALDATE) or a standard text tag", key)
	}
	return nil
}

func parseMultiChoice(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		v := strings.TrimSpace(part)
		if v == "" || slices.Contains(out, v) {
			continue
		}
		out = append(out, v)
	}
	return out
}
