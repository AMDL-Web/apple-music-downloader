package outputrule

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

//go:generate go run ../../tools/ruleguide -out ../../docs

// GuideURL can be pinned to the corresponding commit in a preview build.
var GuideURL = "https://github.com/AMDL-Web/apple-music-downloader/blob/main/docs/processing-rules-ai.md"

//go:embed guide.md.tmpl
var guideTemplate string

// AgentPrompt is shared by all UI languages and the rules catalog. Keep the
// full specification in the linked guide so it stays out of the clipboard.
func AgentPrompt() string {
	return `Help me create an AMDL rule for file paths or audio tags. Read the guide below and ask what I want to change if I haven't specified it yet.

Return one importable JSON rule with tests for what should change and what should stay the same. Run the tests and fix any failures. If you can't run them, say so.

` + GuideURL
}

// Guide generates the GitHub document from the editor and schema definitions.
func Guide() string {
	var actions, inputs strings.Builder
	for _, p := range All {
		fmt.Fprintf(&actions, "### `%s` (%s)\n\n%s\n\n", p.ID, p.Stage, p.Description)
		for _, f := range p.Fields {
			fmt.Fprintf(&actions, "- `%s`", f.Key)
			if w := f.ShowWhen; w != nil {
				relation := "="
				if w.Not {
					relation = "!="
				}
				fmt.Fprintf(&actions, " · only when `%s %s %s`", w.Key, relation, w.Value)
			}
			if len(f.Choices) > 0 {
				if f.Type == FieldMultiChoice {
					actions.WriteString(" · comma-separated choices")
				}
				actions.WriteString(" · " + codeList(f.Choices))
			}
			if !f.Optional && f.Default == "" {
				actions.WriteString(" · required")
			} else {
				fmt.Fprintf(&actions, " · default `%s`", strconv.Quote(f.Default))
			}
			actions.WriteByte('\n')
		}
		actions.WriteByte('\n')
	}
	props := sampleProperties()
	for _, kind := range []string{"string", "integer", "array"} {
		var fields []string
		for _, k := range slices.Sorted(maps.Keys(props)) {
			if props[k].(schemaObject)["type"] == kind {
				fields = append(fields, k)
			}
		}
		if kind == "array" {
			kind = "array of strings"
		}
		fmt.Fprintf(&inputs, "- %s · %s\n", kind, codeList(fields))
	}
	return strings.NewReplacer(
		"@VERSION@", strconv.Itoa(DocumentVersion),
		"@LIMIT_KIB@", strconv.Itoa(MaxDocumentBytes>>10),
		"@ACTIONS@", strings.TrimSpace(actions.String()),
		"@CONDITION_FIELDS@", codeList(ConditionFields),
		"@OPS@", codeList(ConditionOps),
		"@TRACK_FIELDS@", codeList(TrackFields),
		"@OUTPUT_FIELDS@", codeList(OutputFields),
		"@TAG_FIELDS@", codeList(slices.DeleteFunc(slices.Clone(TemplateFields), IsOutputField)),
		"@MANAGED@", codeList(slices.Sorted(maps.Keys(managedTagKeys))),
		"@SAMPLE_FIELDS@", strings.TrimSpace(inputs.String()),
		"@PATH@", defaultTestPath,
	).Replace(guideTemplate)
}

func codeList(keys []string) string { return "`" + strings.Join(keys, "`, `") + "`" }
