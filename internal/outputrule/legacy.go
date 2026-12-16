package outputrule

import (
	"encoding/json"
	"fmt"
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
	if row.Processor == "" {
		return r, nil
	}
	r.Actions = append([]Action{row.Action}, r.Actions...)
	for i, a := range r.Actions {
		p := a.Params
		switch a.Processor {
		case "strip_album_suffix":
			pattern := suffixPattern
			switch p["suffixes"] {
			case "single":
				pattern = `( - Single)+$`
			case "ep":
				pattern = `( - EP)+$`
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
			if source == "static" {
				template = strings.NewReplacer("{", "{{", "}", "}}").Replace(p["static_value"])
			}
			mode := "if_empty"
			if p["overwrite"] == "always" {
				mode = "set"
			}
			r.Actions[i] = Action{Processor: ProcessorWriteTag, Params: map[string]string{
				"tag_key": defaultIfEmpty(p["target_key"], "ORIGINALDATE"), "template": template, "mode": mode,
			}}
		case "tag_on_alac_damage":
			// Old templates substituted only these five tokens. Escape any
			// other braces to keep user-supplied text literal.
			template := strings.NewReplacer(
				"{status}", "{alac_status}", "{frames}", "{alac_frames}", "{format}", "{alac_format}",
				"{bad_frames}", "{bad_frames}", "{raw}", "{alac_broken}", "{", "{{", "}", "}}",
			).Replace(defaultIfEmpty(p["value"], "ALAC Broken"))
			if len(r.Actions) == 1 && len(r.Conditions) == 0 {
				r.Conditions = []Condition{{Field: "alac_status", Op: "eq", Value: "damaged"}}
			} else {
				// A condition on the entire rule would suppress sibling actions too.
				template = "{?alac_status}" + template
			}
			r.Actions[i] = Action{Processor: ProcessorWriteTag, Params: map[string]string{
				"tag_key": defaultIfEmpty(p["tag_key"], "ROONTRACKTAG"), "template": template, "mode": defaultIfEmpty(p["mode"], "set"),
			}}
		}
	}
	return r, nil
}
