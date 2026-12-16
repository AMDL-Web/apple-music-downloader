package outputrule

// Preset contains an ordinary, editable document. The ID is a stable key for
// translations and the picker, never an operation or a saved rule identity.
type Preset struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	Document    Document `json:"document"`
}

const suffixPattern = `( - (Single|EP))+$`

// Presets returns fresh documents. Fill all parameters before exporting so
// that a subsequent change of defaults won't alter a saved template.
func Presets() []Preset {
	preset := func(id, name, description, processor string, params map[string]string, conditions ...Condition) Preset {
		r, err := NormalizeRule(Rule{ID: id, Name: name, Enabled: true, Conditions: conditions, Actions: []Action{{Processor: processor, Params: params}}})
		if err != nil {
			panic(err)
		}
		return Preset{ID: id, Description: description, Document: r.Document()}
	}
	return []Preset{
		preset("strip_album_suffix", "Strip album suffix", "Remove trailing - Single and - EP from album names in tags and paths.", ProcessorTextReplace, map[string]string{"field": "album", "match_mode": "regex", "pattern": suffixPattern, "replacement": "", "apply_to": ApplyBoth}),
		preset("artist_separator", "Multi-artist separator", "Join multiple track and album credits with a semicolon and a space.", ProcessorArtistSeparator, nil),
		preset("format_date_tag", "Format date tag", "Keep only the release year in DATE.", ProcessorFormatDateTag, map[string]string{"format": "YYYY"}),
		preset("tag_on_alac_damage", "Tag damaged ALAC", "Add ROONTRACKTAG when ALAC damage is detected.", ProcessorWriteTag, map[string]string{"tag_key": "ROONTRACKTAG", "template": "ALAC Broken", "mode": "set"}, Condition{Field: "alac_status", Op: "eq", Value: "damaged"}),
		preset("preserve_album", "Preserve album name", "Keep the original album name in ORIGINALALBUM.", ProcessorWriteTag, map[string]string{"tag_key": "ORIGINALALBUM", "template": "{album_raw}", "mode": "if_empty"}),
		preset("album_year", "Album with year", "Append the release year in brackets to album names.", ProcessorTemplate, map[string]string{"field": "album", "template": "{album} [{release_year}]", "apply_to": ApplyBoth}),
	}
}
