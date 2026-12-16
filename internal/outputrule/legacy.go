package outputrule

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// DecodeRule reads a SQLite row. Early builds of the editor stored the first
// action separately. Upgrade in memory only, so opening an existing database
// never rewrites a user's rules. The public document parser accepts v1 only.
func DecodeRule(raw json.RawMessage) (Rule, error) {
	var row struct {
		Rule
		Action
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return Rule{}, err
	}
	r := row.Rule
	if row.Processor != "" {
		r.Actions = append([]Action{row.Action}, r.Actions...)
	}
	for i, a := range r.Actions {
		p := a.Params
		switch a.Processor {
		case "strip_album_suffix":
			// The old step trimmed spaces and tabs between successive suffixes.
			pattern := `([ \t]* - (Single|EP))+$`
			switch p["suffixes"] {
			case "single":
				pattern = `([ \t]* - Single)+$`
			case "ep":
				pattern = `([ \t]* - EP)+$`
			case "", "single,ep", "ep,single":
			default:
				return Rule{}, fmt.Errorf("unknown saved album suffixes %q", p["suffixes"])
			}
			r.Actions[i] = Action{Processor: ProcessorTextReplace, Params: map[string]string{
				"field": "album", "match_mode": "regex", "pattern": pattern, "replacement": "", "apply_to": defaultIfEmpty(p["apply_to"], ApplyBoth),
			}}
		case "map_tag":
			source := defaultIfEmpty(p["source"], "release_time")
			template := "{" + source + "}"
			switch source {
			case "static":
				template = strings.NewReplacer("{", "{{", "}", "}}").Replace(strings.TrimSpace(p["static_value"]))
			case "release_time":
				template = "{release_time|initial:DATE}"
			case "album", "title", "artist", "album_artist", "genre", "label", "isrc", "upc", "copyright":
				tag := strings.ToUpper(strings.ReplaceAll(source, "_", ""))
				template = "{" + source + "|initial:" + tag + "}"
			}
			mode := "if_empty"
			if p["overwrite"] == "always" {
				mode = "set"
			}
			r.Actions[i] = Action{Processor: ProcessorSet, Params: map[string]string{
				"field": FieldTag, "tag_key": defaultIfEmpty(p["target_key"], "ORIGINALDATE"), "template": template, "mode": mode,
			}}
		case "tag_on_alac_damage":
			// Old templates substituted only these five tokens. Escape any
			// other braces to keep user-supplied text literal.
			template := strings.NewReplacer(
				"{status}", "{alac_status}", "{frames}", "{alac_frames|}", "{format}", "{alac_format|}",
				"{bad_frames}", "{bad_frames|}", "{raw}", "{alac_broken|}", "{", "{{", "}", "}}",
			).Replace(defaultIfEmpty(p["value"], "ALAC Broken"))
			if len(r.Actions) == 1 && len(r.Conditions) == 0 {
				r.Conditions = []Condition{{Field: "alac_status", Op: "eq", Value: "damaged"}}
			} else {
				// A condition on the entire rule would suppress sibling actions too.
				template = "{?alac_status}" + template
			}
			r.Actions[i] = Action{Processor: ProcessorSet, Params: map[string]string{
				"field": FieldTag, "tag_key": defaultIfEmpty(p["tag_key"], "ROONTRACKTAG"), "template": template, "mode": defaultIfEmpty(p["mode"], "set"),
			}}
		}
		upgraded, err := upgradeAction(r.Actions[i])
		if err != nil {
			return Rule{}, fmt.Errorf("/actions/%d/params/%w", i, err)
		}
		r.Actions[i] = upgraded
	}
	return r, nil
}

// Early v1 exports and saved rows can both use these names. Translate only at
// input, keeping the compiler, catalog, schema and new exports canonical.
func upgradeAction(a Action) (Action, error) {
	p := a.Params
	var keys []string
	var out Action
	value := func(key, fallback string) string {
		if v, ok := p[key]; ok {
			return v
		}
		return fallback
	}
	switch a.Processor {
	case "template":
		keys = []string{"field", "apply_to", "template"}
		field := value("field", "album")
		if field == FieldTag {
			return Action{}, fmt.Errorf("field: invalid template target")
		}
		out = Action{Processor: ProcessorSet, Params: map[string]string{"field": field, "template": value("template", "{album} [{release_year}]"), "apply_to": value("apply_to", ApplyBoth)}}
	case "write_tag":
		keys = []string{"tag_key", "template", "mode"}
		out = Action{Processor: ProcessorSet, Params: map[string]string{"field": FieldTag, "tag_key": value("tag_key", "ORIGINALALBUM"), "template": value("template", "{album_raw}"), "mode": value("mode", "set")}}
	case "artist_separator":
		keys = []string{"targets", "apply_to", "separator"}
		out = Action{Processor: ProcessorJoin, Params: p}
	case "format_date_tag":
		keys = []string{"format"}
		switch strings.TrimSpace(value("format", "YYYY")) {
		case "YYYY":
			out = dateAction(yearPattern)
		case "YYYY-MM":
			out = dateAction(monthPattern)
		case "YYYY-MM-DD":
			out = dateAction(dayPattern)
		default:
			return Action{}, fmt.Errorf("format: expected YYYY, YYYY-MM or YYYY-MM-DD")
		}
	default:
		return a, nil
	}
	for k := range p {
		if !slices.Contains(keys, k) {
			return Action{}, fmt.Errorf("%s: unknown parameter for %s", k, a.Processor)
		}
	}
	return out, nil
}
