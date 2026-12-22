package repocheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestDockerPublishWorkflowNoRunInterpolation ensures docker-publish.yml never
// interpolates GitHub Actions expressions (${{ ... }}) directly inside a shell
// run block (where untrusted tag inputs could execute commands or inject
// GITHUB_OUTPUT keys) and that the Resolve tag step binds the tag via env:.
func TestDockerPublishWorkflowNoRunInterpolation(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "docker-publish.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				ID   string            `yaml:"id"`
				Env  map[string]string `yaml:"env"`
				Run  string            `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	if len(wf.Jobs) == 0 {
		t.Fatal("docker-publish.yml defines no jobs")
	}

	foundResolveTag := false
	for jobName, job := range wf.Jobs {
		for _, step := range job.Steps {
			if strings.Contains(step.Run, "${{") {
				t.Errorf("job %q step %q: run block interpolates GitHub Actions expression directly; bind via env: instead", jobName, step.Name)
			}
			if step.Name == "Resolve tag" {
				foundResolveTag = true
				hasTagEnv := false
				for _, val := range step.Env {
					if strings.Contains(val, "inputs.tag") && strings.Contains(val, "github.event.release.tag_name") {
						hasTagEnv = true
						break
					}
				}
				if !hasTagEnv {
					t.Errorf("job %q step %q: must bind inputs.tag / github.event.release.tag_name via env:", jobName, step.Name)
				}
			}
		}
	}
	if !foundResolveTag {
		t.Error("docker-publish.yml is missing the \"Resolve tag\" step")
	}
}
