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

// Guide is copied from the running build. It is also published in the
// repository, generated from the same definitions as the editor and schema.
func Guide() string {
	var actions, inputs strings.Builder
	for _, p := range All {
		fmt.Fprintf(&actions, "### `%s` (%s)\n\n%s\n\n", p.ID, p.Stage, p.Description)
		for _, f := range p.Fields {
			fmt.Fprintf(&actions, "- `%s`", f.Key)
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
		"@URL@", GuideURL,
		"@VERSION@", strconv.Itoa(DocumentVersion),
		"@SCHEMA@", strings.TrimSuffix(GuideURL, "-ai.md")+".schema.json",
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
