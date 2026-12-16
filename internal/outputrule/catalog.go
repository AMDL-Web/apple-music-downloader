// Package outputrule implements AMDL's built-in synchronous processing rules:
// pure, deterministic, opt-in transforms applied between Apple Music catalog
// resolution and on-disk materialization (output paths and embedded audio tags).
//
// Unlike post-job hooks (internal/hooks), processing rules run synchronously
// in-process with zero shell execution or network I/O, keep canonical Apple
// metadata untouched in catalog caches and database records, and write final
// paths and tags once with full database/disk-check consistency.
package outputrule

import (
	"maps"
	"slices"
)

// Stage identifies where in the download pipeline a processor runs.
type Stage string

const (
	// StageOutput runs before path template expansion and tag building.
	// Processors in this stage are pure functions of catalog metadata and may
	// transform output paths, tags, or both.
	StageOutput Stage = "output"
	// StageTags runs after audio verification and before writing M4A/FLAC tags.
	// Processors in this stage also observe audio runtime facts such as codec,
	// quality label, and ALAC integrity diagnostics.
	StageTags Stage = "tags"
)

// Kind groups processors in UI pickers.
type Kind string

const (
	KindCleanup Kind = "cleanup"
	KindTags    Kind = "tags"
)

// FieldType describes how a processor parameter is edited and validated.
type FieldType string

const (
	FieldText        FieldType = "text"
	FieldChoice      FieldType = "choice"
	FieldMultiChoice FieldType = "multi_choice"
)

// ShowWhen conditionally reveals a parameter field when another field matches Value.
type ShowWhen struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Field defines one configurable parameter of a built-in processor.
type Field struct {
	Key         string    `json:"key"`
	Label       string    `json:"label"`
	Type        FieldType `json:"type"`
	Placeholder string    `json:"placeholder,omitempty"`
	Default     string    `json:"default,omitempty"`
	Optional    bool      `json:"optional,omitempty"`
	Choices     []string  `json:"choices,omitempty"`
	ShowWhen    *ShowWhen `json:"show_when,omitempty"`
}

// Processor describes one built-in rule processor exposed by GET /api/v1/rules/catalog.
type Processor struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Kind        Kind    `json:"kind"`
	Stage       Stage   `json:"stage"`
	Fields      []Field `json:"fields"`
	compile     func(params map[string]string) (compiledProcessor, error)
}

// Condition compares a source field before any output changes.
type Condition struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value,omitempty"`
}

// Action is an additional operation after the original processor and params.
type Action struct {
	Processor string            `json:"processor"`
	Params    map[string]string `json:"params,omitempty"`
}

// Rule is one persisted processing rule in execution order.
type Rule struct {
	Match      string            `json:"match,omitempty"`
	Conditions []Condition       `json:"conditions,omitempty"`
	Actions    []Action          `json:"actions,omitempty"`
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Enabled    bool              `json:"enabled"`
	Processor  string            `json:"processor"`
	Params     map[string]string `json:"params,omitempty"`
}

// Clone returns a deep copy of r.
func (r Rule) Clone() Rule {
	cp := r
	cp.Params = maps.Clone(r.Params)
	cp.Conditions = slices.Clone(r.Conditions)
	cp.Actions = slices.Clone(r.Actions)
	for i := range cp.Actions {
		cp.Actions[i].Params = maps.Clone(cp.Actions[i].Params)
	}
	return cp
}

// Listing is the payload of GET /api/v1/rules.
type Listing struct {
	Rules []Rule `json:"rules"`
}

// Processor IDs.
const (
	ProcessorStripAlbumSuffix = "strip_album_suffix"
	ProcessorTextReplace      = "text_replace"
	ProcessorFormatDateTag    = "format_date_tag"
	ProcessorTagOnALACDamage  = "tag_on_alac_damage"
	ProcessorMapTag           = "map_tag"
	ProcessorArtistSeparator  = "artist_separator"
	ProcessorTemplate         = "template"
	ProcessorWriteTag         = "write_tag"
	ProcessorRemoveTag        = "remove_tag"
)

