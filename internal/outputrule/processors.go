package outputrule

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"golang.org/x/text/width"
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
	Genres, AudioTraits   []string
	AlbumID, ReleaseDate  string
	ContentRating         string
	IsCompilation         bool
	AppleDigitalMaster    bool
	HasLyrics             bool
	AlbumTrackCount       int
	TrackNumber           int
	TrackCount            int
	DiscNumber            int
	DiscCount             int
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
	trimmed := strings.TrimSpace(key)
	upper := strings.ToUpper(trimmed)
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
	if v, ok := t.Custom[trimmed]; ok {
		return v
	}
	for k, v := range t.Custom {
		if strings.EqualFold(k, trimmed) {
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

// Use separate views of the original metadata, the current output fields
// and the live tag set. Only final tag actions have the last view.
type valueContext struct {
	source  TagContext
	current OutputMetadata
	tags    *TagSet
}

type valueFunc func(string, valueContext) (string, bool)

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
			value, ok := evaluate(existing, valueContext{source: ctx, current: current, tags: tags})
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
			value, ok := evaluate(*dst, valueContext{source: TagContext{Raw: raw}, current: *m})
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

func compileSet(p map[string]string, _ map[string]string) (compiledProcessor, error) {
	target := Action{Processor: ProcessorSet, Params: p}
	tpl, err := parseTemplate(p["template"], target)
	if err != nil {
		return compiledProcessor{}, fmt.Errorf("template: %w", err)
	}
	return compileValue(p, func(_ string, ctx valueContext) (string, bool) {
		value := tpl.expand(ctx)
		return value, value != ""
	})
}

func compileTextReplace(p map[string]string, _ map[string]string) (compiledProcessor, error) {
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
	return compileValue(p, func(val string, _ valueContext) (string, bool) {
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
			var matched bool
			next, matched = boundedRegexReplace(re, val, replacement)
			if !matched {
				return "", false
			}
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
func boundedRegexReplace(re *regexp.Regexp, val, replacement string) (string, bool) {
	if replacement == "" {
		next := re.ReplaceAllString(val, "")
		return next, next != val || re.MatchString(val)
	}
	var matches [][]int
	if strings.Contains(replacement, "$") {
		matches = re.FindAllStringSubmatchIndex(val, -1)
	} else {
		matches = re.FindAllStringIndex(val, -1)
	}
	if len(matches) == 0 {
		return "", false
	}
	var out []byte
	last := 0
	for _, m := range matches {
		if m[0]-last > maxValueBytes-len(out) {
			return "", false
		}
		out = append(out, val[last:m[0]]...)
		var ok bool
		out, ok = appendBoundedExpandString(out, re, replacement, val, m, maxValueBytes)
		if !ok {
			return "", false
		}
		last = m[1]
	}
	if len(val)-last > maxValueBytes-len(out) {
		return "", false
	}
	return string(append(out, val[last:]...)), true
}

func compileExtract(p map[string]string, _ map[string]string) (compiledProcessor, error) {
	from := strings.TrimSpace(p["from"])
	if err := validateFieldRef(from, Action{Processor: ProcessorExtract, Params: p}); err != nil {
		return compiledProcessor{}, fmt.Errorf("from: %w", err)
	}
	pattern := p["pattern"]
	if len(pattern) > maxRegexPatternBytes {
		return compiledProcessor{}, fmt.Errorf("pattern: must be at most %d bytes", maxRegexPatternBytes)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return compiledProcessor{}, fmt.Errorf("pattern: invalid regular expression: %w", err)
	}
	output := p["output"]
	if len(output) > 4096 {
		return compiledProcessor{}, fmt.Errorf("output: must be at most 4096 bytes")
	}
	return compileValue(p, func(_ string, ctx valueContext) (string, bool) {
		src := ctx.read(from)
		if src == "" || len(src) > maxValueBytes {
			return "", false
		}
		m := re.FindStringSubmatchIndex(src)
		if m == nil {
			return "", false
		}
		expanded, ok := boundedExpandString(re, output, src, m, maxValueBytes)
		if !ok {
			return "", false
		}
		out := strings.TrimSpace(string(expanded))
		return out, out != ""
	})
}

// boundedExpandString matches regexp.ExpandString semantics while checking
// maxBytes before every append so malformed or repetitive templates cannot
// trigger unbounded intermediate allocations.
func boundedExpandString(re *regexp.Regexp, template, src string, match []int, maxBytes int) ([]byte, bool) {
	return appendBoundedExpandString(nil, re, template, src, match, maxBytes)
}

func appendBoundedExpandString(out []byte, re *regexp.Regexp, template, src string, match []int, maxBytes int) ([]byte, bool) {
	if len(out) > maxBytes {
		return nil, false
	}
	if !strings.Contains(template, "$") {
		if len(template) > maxBytes-len(out) {
			return nil, false
		}
		return append(out, template...), true
	}
	if out == nil {
		out = make([]byte, 0, min(len(template), maxBytes))
	}
	appendChunk := func(s string) bool {
		if len(s) > maxBytes-len(out) {
			return false
		}
		out = append(out, s...)
		return true
	}
	for len(template) > 0 {
		i := strings.IndexByte(template, '$')
		if i < 0 {
			if !appendChunk(template) {
				return nil, false
			}
			break
		}
		if i > 0 && !appendChunk(template[:i]) {
			return nil, false
		}
		if i+1 >= len(template) {
			if !appendChunk("$") {
				return nil, false
			}
			break
		}
		if template[i+1] == '$' {
			if !appendChunk("$") {
				return nil, false
			}
			template = template[i+2:]
			continue
		}
		name, num, rest, ok := extractExpandRef(template[i+1:])
		if !ok {
			if !appendChunk("$") {
				return nil, false
			}
			template = template[i+1:]
			continue
		}
		template = rest
		idx := num
		if idx < 0 {
			// Match Go stdlib regexp.Expand: duplicate named capture groups
			// pick the first group with matching name that participated in match.
			for j, subName := range re.SubexpNames() {
				if subName == name && 2*j+1 < len(match) && match[2*j] >= 0 {
					idx = j
					break
				}
			}
		}
		if idx >= 0 && 2*idx+1 < len(match) && match[2*idx] >= 0 {
			if !appendChunk(src[match[2*idx]:match[2*idx+1]]) {
				return nil, false
			}
		}
	}
	return out, true
}

// extractExpandRef mirrors Go stdlib regexp.extract (Unicode letter/digit/_
// identifiers and strict ${name} closing brace checks).
func extractExpandRef(str string) (name string, num int, rest string, ok bool) {
	if str == "" {
		return "", 0, "", false
	}
	brace := false
	if str[0] == '{' {
		brace = true
		str = str[1:]
	}
	i := 0
	for i < len(str) {
		r, size := utf8.DecodeRuneInString(str[i:])
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			break
		}
		i += size
	}
	if i == 0 {
		return "", 0, "", false
	}
	name = str[:i]
	if brace {
		if i >= len(str) || str[i] != '}' {
			return "", 0, "", false
		}
		i++
	}
	num = 0
	for j := 0; j < len(name); j++ {
		if name[j] < '0' || name[j] > '9' || num >= 1e8 {
			num = -1
			break
		}
		num = num*10 + int(name[j]-'0')
	}
	if name[0] == '0' && len(name) > 1 {
		num = -1
	}
	return name, num, str[i:], true
}

const maxMapEntries = 256

func compileMap(p map[string]string, entries map[string]string) (compiledProcessor, error) {
	if len(entries) == 0 || len(entries) > maxMapEntries {
		return compiledProcessor{}, fmt.Errorf("entries: expected 1 to %d mapping entries", maxMapEntries)
	}
	caseSensitive := p["case_sensitive"] != "false"
	lookup := make(map[string]string, len(entries))
	for k, v := range entries {
		if k == "" || len(k) > 4096 {
			return compiledProcessor{}, fmt.Errorf("entries: key %q must be 1 to 4096 bytes", k)
		}
		if v == "" || len(v) > 4096 {
			return compiledProcessor{}, fmt.Errorf("entries: value for %q must be 1 to 4096 bytes", k)
		}
		lk := k
		if !caseSensitive {
			lk = strings.ToLower(k)
			if _, dup := lookup[lk]; dup {
				return compiledProcessor{}, fmt.Errorf("entries: duplicate case-insensitive key %q", k)
			}
		}
		lookup[lk] = v
	}
	return compileValue(p, func(val string, _ valueContext) (string, bool) {
		if val == "" || len(val) > maxValueBytes {
			return "", false
		}
		key := val
		if !caseSensitive {
			key = strings.ToLower(val)
		}
		mapped, ok := lookup[key]
		if !ok || mapped == "" || len(mapped) > maxValueBytes {
			return "", false
		}
		return mapped, true
	})
}

func compileNormalize(p map[string]string, _ map[string]string) (compiledProcessor, error) {
	ops := parseMultiChoice(p["ops"])
	doNFC := slices.Contains(ops, "nfc")
	doWidth := slices.Contains(ops, "width")
	doSpace := slices.Contains(ops, "space")
	return compileValue(p, func(val string, _ valueContext) (string, bool) {
		if val == "" || len(val) > maxValueBytes {
			return "", false
		}
		next := val
		if doWidth {
			next = width.Fold.String(next)
		}
		if doNFC {
			next = norm.NFC.String(next)
		}
		if doSpace {
			next = collapseWhitespace(next)
		}
		if next == "" || next == val || len(next) > maxValueBytes {
			return "", false
		}
		return next, true
	})
}

func collapseWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return b.String()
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
