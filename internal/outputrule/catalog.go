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
	// StageTarget is a catalog hint. Compilation resolves it from the destination.
	StageTarget Stage = "target"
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
	Not   bool   `json:"not,omitempty"`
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
	HasEntries  bool    `json:"has_entries,omitempty"`
	Fields      []Field `json:"fields"`
	compile     func(params map[string]string, entries map[string]string) (compiledProcessor, error)
}

// Condition compares a source field before any output changes.
type Condition struct {
	Field  string   `json:"field"`
	Op     string   `json:"op"`
	Value  string   `json:"value,omitempty"`
	Values []string `json:"values,omitempty"`
}

// Action is one operation in execution order.
type Action struct {
	Processor string            `json:"processor"`
	Params    map[string]string `json:"params,omitempty"`
	Entries   map[string]string `json:"entries,omitempty"`
}

// Rule is one persisted processing rule in execution order.
type Rule struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	Enabled    bool        `json:"enabled"`
	Match      string      `json:"match,omitempty"`
	Conditions []Condition `json:"conditions,omitempty"`
	Actions    []Action    `json:"actions"`
	Tests      []TestCase  `json:"tests,omitempty"`
}

// Clone returns a deep copy of r.
func (r Rule) Clone() Rule {
	cp := r
	cp.Tests = cloneTests(r.Tests)
	cp.Conditions = slices.Clone(r.Conditions)
	for i := range cp.Conditions {
		cp.Conditions[i].Values = slices.Clone(cp.Conditions[i].Values)
	}
	cp.Actions = slices.Clone(r.Actions)
	for i := range cp.Actions {
		cp.Actions[i].Params = maps.Clone(cp.Actions[i].Params)
		if len(cp.Actions[i].Entries) == 0 {
			cp.Actions[i].Entries = nil
		} else {
			cp.Actions[i].Entries = maps.Clone(cp.Actions[i].Entries)
		}
	}
	return cp
}

// Listing is the payload of GET /api/v1/rules.
type Listing struct {
	Rules []Rule `json:"rules"`
}

// Only primitive operations have a runtime implementation. Recipes live in Presets.
const (
	ProcessorSet         = "set"
	ProcessorTextReplace = "text_replace"
	ProcessorJoin        = "join"
	ProcessorExtract     = "extract"
	ProcessorMap         = "map"
	ProcessorNormalize   = "normalize"
	ProcessorRemoveTag   = "remove_tag"

	ApplyBoth  = "both"
	ApplyTags  = "tags"
	ApplyPaths = "paths"
	FieldTag   = "tag"
)

// A field projects into paths and/or the initial tags. A named tag is addressed
// after verification, even if its spelling coincides with an output field.
func (a Action) IsTag() bool {
	return a.Processor == ProcessorRemoveTag || a.Params["field"] == FieldTag
}

func (a Action) AffectsAlbumFolder() bool {
	if a.IsTag() || a.Params["apply_to"] == ApplyTags {
		return false
	}
	if a.Processor == ProcessorJoin {
		return slices.Contains(parseMultiChoice(a.Params["targets"]), "album_artist")
	}
	return a.Params["field"] == "album" || a.Params["field"] == "album_artist"
}

func (w *ShowWhen) Visible(params map[string]string) bool {
	return w == nil || (params[w.Key] == w.Value) != w.Not
}

func targetFields(extra ...Field) []Field {
	return targetFieldsDefault("album", "ORIGINALALBUM", extra...)
}

func targetFieldsDefault(defaultField, tagPlaceholder string, extra ...Field) []Field {
	return append([]Field{
		{Key: "field", Label: "Target", Type: FieldChoice, Choices: []string{"album", "title", "artist", "album_artist", "genre", FieldTag}, Default: defaultField},
		{Key: "apply_to", Label: "Apply to", Type: FieldChoice, Choices: []string{ApplyBoth, ApplyTags, ApplyPaths}, Default: ApplyBoth, ShowWhen: &ShowWhen{Key: "field", Value: FieldTag, Not: true}},
		{Key: "tag_key", Label: "Tag key", Type: FieldText, Placeholder: tagPlaceholder, ShowWhen: &ShowWhen{Key: "field", Value: FieldTag}},
	}, extra...)
}

