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
	outputFields = []string{
		"album", "title", "artist", "album_artist", "genre", "release_year", "release_date", "album_id",
		"artist_count", "album_artist_count", "is_compilation", "album_track_count",
		"content_rating", "apple_digital_master", "has_lyrics",
		"track_number", "track_count", "disc_number", "disc_count", "genres", "audio_traits",
	}
	ConditionFields = append(slices.Clone(outputFields), "codec", "quality", "alac_broken", "alac_status", "bad_frames", "bit_depth", "sample_rate", "label", "isrc", "upc", "composer")
	ConditionOps    = []string{"eq", "ne", "in", "not_in", "contains", "prefix", "suffix", "regex", "empty", "not_empty", "gt", "ge", "lt", "le"}
	rawFields       = []string{"album_raw", "title_raw", "artist_raw", "album_artist_raw", "genre_raw"}
	TemplateFields  = slices.Concat(ConditionFields, rawFields, []string{"alac_frames", "alac_format", "copyright", "date", "release_time"})
	OutputFields    = slices.Concat(outputFields, rawFields)
	TrackFields     = []string{
		"artist", "artist_count", "title", "genre", "genres",
		"content_rating", "apple_digital_master", "has_lyrics",
		"track_number", "track_count", "disc_number", "disc_count", "audio_traits",
	}
	// ConditionFieldTypes classifies each condition field for validation and UI operator filtering.
	ConditionFieldTypes = map[string]string{
		"album": "text", "title": "text", "artist": "text", "album_artist": "text", "genre": "text",
		"release_year": "number", "release_date": "text", "album_id": "text",
		"artist_count": "number", "album_artist_count": "number",
		"is_compilation": "bool", "album_track_count": "number",
		"content_rating": "text", "apple_digital_master": "bool", "has_lyrics": "bool",
		"track_number": "number", "track_count": "number", "disc_number": "number", "disc_count": "number",
		"genres": "list", "audio_traits": "list",
		"codec": "text", "quality": "text", "alac_broken": "text", "alac_status": "text",
		"bad_frames": "number", "bit_depth": "number", "sample_rate": "number",
		"label": "text", "isrc": "text", "upc": "text", "composer": "text",
	}
)

const (
	maxConditionValues = 64
	maxJoinItems       = 64
)