// Apply scopes for output-stage processors.
const (
	ApplyBoth  = "both"
	ApplyTags  = "tags"
	ApplyPaths = "paths"
)

// All lists every built-in processor in UI picker order.
// Group counts stay grid-balanced (cleanup: 2, tags: 3).
var All = []Processor{
	{
		ID:          ProcessorStripAlbumSuffix,
		Name:        "Strip album suffix",
		Description: "Remove Apple Music - Single and - EP suffixes from album tags or folders.",
		Kind:        KindCleanup,
		Stage:       StageOutput,
		Fields: []Field{
			{
				Key:     "suffixes",
				Label:   "Suffixes",
				Type:    FieldMultiChoice,
				Choices: []string{"single", "ep"},
				Default: "single,ep",
			},
			{
				Key:     "apply_to",
				Label:   "Apply to",
				Type:    FieldChoice,
				Choices: []string{ApplyBoth, ApplyTags, ApplyPaths},
				Default: ApplyBoth,
			},
		},
		compile: compileStripAlbumSuffix,
	},
	{
		ID:          ProcessorTextReplace,
		Name:        "Text replace",
		Description: "Clean or replace text in output metadata fields using literal or RE2 regex matching.",
		Kind:        KindCleanup,
		Stage:       StageOutput,
		Fields: []Field{
			{
				Key:     "field",
				Label:   "Field",
				Type:    FieldChoice,
				Choices: []string{"album", "title", "artist", "album_artist", "genre"},
				Default: "album",
			},
			{
				Key:     "apply_to",
				Label:   "Apply to",
				Type:    FieldChoice,
				Choices: []string{ApplyBoth, ApplyTags, ApplyPaths},
				Default: ApplyBoth,
			},
			{
				Key:     "match_mode",
				Label:   "Match mode",
				Type:    FieldChoice,
				Choices: []string{"suffix", "prefix", "literal", "regex"},
				Default: "suffix",
			},
			{
				Key:         "pattern",
				Label:       "Pattern",
				Type:        FieldText,
				Placeholder: " (Deluxe Edition)",
			},
			{
				Key:         "replacement",
				Label:       "Replacement",
				Type:        FieldText,
				Optional:    true,
				Placeholder: "",
			},
		},
		compile: compileTextReplace,
	},
	{
		ID:          ProcessorFormatDateTag,
		Name:        "Format date tag",
		Description: "Shorten embedded DATE tags for legacy players while preserving RELEASETIME.",
		Kind:        KindTags,
		Stage:       StageTags,
		Fields: []Field{
			{
				Key:     "format",
				Label:   "Date format",
				Type:    FieldChoice,
				Choices: []string{"YYYY", "YYYY-MM", "YYYY-MM-DD"},
				Default: "YYYY",
			},
		},
		compile: compileFormatDateTag,
	},
	{
		ID:          ProcessorTagOnALACDamage,
		Name:        "Tag damaged ALAC",
		Description: "Write a player-friendly custom tag when upstream ALAC frame damage is detected.",
		Kind:        KindTags,
		Stage:       StageTags,
		Fields: []Field{
			{
				Key:         "tag_key",
				Label:       "Tag key",
				Type:        FieldText,
				Default:     "ROONTRACKTAG",
				Placeholder: "ROONTRACKTAG",
			},
			{
				Key:         "value",
				Label:       "Value",
				Type:        FieldText,
				Default:     "ALAC Broken",
				Placeholder: "ALAC Broken",
			},
			{
				Key:     "mode",
				Label:   "Write mode",
				Type:    FieldChoice,
				Choices: []string{"set", "append"},
				Default: "set",
			},
		},
		compile: compileTagOnALACDamage,
	},
	{
		ID:          ProcessorMapTag,
		Name:        "Map tag",
		Description: "Copy an existing metadata field or static value into another standard or custom tag.",
		Kind:        KindTags,
		Stage:       StageTags,
		Fields: []Field{
			{
				Key:   "source",
				Label: "Source",
				Type:  FieldChoice,
				Choices: []string{
					"release_time", "album_raw", "album", "title", "artist", "album_artist",
					"genre", "date", "label", "isrc", "upc", "copyright",
					"codec", "quality", "alac_broken", "static",
				},
				Default: "release_time",
			},
			{
				Key:         "static_value",
				Label:       "Static value",
				Type:        FieldText,
				Optional:    true,
				Placeholder: "Apple Music",
				ShowWhen:    &ShowWhen{Key: "source", Value: "static"},
			},
			{
				Key:         "target_key",
				Label:       "Target tag key",
				Type:        FieldText,
				Default:     "ORIGINALDATE",
				Placeholder: "ORIGINALDATE",
			},
			{
				Key:     "overwrite",
				Label:   "Overwrite",
				Type:    FieldChoice,
				Choices: []string{"if_empty", "always"},
				Default: "if_empty",
			},
		},
		compile: compileMapTag,
	},
	{
		ID: ProcessorArtistSeparator, Name: "Multi-artist separator", Description: "Join structured artist credits without splitting band names.", Kind: KindCleanup, Stage: StageOutput,
		Fields: []Field{
			{Key: "targets", Label: "Artist fields", Type: FieldMultiChoice, Choices: []string{"artist", "album_artist"}, Default: "artist,album_artist"},
			{Key: "separator", Label: "Separator", Type: FieldText, Default: "; "},
			{Key: "apply_to", Label: "Apply to", Type: FieldChoice, Choices: []string{ApplyBoth, ApplyTags, ApplyPaths}, Default: ApplyBoth},
		}, compile: compileArtistSeparator,
	},
	{
		ID: ProcessorTemplate, Name: "Format a field", Description: "Combine source and current values in a naming template.", Kind: KindCleanup, Stage: StageOutput,
		Fields: []Field{
			{Key: "field", Label: "Field", Type: FieldChoice, Choices: []string{"album", "title", "artist", "album_artist", "genre"}, Default: "album"},
			{Key: "template", Label: "Template", Type: FieldText, Default: "{album} [{release_year}]"},
			{Key: "apply_to", Label: "Apply to", Type: FieldChoice, Choices: []string{ApplyBoth, ApplyTags, ApplyPaths}, Default: ApplyBoth},
		}, compile: compileTemplate,
	},
	{
		ID: ProcessorWriteTag, Name: "Write a tag", Description: "Write or append a value built from track and audio fields.", Kind: KindTags, Stage: StageTags,
		Fields: []Field{
			{Key: "tag_key", Label: "Tag key", Type: FieldText, Default: "ORIGINALALBUM"},
			{Key: "template", Label: "Template", Type: FieldText, Default: "{album_raw}"},
			{Key: "mode", Label: "Write mode", Type: FieldChoice, Choices: []string{"set", "append", "if_empty"}, Default: "set"},
		}, compile: compileWriteTag,
	},
	{
		ID: ProcessorRemoveTag, Name: "Remove a tag", Description: "Omit a text tag from new output files.", Kind: KindTags, Stage: StageTags,
		Fields: []Field{{Key: "tag_key", Label: "Tag key", Type: FieldText, Placeholder: "COMMENT"}}, compile: compileRemoveTag,
	},
}

// Find returns the processor registered with id.
func Find(id string) (Processor, bool) {
	i := slices.IndexFunc(All, func(p Processor) bool { return p.ID == id })
	if i < 0 {
		return Processor{}, false
	}
	return All[i], true
}

// Catalog is shared by the server and the in-memory browser backend.
func Catalog() map[string]any {
	return map[string]any{
		"processors": All, "condition_fields": ConditionFields, "condition_ops": ConditionOps,
		"template_fields": TemplateFields, "output_fields": OutputFields, "track_fields": TrackFields,
	}
}
