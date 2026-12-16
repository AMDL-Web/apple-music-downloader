package outputrule

// Preset contains an ordinary, editable document. The ID is a stable key for
// translations and the picker, never an operation or a saved rule identity.
type Preset struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	Document    Document `json:"document"`
}

const (
	suffixPattern = `( - (Single|EP))+$`
	yearPattern   = `(?s)^\s*([0-9]{4}).*$`
	monthPattern  = `(?s)^\s*([0-9]{4}(-[0-9]{2})?).*$`
	dayPattern    = `(?s)^\s*([0-9]{4}(-[0-9]{2}){0,2}).*$`
)

func dateAction(pattern string) Action {
	return Action{Processor: ProcessorTextReplace, Params: map[string]string{
		"field": FieldTag, "tag_key": "DATE", "match_mode": "regex", "pattern": pattern, "replacement": "$1", "on_empty": "original",
	}}
}

// ArtistSeparatorRule is the same editable preset used by the picker and the
// one-time import of download.artist_separator.
func ArtistSeparatorRule(id, separator string) Rule {
	return Rule{ID: id, Enabled: true, Name: "Multi-artist separator", Actions: []Action{{
		Processor: ProcessorJoin, Params: map[string]string{"field": "source", "targets": "artist,album_artist", "separator": separator, "apply_to": ApplyBoth},
	}}}
}

// Presets returns fresh documents. Fill all parameters before exporting so
// that a subsequent change of defaults won't alter a saved template.
func Presets() []Preset {
	preset := func(id, name, description string, action Action, conditions ...Condition) Preset {
		r, err := NormalizeRule(Rule{ID: id, Name: name, Enabled: true, Conditions: conditions, Actions: []Action{action}})
		if err != nil {
			panic(err)
		}
		return Preset{ID: id, Description: description, Document: r.Document()}
	}
	sep := ArtistSeparatorRule("artist_separator", "; ")
	return []Preset{
		preset("strip_album_suffix", "Strip album suffix", "Remove trailing - Single and - EP from album names in tags and paths.", Action{Processor: ProcessorTextReplace, Params: map[string]string{"field": "album", "match_mode": "regex", "pattern": suffixPattern, "replacement": "", "apply_to": ApplyBoth}}),
		preset(sep.ID, sep.Name, "Join multiple track and album credits with a semicolon and a space.", sep.Actions[0]),
		preset("format_date_tag", "Format date tag", "Keep only the release year in DATE.", dateAction(yearPattern)),
		preset("tag_on_alac_damage", "Tag damaged ALAC", "Add ROONTRACKTAG when ALAC damage is detected.", Action{Processor: ProcessorSet, Params: map[string]string{"field": FieldTag, "tag_key": "ROONTRACKTAG", "template": "ALAC Broken", "mode": "set"}}, Condition{Field: "alac_status", Op: "eq", Value: "damaged"}),
		preset("preserve_album", "Preserve album name", "Keep the original album name in ORIGINALALBUM.", Action{Processor: ProcessorSet, Params: map[string]string{"field": FieldTag, "tag_key": "ORIGINALALBUM", "template": "{album_raw}", "mode": "if_empty"}}),
		preset("album_year", "Album with year", "Append the release year in brackets to album names.", Action{Processor: ProcessorSet, Params: map[string]string{"field": "album", "template": "{album} [{release_year}]", "apply_to": ApplyBoth}}),
	}
}
