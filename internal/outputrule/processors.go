package outputrule

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const maxRegexPatternBytes = 256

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

var albumSuffixTokens = map[string]string{
	"single": " - Single",
	"ep":     " - EP",
}

func compileStripAlbumSuffix(params map[string]string) (compiledProcessor, error) {
	tokens := parseMultiChoice(params["suffixes"])
	if len(tokens) == 0 {
		return compiledProcessor{}, fmt.Errorf("select at least one suffix")
	}
	suffixes := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		lit, ok := albumSuffixTokens[tok]
		if !ok {
			return compiledProcessor{}, fmt.Errorf("unsupported suffix token %q", tok)
		}
		suffixes = append(suffixes, lit)
	}
	applyTo := params["apply_to"]
	affectsPaths := applyTo == ApplyBoth || applyTo == ApplyPaths
	affectsTags := applyTo == ApplyBoth || applyTo == ApplyTags
	return compiledProcessor{
		stage:        StageOutput,
		affectsPaths: affectsPaths,
		affectsAlbum: affectsPaths,
		affectsTags:  affectsTags,
		applyOutput: func(meta *OutputMetadata, _ OutputMetadata, forPaths bool) {
			if forPaths && !affectsPaths {
				return
			}
			if !forPaths && !affectsTags {
				return
			}
			meta.Album = stripExactSuffixes(meta.Album, suffixes)
		},
	}, nil
}

func stripExactSuffixes(s string, suffixes []string) string {
	cur := s
	for {
		changed := false
		for _, suffix := range suffixes {
			if strings.HasSuffix(cur, suffix) {
				next := strings.TrimRight(cur[:len(cur)-len(suffix)], " \t")
				if strings.TrimSpace(next) == "" {
					return s
				}
				cur = next
				changed = true
			}
		}
		if !changed {
			return cur
		}
	}
}

func compileTextReplace(params map[string]string) (compiledProcessor, error) {
	field := params["field"]
	applyTo := params["apply_to"]
	mode := params["match_mode"]
	pattern := params["pattern"]
	replacement := params["replacement"]

	if pattern == "" {
		return compiledProcessor{}, fmt.Errorf("Pattern is required")
	}
	var re *regexp.Regexp
	if mode == "regex" {
		if len(pattern) > maxRegexPatternBytes {
			return compiledProcessor{}, fmt.Errorf("Pattern must be at most %d bytes", maxRegexPatternBytes)
		}
		var err error
		re, err = regexp.Compile(pattern)
		if err != nil {
			return compiledProcessor{}, fmt.Errorf("invalid regular expression: %w", err)
		}
	}
	fieldCanAffectPaths := field != "genre"
	affectsPaths := fieldCanAffectPaths && (applyTo == ApplyBoth || applyTo == ApplyPaths)
	affectsTags := applyTo == ApplyBoth || applyTo == ApplyTags

	transform := func(val string) string {
		if val == "" {
			return val
		}
		var next string
		switch mode {
		case "suffix":
			if !strings.HasSuffix(val, pattern) {
				return val
			}
			next = val[:len(val)-len(pattern)] + replacement
		case "prefix":
			if !strings.HasPrefix(val, pattern) {
				return val
			}
			next = replacement + val[len(pattern):]
		case "literal":
			next = strings.ReplaceAll(val, pattern, replacement)
		case "regex":
			next = re.ReplaceAllString(val, replacement)
		default:
			return val
		}
		next = strings.TrimSpace(next)
		// Never wipe a required core metadata/path field down to empty.
		if next == "" && field != "genre" {
			return val
		}
		return next
	}

	return compiledProcessor{
		stage:        StageOutput,
		affectsPaths: affectsPaths,
		affectsAlbum: affectsPaths && (field == "album" || field == "album_artist"),
		affectsTags:  affectsTags,
		applyOutput: func(meta *OutputMetadata, _ OutputMetadata, forPaths bool) {
			if forPaths && !affectsPaths {
				return
			}
			if !forPaths && !affectsTags {
				return
			}
			switch field {
			case "album":
				meta.Album = transform(meta.Album)
			case "title":
				meta.Title = transform(meta.Title)
			case "artist":
				rewriteCredit(&meta.Artist, &meta.ArtistSort, &meta.Artists, transform(meta.Artist))
			case "album_artist":
				rewriteCredit(&meta.AlbumArtist, &meta.AlbumArtistSort, &meta.AlbumArtists, transform(meta.AlbumArtist))
			case "genre":
				meta.Genre = transform(meta.Genre)
			}
		},
	}, nil
}

func compileFormatDateTag(params map[string]string) (compiledProcessor, error) {
	format := params["format"]
	return compiledProcessor{
		stage:       StageTags,
		affectsTags: true,
		applyTags: func(tags *TagSet, ctx TagContext) {
			src := strings.TrimSpace(tags.Date)
			if src == "" {
				src = strings.TrimSpace(ctx.ReleaseDate)
			}
			if formatted, ok := formatDateValue(src, format); ok {
				tags.Date = formatted
			}
		},
	}, nil
}

