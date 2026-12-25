package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"amdl/internal/outputrule"
)

// Keep the GitHub files in sync with the running rule engine.
// Validate the example as pasted, including its expectations, without
// substituting a separate test-only copy.
func TestPublishedGuideAndSchema(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][]byte{
		"processing-rules-ai.md":       []byte(outputrule.Guide()),
		"processing-rules.schema.json": append(outputrule.Schema(), '\n'),
	} {
		got, err := os.ReadFile(filepath.Join("..", "..", "docs", name))
		if err != nil {
			t.Fatal(err)
		}
		got = bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n"))
		if !bytes.Equal(got, want) {
			t.Errorf("%s is out of date, run go generate ./internal/outputrule", name)
		}
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(outputrule.Schema(), &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		t.Fatal(err)
	}
	validate := func(raw string) error {
		t.Helper()
		var data any
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			t.Fatal(err)
		}
		return resolved.Validate(data)
	}
	_, block, ok := strings.Cut(outputrule.Guide(), "```json\n")
	example, _, closed := strings.Cut(block, "\n```")
	if !ok || !closed {
		t.Fatal("guide must include an executable JSON example")
	}
	report, err := outputrule.CheckDocument(example)
	if err != nil || !report.Verified || len(report.Results) < 2 {
		t.Fatalf("guide example: %v %s", err, report.ErrorText())
	}
	if err := validate(example); err != nil {
		t.Fatal(err)
	}
	bundle := `{"version":1,"rules":[` + example + `]}`
	if err := validate(bundle); err != nil {
		t.Fatalf("bundle failed schema: %v", err)
	}
	for _, p := range outputrule.Presets() {
		if err := validate(p.Document.JSON()); err != nil {
			t.Errorf("preset %s: %v", p.ID, err)
		}
		if _, err := outputrule.CheckDocument(p.Document.JSON()); err != nil {
			t.Errorf("preset %s: %v", p.ID, err)
		}
	}
	for _, bad := range []string{
		strings.Replace(example, `"version": 1`, `"version": 2`, 1),
		strings.Replace(example, `"apply_to"`, `"applyTo"`, 1),
		strings.Replace(example, `"apply_to": "both"`, `"apply_to": 2`, 1),
		strings.Replace(example, `"matched": true`, `"matched": "true"`, 1),
		strings.Replace(example, `"field": "tag"`, `"field": "album"`, 1),
		strings.Replace(example, `"tag_key": "ORIGINALALBUM"`, `"apply_to": "paths"`, 1),
		strings.Replace(example, `"processor": "set"`, `"processor": "write_tag"`, 1),
	} {
		if err := validate(bad); err == nil {
			t.Errorf("invalid example passed schema: %s", bad)
		}
	}
}