// All lists the primitive operations shared by the editor, schema and compiler.
var All = []Processor{
	{
		ID: ProcessorSet, Name: "Set value", Description: "Assign a literal or a template result to a field or a named tag.", Kind: KindCleanup, Stage: StageTarget,
		Fields: targetFields(
			Field{Key: "template", Label: "Template", Type: FieldText, Placeholder: "{album} [{release_year}]"},
			Field{Key: "mode", Label: "Write mode", Type: FieldChoice, Choices: []string{"set", "append", "if_empty"}, Default: "set", ShowWhen: &ShowWhen{Key: "field", Value: FieldTag}},
		), compile: compileSet,
	},
	{
		ID: ProcessorTextReplace, Name: "Text replace", Description: "Replace matching text in one field or named tag. Regex replacement supports $1 and ${name}.", Kind: KindCleanup, Stage: StageTarget,
		Fields: targetFields(
			Field{Key: "match_mode", Label: "Match mode", Type: FieldChoice, Choices: []string{"suffix", "prefix", "literal", "regex"}, Default: "suffix"},
			Field{Key: "pattern", Label: "Pattern", Type: FieldText, Placeholder: " (Deluxe Edition)"},
			Field{Key: "replacement", Label: "Replacement", Type: FieldText, Optional: true},
			Field{Key: "on_empty", Label: "If tag is empty", Type: FieldChoice, Choices: []string{"skip", "original"}, Default: "skip", ShowWhen: &ShowWhen{Key: "field", Value: FieldTag}},
		), compile: compileTextReplace,
	},
	{
		ID: ProcessorJoin, Name: "Join list", Description: "Join structured list items in place or into a named tag. Never split a display string.", Kind: KindCleanup, Stage: StageTarget,
		Fields: []Field{
			{Key: "field", Label: "Target", Type: FieldChoice, Choices: []string{"source", FieldTag}, Default: "source"},
			{Key: "targets", Label: "Lists", Type: FieldMultiChoice, Choices: []string{"artist", "album_artist"}, Default: "artist,album_artist", ShowWhen: &ShowWhen{Key: "field", Value: "source"}},
			{Key: "source", Label: "List", Type: FieldChoice, Choices: []string{"artist", "album_artist", "genres", "audio_traits"}, Default: "artist", ShowWhen: &ShowWhen{Key: "field", Value: FieldTag}},
			{Key: "separator", Label: "Separator", Type: FieldText, Default: "; "},
			{Key: "max_items", Label: "Max items", Type: FieldText, Placeholder: "2", Optional: true},
			{Key: "overflow", Label: "Overflow suffix", Type: FieldText, Placeholder: " et al.", Optional: true},
			{Key: "tag_key", Label: "Tag key", Type: FieldText, Placeholder: "CREDITS", ShowWhen: &ShowWhen{Key: "field", Value: FieldTag}},
			{Key: "apply_to", Label: "Apply to", Type: FieldChoice, Choices: []string{ApplyBoth, ApplyTags, ApplyPaths}, Default: ApplyBoth, ShowWhen: &ShowWhen{Key: "field", Value: "source"}},
		}, compile: compileJoin,
	},
	{
		ID: ProcessorExtract, Name: "Extract text", Description: "Extract matching text from a source field or tag using a regex; skips writing when unmatched.", Kind: KindCleanup, Stage: StageTarget,
		Fields: targetFieldsDefault(FieldTag, "FEATURED",
			Field{Key: "from", Label: "Source", Type: FieldText, Placeholder: "title"},
			Field{Key: "pattern", Label: "Pattern", Type: FieldText, Placeholder: `(?i)\((?:feat|ft)\. ([^)]+)\)`},
			Field{Key: "output", Label: "Output", Type: FieldText, Default: "$1", Placeholder: "$1"},
			Field{Key: "mode", Label: "Write mode", Type: FieldChoice, Choices: []string{"set", "append", "if_empty"}, Default: "set", ShowWhen: &ShowWhen{Key: "field", Value: FieldTag}},
		), compile: compileExtract,
	},
	{
		ID: ProcessorMap, Name: "Map values", Description: "Replace exact matching values using a lookup table; unmatched values stay unchanged.", Kind: KindCleanup, Stage: StageTarget, HasEntries: true,
		Fields: targetFieldsDefault("genre", "GENRE",
			Field{Key: "case_sensitive", Label: "Case sensitive", Type: FieldChoice, Choices: []string{"true", "false"}, Default: "true"},
			Field{Key: "mode", Label: "Write mode", Type: FieldChoice, Choices: []string{"set", "append"}, Default: "set", ShowWhen: &ShowWhen{Key: "field", Value: FieldTag}},
		), compile: compileMap,
	},
	{
		ID: ProcessorNormalize, Name: "Normalize text", Description: "Apply deterministic width folding, Unicode NFC and whitespace normalization.", Kind: KindCleanup, Stage: StageTarget,
		Fields: targetFields(
			Field{Key: "ops", Label: "Steps", Type: FieldMultiChoice, Choices: []string{"nfc", "width", "space"}, Default: "nfc,width,space"},
		), compile: compileNormalize,
	},
	{
		ID: ProcessorRemoveTag, Name: "Remove tag", Description: "Explicitly omit a text tag from the file.", Kind: KindTags, Stage: StageTags,
		Fields: []Field{{Key: "tag_key", Label: "Tag key", Type: FieldText, Placeholder: "COMPOSER"}}, compile: compileRemoveTag,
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
func Catalog(acceptLanguage string) map[string]any {
	return map[string]any{
		"presets": Presets(), "ai_guide": AgentPrompt(acceptLanguage), "guide_url": GuideURL, "schema": Schema(),
		"processors": All, "condition_fields": ConditionFields, "condition_field_types": ConditionFieldTypes,
		"condition_ops": ConditionOps, "template_fields": TemplateFields, "output_fields": OutputFields, "track_fields": TrackFields,
	}
}