func formatDateValue(raw, format string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if len(raw) < 4 || !isDigits(raw[:4]) {
		return "", false
	}
	switch format {
	case "YYYY":
		return raw[:4], true
	case "YYYY-MM":
		if len(raw) >= 7 && raw[4] == '-' && isDigits(raw[5:7]) {
			return raw[:7], true
		}
		return raw[:4], true
	case "YYYY-MM-DD":
		if len(raw) >= 10 && raw[4] == '-' && isDigits(raw[5:7]) && raw[7] == '-' && isDigits(raw[8:10]) {
			return raw[:10], true
		}
		if len(raw) >= 7 && raw[4] == '-' && isDigits(raw[5:7]) {
			return raw[:7], true
		}
		return raw[:4], true
	default:
		return "", false
	}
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

func compileTagOnALACDamage(params map[string]string) (compiledProcessor, error) {
	key := strings.TrimSpace(params["tag_key"])
	if err := validateTagKey(key); err != nil {
		return compiledProcessor{}, fmt.Errorf("Tag key: %w", err)
	}
	valueTpl := strings.TrimSpace(params["value"])
	if valueTpl == "" {
		return compiledProcessor{}, fmt.Errorf("Value is required")
	}
	mode := params["mode"]
	return compiledProcessor{
		stage:       StageTags,
		affectsTags: true,
		applyTags: func(tags *TagSet, ctx TagContext) {
			if ctx.ALACStatus != "damaged" && strings.TrimSpace(ctx.ALACBroken) == "" {
				return
			}
			val := expandALACValue(valueTpl, ctx)
			if val == "" {
				return
			}
			if mode == "append" {
				if existing := strings.TrimSpace(tags.Get(key)); existing != "" {
					if !containsSemicolonToken(existing, val) {
						tags.Set(key, existing+"; "+val)
					}
					return
				}
			}
			tags.Set(key, val)
		},
	}, nil
}

func expandALACValue(tpl string, ctx TagContext) string {
	status := ctx.ALACStatus
	if status == "" {
		status = "damaged"
	}
	repl := strings.NewReplacer(
		"{status}", status,
		"{frames}", ctx.ALACFrames,
		"{bad_frames}", ctx.ALACBad,
		"{format}", ctx.ALACFormat,
		"{raw}", ctx.ALACBroken,
	)
	return strings.TrimSpace(repl.Replace(tpl))
}

func containsSemicolonToken(existing, val string) bool {
	for _, part := range strings.Split(existing, ";") {
		if strings.TrimSpace(part) == val {
			return true
		}
	}
	return false
}

func compileMapTag(params map[string]string) (compiledProcessor, error) {
	source := params["source"]
	staticVal := strings.TrimSpace(params["static_value"])
	targetKey := strings.TrimSpace(params["target_key"])
	overwrite := params["overwrite"]

	if err := validateTagKey(targetKey); err != nil {
		return compiledProcessor{}, fmt.Errorf("Target tag key: %w", err)
	}
	if source == "static" && staticVal == "" {
		return compiledProcessor{}, fmt.Errorf("Static value is required when source is static")
	}
	return compiledProcessor{
		stage:       StageTags,
		affectsTags: true,
		applyTags: func(tags *TagSet, ctx TagContext) {
			val := resolveMapSource(source, staticVal, tags, ctx)
			if strings.TrimSpace(val) == "" {
				return
			}
			if overwrite == "if_empty" && strings.TrimSpace(tags.Get(targetKey)) != "" {
				return
			}
			tags.Set(targetKey, val)
		},
	}, nil
}

func resolveMapSource(source, staticVal string, tags *TagSet, ctx TagContext) string {
	switch source {
	case "static":
		return staticVal
	case "album_raw":
		return ctx.Raw.Album
	case "album":
		if tags.Album != "" {
			return tags.Album
		}
		return ctx.Transformed.Album
	case "title":
		if tags.Title != "" {
			return tags.Title
		}
		return ctx.Transformed.Title
	case "artist":
		if tags.Artist != "" {
			return tags.Artist
		}
		return ctx.Transformed.Artist
	case "album_artist":
		if tags.AlbumArtist != "" {
			return tags.AlbumArtist
		}
		return ctx.Transformed.AlbumArtist
	case "genre":
		if tags.Genre != "" {
			return tags.Genre
		}
		return ctx.Transformed.Genre
	case "date":
		return tags.Date
	case "release_time":
		if v := tags.Get("RELEASETIME"); v != "" {
			return v
		}
		return ctx.ReleaseDate
	case "label":
		if v := tags.Get("LABEL"); v != "" {
			return v
		}
		return ctx.RecordLabel
	case "isrc":
		if v := tags.Get("ISRC"); v != "" {
			return v
		}
		return ctx.ISRC
	case "upc":
		if v := tags.Get("UPC"); v != "" {
			return v
		}
		return ctx.UPC
	case "copyright":
		if tags.Copyright != "" {
			return tags.Copyright
		}
		return ctx.Copyright
	case "codec":
		return ctx.Codec
	case "quality":
		return ctx.Quality
	case "alac_broken":
		return ctx.ALACBroken
	default:
		return ""
	}
}

// managedTagKeys are container-structural, multi-valued, or diagnostic keys
// owned directly by AMDL's MP4/FLAC writers and therefore not writable as
// arbitrary custom string tags via map_tag or tag_on_alac_damage.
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