func number(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func flag(b bool) string {
	if b {
		return "true"
	}
	return ""
}

func cleanList(items []string) []string {
	var out []string
	for _, s := range items {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func listFieldValues(key string, raw OutputMetadata) []string {
	switch key {
	case "genres":
		return cleanList(raw.Genres)
	case "audio_traits":
		return cleanList(raw.AudioTraits)
	default:
		return nil
	}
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
	case "is_compilation":
		return flag(raw.IsCompilation)
	case "album_track_count":
		return number(raw.AlbumTrackCount)
	case "content_rating":
		return raw.ContentRating
	case "apple_digital_master":
		return flag(raw.AppleDigitalMaster)
	case "has_lyrics":
		return flag(raw.HasLyrics)
	case "track_number":
		return number(raw.TrackNumber)
	case "track_count":
		return number(raw.TrackCount)
	case "disc_number":
		return number(raw.DiscNumber)
	case "disc_count":
		return number(raw.DiscCount)
	case "genres":
		return strings.Join(cleanList(raw.Genres), "; ")
	case "audio_traits":
		return strings.Join(cleanList(raw.AudioTraits), "; ")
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

func compileConditions(mode string, conditions []Condition) ([]Condition, predicate, error) {
	if mode != "" && mode != "all" && mode != "any" {
		return nil, nil, fmt.Errorf("/match: expected all or any")
	}
	if len(conditions) == 0 {
		return nil, nil, nil
	}
	if len(conditions) > 32 {
		return nil, nil, fmt.Errorf("/conditions: at most 32 conditions")
	}
	normalized := make([]Condition, len(conditions))
	checks := make([]predicate, 0, len(conditions))
	for i, c := range conditions {
		if !slices.Contains(ConditionFields, c.Field) || !slices.Contains(ConditionOps, c.Op) {
			return nil, nil, fmt.Errorf("/conditions/%d: unknown field or operator (%s %s)", i, c.Field, c.Op)
		}
		fieldType := ConditionFieldTypes[c.Field]
		if err := validateConditionType(i, c, fieldType); err != nil {
			return nil, nil, err
		}
		normCond := c
		var re *regexp.Regexp
		var n int64
		var err error
		switch c.Op {
		case "empty", "not_empty":
			if c.Value != "" {
				return nil, nil, fmt.Errorf("/conditions/%d/value: omit value for %s", i, c.Op)
			}
			if len(c.Values) > 0 {
				return nil, nil, fmt.Errorf("/conditions/%d/values: omit values for %s", i, c.Op)
			}
		case "in", "not_in":
			if c.Value != "" {
				return nil, nil, fmt.Errorf("/conditions/%d/value: use values array for %s", i, c.Op)
			}
			if len(c.Values) == 0 || len(c.Values) > maxConditionValues {
				return nil, nil, fmt.Errorf("/conditions/%d/values: expected 1 to %d values", i, maxConditionValues)
			}
			dedup := make([]string, 0, len(c.Values))
			for j, val := range c.Values {
				if val == "" {
					return nil, nil, fmt.Errorf("/conditions/%d/values/%d: value cannot be empty", i, j)
				}
				if !slices.Contains(dedup, val) {
					dedup = append(dedup, val)
				}
			}
			normCond.Values = dedup
		default:
			if len(c.Values) > 0 {
				return nil, nil, fmt.Errorf("/conditions/%d/values: values is only valid for in and not_in", i)
			}
			if c.Value == "" {
				return nil, nil, fmt.Errorf("/conditions/%d/value: enter a value", i)
			}
			switch c.Op {
			case "regex":
				if len(c.Value) > maxRegexPatternBytes {
					return nil, nil, fmt.Errorf("/conditions/%d/value: pattern exceeds %d bytes", i, maxRegexPatternBytes)
				}
				re, err = regexp.Compile(c.Value)
			case "gt", "ge", "lt", "le":
				n, err = strconv.ParseInt(c.Value, 10, 64)
			}
			if err != nil {
				return nil, nil, fmt.Errorf("/conditions/%d/value: %w", i, err)
			}
		}
		normalized[i] = normCond
		cond := normCond
		if fieldType == "list" {
			checks = append(checks, func(ctx TagContext) bool {
				items := listFieldValues(cond.Field, ctx.Raw)
				if cond.Op == "empty" {
					return len(items) == 0
				}
				if len(items) == 0 {
					return false
				}
				switch cond.Op {
				case "not_empty":
					return true
				case "in":
					return slices.ContainsFunc(items, func(item string) bool { return slices.Contains(cond.Values, item) })
				case "not_in":
					return !slices.ContainsFunc(items, func(item string) bool { return slices.Contains(cond.Values, item) })
				}
				return false
			})
			continue
		}
		checks = append(checks, func(ctx TagContext) bool {
			v := fieldValue(cond.Field, ctx.Raw, ctx)
			if cond.Op == "empty" {
				return v == ""
			}
			if v == "" {
				return false
			}
			switch cond.Op {
			case "not_empty":
				return true
			case "eq":
				return v == cond.Value
			case "ne":
				return v != cond.Value
			case "in":
				return slices.Contains(cond.Values, v)
			case "not_in":
				return !slices.Contains(cond.Values, v)
			case "contains":
				return strings.Contains(v, cond.Value)
			case "prefix":
				return strings.HasPrefix(v, cond.Value)
			case "suffix":
				return strings.HasSuffix(v, cond.Value)
			case "regex":
				return re.MatchString(v)
			default:
				actual, err := strconv.ParseInt(v, 10, 64)
				if err != nil {
					return false
				}
				switch cond.Op {
				case "gt":
					return actual > n
				case "ge":
					return actual >= n
				case "lt":
					return actual < n
				case "le":
					return actual <= n
				}
				return false
			}
		})
	}
	anyMatch := mode == "any"
	return normalized, func(ctx TagContext) bool {
		for _, check := range checks {
			if check(ctx) == anyMatch {
				return anyMatch
			}
		}
		return !anyMatch
	}, nil
}

func validateConditionType(i int, c Condition, fieldType string) error {
	switch fieldType {
	case "bool":
		switch c.Op {
		case "empty", "not_empty":
			return nil
		case "eq":
			if c.Value != "true" {
				return fmt.Errorf("/conditions/%d/value: boolean field %s only records \"true\" or empty; use not_empty or empty", i, c.Field)
			}
			return nil
		default:
			return fmt.Errorf("/conditions/%d/op: boolean field %s supports only not_empty, empty, or eq \"true\"", i, c.Field)
		}
	case "list":
		switch c.Op {
		case "in", "not_in", "empty", "not_empty":
			return nil
		default:
			return fmt.Errorf("/conditions/%d/op: list field %s supports only in, not_in, empty, or not_empty", i, c.Field)
		}
	default:
		switch c.Op {
		case "gt", "ge", "lt", "le":
			if fieldType != "number" {
				return fmt.Errorf("/conditions/%d/op: numeric operator %s is not valid for text field %s", i, c.Op, c.Field)
			}
		}
		return nil
	}
}

type segment struct {
	literal         string
	fields          []string
	guard, optional bool
}
type valueTemplate []segment

func validateFieldRef(field string, target Action) error {
	if prefix, name, named := strings.Cut(field, ":"); named && (prefix == "tag" || prefix == "initial") {
		if !target.IsTag() {
			return fmt.Errorf("{%s} is available only when writing tags", field)
		}
		if err := validateTagKey(name); err != nil {
			return fmt.Errorf("{%s}: %w", field, err)
		}
		return nil
	}
	if !slices.Contains(TemplateFields, field) {
		return fmt.Errorf("unknown or unclosed template field %q", field)
	}
	if !target.IsTag() && !IsOutputField(field) {
		return fmt.Errorf("{%s} is available only when writing tags", field)
	}
	if target.AffectsAlbumFolder() && trackOnly(strings.TrimSuffix(field, "_raw")) {
		return fmt.Errorf("{%s} varies by track and cannot name an album folder", field)
	}
	return nil
}

func parseTemplate(text string, target Action) (valueTemplate, error) {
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
		key, optional := strings.CutSuffix(key, "|")
		if !ok || (guard && optional) {
			return nil, fmt.Errorf("invalid or unclosed template field %q", key)
		}
		fields := strings.Split(key, "|")
		for _, field := range fields {
			if err := validateFieldRef(field, target); err != nil {
				return nil, err
			}
		}
		parts = append(parts, segment{fields: fields, guard: guard, optional: optional})
		text = tail
	}
	return parts, nil
}

// A named tag reads the current set, including previous writes and removals.
// The initial view is rebuilt from the same projection as the container writer.
func (v valueContext) read(field string) string {
	if v.tags != nil {
		if name, ok := strings.CutPrefix(field, "tag:"); ok {
			return v.tags.Get(strings.TrimSpace(name))
		}
		if name, ok := strings.CutPrefix(field, "initial:"); ok {
			initial := v.source.Tags(v.source.TrackReleaseDate)
			return initial.Get(strings.TrimSpace(name))
		}
		switch field {
		case "release_time":
			return v.tags.Get("RELEASETIME")
		case "date", "label", "isrc", "upc", "copyright":
			return v.tags.Get(strings.ToUpper(field))
		}
	}
	return fieldValue(field, v.current, v.source)
}

// Skip on a missing required input. Only an explicit empty alternative may
// contribute no text. Inserted metadata is never expanded recursively.
func (t valueTemplate) expand(ctx valueContext) string {
	var b strings.Builder
	for _, part := range t {
		value := part.literal
		if len(part.fields) > 0 {
			for _, field := range part.fields {
				value = ctx.read(field)
				if value != "" {
					break
				}
			}
			if value == "" && !part.optional {
				return ""
			}
			if part.guard {
				continue
			}
		}
		if b.Len()+len(value) > maxValueBytes {
			return ""
		}
		b.WriteString(value)
	}
	return strings.TrimSpace(b.String())
}

func validateJoinText(key, text string, named bool) error {
	if len(text) > 32 || strings.ContainsFunc(text, func(r rune) bool { return r < 0x20 || r == 0x7f || !named && strings.ContainsRune(`/\<>:"|?*`, r) }) {
		return fmt.Errorf("%s: use at most 32 bytes and no control characters or reserved filename characters in output fields", key)
	}
	return nil
}

// Joining list items preserves their boundaries. In-place joins only change
// display text and leave the sort key and original multi-value tags intact.
func compileJoin(p map[string]string, _ map[string]string) (compiledProcessor, error) {
	sep := p["separator"]
	overflow := p["overflow"]
	named := p["field"] == FieldTag
	if err := validateJoinText("separator", sep, named); err != nil {
		return compiledProcessor{}, err
	}
	if err := validateJoinText("overflow", overflow, named); err != nil {
		return compiledProcessor{}, err
	}
	var maxItems int
	if rawMax := strings.TrimSpace(p["max_items"]); rawMax != "" {
		n, err := strconv.Atoi(rawMax)
		if err != nil || n < 1 || n > maxJoinItems {
			return compiledProcessor{}, fmt.Errorf("max_items: expected an integer from 1 to %d", maxJoinItems)
		}
		maxItems = n
	} else if overflow != "" {
		return compiledProcessor{}, fmt.Errorf("overflow: requires max_items")
	}
	join := func(items []string) string {
		items = cleanList(items)
		if len(items) == 0 {
			return ""
		}
		truncated := false
		if maxItems > 0 && len(items) > maxItems {
			items = items[:maxItems]
			truncated = true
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
		out := strings.Join(items, sep)
		if truncated && overflow != "" {
			if len(out)+len(overflow) > maxValueBytes {
				return ""
			}
			out += overflow
		}
		return out
	}
	if named {
		source := p["source"]
		return compileValue(p, func(_ string, ctx valueContext) (string, bool) {
			var items []string
			switch source {
			case "artist":
				items = ctx.source.Raw.Artists
			case "album_artist":
				items = ctx.source.Raw.AlbumArtists
			case "genres":
				items = ctx.source.Raw.Genres
			case "audio_traits":
				items = ctx.source.Raw.AudioTraits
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

func compileRemoveTag(p map[string]string, _ map[string]string) (compiledProcessor, error) {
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
