package outputrule

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The same vocabulary drives both clients and the server-side compiler.
// Conditions always inspect the source, independent of rule order or scope.
var (
	outputFields    = []string{"album", "title", "artist", "album_artist", "genre", "release_year", "release_date", "album_id", "artist_count", "album_artist_count"}
	ConditionFields = append(slices.Clone(outputFields), "codec", "quality", "alac_broken", "alac_status", "bad_frames", "bit_depth", "sample_rate", "label", "isrc", "upc", "composer")
	ConditionOps    = []string{"eq", "ne", "contains", "prefix", "suffix", "regex", "empty", "not_empty", "gt", "lt"}
	rawFields       = []string{"album_raw", "title_raw", "artist_raw", "album_artist_raw", "genre_raw"}
	TemplateFields  = slices.Concat(ConditionFields, rawFields, []string{"alac_frames", "alac_format", "copyright", "date", "release_time"})
	OutputFields    = slices.Concat(outputFields, rawFields)
	TrackFields     = []string{"artist", "artist_count", "title", "genre"}
)

func number(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func fieldValue(key string, current OutputMetadata, ctx TagContext) string {
	raw := ctx.Raw
	if strings.HasSuffix(key, "_raw") {
		current = raw
		key = strings.TrimSuffix(key, "_raw")
	}
	switch key {
	case "title":
		return current.Title
	case "artist":
		return current.Artist
	case "album":
		return current.Album
	case "album_artist":
		return current.AlbumArtist
	case "genre":
		return current.Genre
	case "release_year":
		v := strings.TrimSpace(raw.ReleaseDate)
		if len(v) >= 4 && isDigits(v[:4]) {
			return v[:4]
		}
		return ""
	case "release_date":
		return raw.ReleaseDate
	case "album_id":
		return raw.AlbumID
	case "artist_count":
		return number(len(raw.Artists))
	case "album_artist_count":
		return number(len(raw.AlbumArtists))
	case "codec":
		return ctx.Codec
	case "quality":
		return ctx.Quality
	case "alac_broken":
		return ctx.ALACBroken
	case "alac_status":
		if ctx.ALACStatus == "" && ctx.ALACBroken != "" {
			return "damaged"
		}
		return ctx.ALACStatus
	case "alac_frames":
		return ctx.ALACFrames
	case "alac_format":
		return ctx.ALACFormat
	case "copyright":
		return ctx.Copyright
	case "date":
		return ctx.ReleaseDate
	case "release_time":
		return ctx.TrackReleaseDate
	case "bad_frames":
		return ctx.ALACBad
	case "bit_depth":
		return number(ctx.BitDepth)
	case "sample_rate":
		return number(ctx.SampleRate)
	case "label":
		return ctx.RecordLabel
	case "isrc":
		return ctx.ISRC
	case "upc":
		return ctx.UPC
	case "composer":
		return ctx.Composer
	}
	return ""
}

type predicate func(TagContext) bool

func compileConditions(mode string, conditions []Condition) (predicate, error) {
	if mode != "" && mode != "all" && mode != "any" {
		return nil, fmt.Errorf("/match: expected all or any")
	}
	if len(conditions) == 0 {
		return nil, nil
	}
	if len(conditions) > 32 {
		return nil, fmt.Errorf("/conditions: at most 32 conditions")
	}
	checks := make([]predicate, 0, len(conditions))
	for i, c := range conditions {
		if !slices.Contains(ConditionFields, c.Field) || !slices.Contains(ConditionOps, c.Op) {
			return nil, fmt.Errorf("/conditions/%d: unknown field or operator (%s %s)", i, c.Field, c.Op)
		}
		var re *regexp.Regexp
		var n int64
		var err error
		if c.Op != "empty" && c.Op != "not_empty" && c.Value == "" {
			return nil, fmt.Errorf("/conditions/%d/value: enter a value", i)
		}
		switch c.Op {
		case "regex":
			if len(c.Value) > maxRegexPatternBytes {
				return nil, fmt.Errorf("/conditions/%d/value: pattern exceeds %d bytes", i, maxRegexPatternBytes)
			}
			re, err = regexp.Compile(c.Value)
		case "gt", "lt":
			n, err = strconv.ParseInt(c.Value, 10, 64)
		}
		if err != nil {
			return nil, fmt.Errorf("/conditions/%d/value: %w", i, err)
		}
		checks = append(checks, func(ctx TagContext) bool {
			v := fieldValue(c.Field, ctx.Raw, ctx)
			if c.Op == "empty" {
				return v == ""
			}
			if v == "" {
				return false
			}
			switch c.Op {
			case "not_empty":
				return true
			case "eq":
				return v == c.Value
			case "ne":
				return v != c.Value
			case "contains":
				return strings.Contains(v, c.Value)
			case "prefix":
				return strings.HasPrefix(v, c.Value)
			case "suffix":
				return strings.HasSuffix(v, c.Value)
			case "regex":
				return re.MatchString(v)
			default:
				actual, err := strconv.ParseInt(v, 10, 64)
				return err == nil && (c.Op == "gt" && actual > n || c.Op == "lt" && actual < n)
			}
		})
	}
	anyMatch := mode == "any"
	return func(ctx TagContext) bool {
		for _, check := range checks {
			if check(ctx) == anyMatch {
				return anyMatch
			}
		}
		return !anyMatch
	}, nil
}

type segment struct {
	literal, field string
	guard          bool
}
type valueTemplate []segment

func parseTemplate(text string, output bool) (valueTemplate, error) {
	if len(text) > 4096 {
		return nil, fmt.Errorf("template exceeds 4096 bytes")
	}
	var parts valueTemplate
	for text != "" {
		i := strings.IndexAny(text, "{}")
		if i < 0 {
			parts = append(parts, segment{literal: text})
			break
		}
		if i > 0 {
			parts = append(parts, segment{literal: text[:i]})
			text = text[i:]
		}
		if strings.HasPrefix(text, "{{") || strings.HasPrefix(text, "}}") {
			parts = append(parts, segment{literal: text[:1]})
			text = text[2:]
			continue
		}
		if text[0] == '}' {
			return nil, fmt.Errorf("unmatched } in template")
		}
		key, tail, ok := strings.Cut(text[1:], "}")
		key, guard := strings.CutPrefix(key, "?")
		if !ok || !slices.Contains(TemplateFields, key) {
			return nil, fmt.Errorf("unknown or unclosed template field %q", key)
		}
		if output && !IsOutputField(key) {
			return nil, fmt.Errorf("{%s} is available only when writing tags", key)
		}
		parts = append(parts, segment{field: key, guard: guard})
		text = tail
	}
	return parts, nil
}

// Skip the action when any input is missing. Never materialize dangling
// punctuation, invented defaults or recursively expand metadata as a template.
func (t valueTemplate) expand(current OutputMetadata, ctx TagContext) string {
	var b strings.Builder
	for _, part := range t {
		if b.Len()+len(part.literal) > maxValueBytes {
			return ""
		}
		b.WriteString(part.literal)
		if part.field != "" {
			v := fieldValue(part.field, current, ctx)
			if v == "" || b.Len()+len(v) > maxValueBytes {
				return ""
			}
			if !part.guard {
				b.WriteString(v)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// Joining list items preserves their boundaries. In-place joins only change
// display text and leave the sort key and original multi-value tags intact.
func compileJoin(p map[string]string) (compiledProcessor, error) {
	sep := p["separator"]
	named := p["field"] == FieldTag
	if len(sep) > 32 || strings.ContainsFunc(sep, func(r rune) bool { return r < 0x20 || r == 0x7f || !named && strings.ContainsRune(`/\<>:"|?*`, r) }) {
		return compiledProcessor{}, fmt.Errorf("separator: use at most 32 bytes and no control characters or reserved filename characters in output fields")
	}
	join := func(items []string) string {
		if len(items) == 0 {
			return ""
		}
		size := 0
		for i, v := range items {
			size += len(v)
			if i > 0 {
				size += len(sep)
			}
			if size > maxValueBytes {
				return ""
			}
		}
		return strings.Join(items, sep)
	}
	if named {
		source := p["source"]
		return compileValue(p, func(_ string, _ OutputMetadata, ctx TagContext) (string, bool) {
			items := ctx.Raw.Artists
			if source == "album_artist" {
				items = ctx.Raw.AlbumArtists
			}
			v := join(items)
			return v, v != ""
		})
	}
	targets := parseMultiChoice(p["targets"])
	song, album := slices.Contains(targets, "artist"), slices.Contains(targets, "album_artist")
	paths, tags := p["apply_to"] != ApplyTags, p["apply_to"] != ApplyPaths
	return compiledProcessor{stage: StageOutput, affectsPaths: paths, affectsAlbum: paths && album, affectsTags: tags,
		applyOutput: func(m *OutputMetadata, _ OutputMetadata, forPaths bool) {
			if forPaths && !paths || !forPaths && !tags {
				return
			}
			if song && len(m.Artists) > 1 {
				if v := join(m.Artists); v != "" {
					m.Artist = v
				}
			}
			if album && len(m.AlbumArtists) > 1 {
				if v := join(m.AlbumArtists); v != "" {
					m.AlbumArtist = v
				}
			}
		}}, nil
}

func trackOnly(field string) bool { return slices.Contains(TrackFields, field) }

func compileRemoveTag(p map[string]string) (compiledProcessor, error) {
	key := strings.TrimSpace(p["tag_key"])
	return compiledProcessor{stage: StageTags, affectsTags: true, applyTags: func(t *TagSet, _ TagContext) {
		t.Set(key, "")
		t.Removed = append(t.Removed, strings.ToUpper(key))
	}}, nil
}

// IsOutputField reports whether a template value is available before verification.
func IsOutputField(key string) bool {
	return slices.Contains(OutputFields, key)
}
