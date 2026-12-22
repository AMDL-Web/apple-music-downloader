package repocheck

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var commitSHARe = regexp.MustCompile(`^[0-9a-f]{40}$`)

type usesViolation struct {
	file string
	line int
	uses string
}

func (v usesViolation) String() string {
	return fmt.Sprintf("%s:%d: external action %q must pin a 40-character commit SHA", v.file, v.line, v.uses)
}

// TestWorkflowActionsPinnedToCommitSHA enforces that every external `uses:`
// reference in .github/workflows/*.yml and .github/actions/*/action.yml pins
// a full 40-character hexadecimal commit SHA instead of a mutable tag or
// branch. Local composite actions and reusable workflows (starting with "./")
// are excluded.
func TestWorkflowActionsPinnedToCommitSHA(t *testing.T) {
	t.Parallel()

	workflowsDir := filepath.Join("..", "..", ".github", "workflows")
	actionsDir := filepath.Join("..", "..", ".github", "actions")

	var files []string
	for _, pattern := range []string{
		filepath.Join(workflowsDir, "*.yml"),
		filepath.Join(workflowsDir, "*.yaml"),
		filepath.Join(actionsDir, "*", "action.yml"),
		filepath.Join(actionsDir, "*", "action.yaml"),
	} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		files = append(files, matches...)
	}
	sort.Strings(files)
	if len(files) == 0 {
		t.Fatal("found no workflow or composite action files; glob pattern is broken")
	}

	root := filepath.Join("..", "..")
	totalExternal := 0
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			rel = path
		}
		rel = filepath.ToSlash(rel)

		extCount, violations, err := checkWorkflowUsesPinning(rel, raw)
		if err != nil {
			t.Errorf("parse %s: %v", rel, err)
			continue
		}
		totalExternal += extCount
		for _, v := range violations {
			t.Error(v.String())
		}
	}
	if totalExternal == 0 {
		t.Fatal("found no external uses: references across workflow/action files; YAML scan is broken")
	}
}

func checkWorkflowUsesPinning(file string, raw []byte) (int, []usesViolation, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return 0, nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return 0, nil, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return 0, nil, nil
	}

	externalCount := 0
	var violations []usesViolation
	checkVal := func(node *yaml.Node) {
		if node == nil || node.Kind != yaml.ScalarNode {
			return
		}
		val := strings.TrimSpace(node.Value)
		if val == "" || strings.HasPrefix(val, "./") {
			return
		}
		externalCount++
		_, ref, ok := strings.Cut(val, "@")
		if !ok || !commitSHARe.MatchString(ref) {
			violations = append(violations, usesViolation{
				file: file,
				line: node.Line,
				uses: val,
			})
		}
	}

	checkSteps := func(steps *yaml.Node) {
		if steps == nil || steps.Kind != yaml.SequenceNode {
			return
		}
		for _, step := range steps.Content {
			if step.Kind != yaml.MappingNode {
				continue
			}
			checkVal(yamlMappingValue(step, "uses"))
		}
	}

	// Workflow files: jobs.<id>.uses and jobs.<id>.steps[*].uses
	if jobs := yamlMappingValue(root, "jobs"); jobs != nil && jobs.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			job := jobs.Content[i+1]
			if job.Kind != yaml.MappingNode {
				continue
			}
			checkVal(yamlMappingValue(job, "uses"))
			checkSteps(yamlMappingValue(job, "steps"))
		}
	}

	// Composite action files: runs.steps[*].uses
	if runs := yamlMappingValue(root, "runs"); runs != nil && runs.Kind == yaml.MappingNode {
		checkSteps(yamlMappingValue(runs, "steps"))
	}

	return externalCount, violations, nil
}

func yamlMappingValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func TestCheckWorkflowUsesPinning(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		yaml         string
		wantExternal int
		wantLines    []int
	}{
		{
			name: "pinned workflow and local references",
			yaml: `name: CI
jobs:
  reusable:
    uses: ./.github/workflows/ci.yml
  build:
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7
      - uses: ./.github/actions/go
      - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6
`,
			wantExternal: 2,
			wantLines:    nil,
		},
		{
			name: "unpinned step tag and short sha",
			yaml: `name: CI
jobs:
  build:
    steps:
      - uses: actions/checkout@v7
      - uses: actions/setup-go@d8cbb804
      - uses: actions/upload-artifact
`,
			wantExternal: 3,
			wantLines:    []int{5, 6, 7},
		},
		{
			name: "unpinned external reusable workflow",
			yaml: `name: Release
jobs:
  ext:
    uses: org/repo/.github/workflows/build.yml@v1
`,
			wantExternal: 1,
			wantLines:    []int{4},
		},
		{
			name: "composite action with unpinned step",
			yaml: `name: Setup
runs:
  using: composite
  steps:
    - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7
    - uses: actions/cache@v6
`,
			wantExternal: 2,
			wantLines:    []int{6},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotExt, violations, err := checkWorkflowUsesPinning("test.yml", []byte(tc.yaml))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotExt != tc.wantExternal {
				t.Errorf("external count = %d, want %d", gotExt, tc.wantExternal)
			}
			var gotLines []int
			for _, v := range violations {
				gotLines = append(gotLines, v.line)
			}
			if len(gotLines) != len(tc.wantLines) {
				t.Fatalf("violations = %v (lines %v), want lines %v", violations, gotLines, tc.wantLines)
			}
			for i := range gotLines {
				if gotLines[i] != tc.wantLines[i] {
					t.Errorf("violation[%d].line = %d, want %d (%s)", i, gotLines[i], tc.wantLines[i], violations[i])
				}
			}
		})
	}
}
