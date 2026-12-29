package repocheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type dockerWorkflow struct {
	Jobs map[string]struct {
		Steps []struct {
			Name            string            `yaml:"name"`
			Uses            string            `yaml:"uses"`
			With            map[string]string `yaml:"with"`
			Env             map[string]string `yaml:"env"`
			Run             string            `yaml:"run"`
			ContinueOnError bool              `yaml:"continue-on-error"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func readDockerWorkflow(t *testing.T, file string) dockerWorkflow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", file))
	if err != nil {
		t.Fatal(err)
	}
	var wf dockerWorkflow
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	if len(wf.Jobs) == 0 {
		t.Fatalf("%s defines no jobs", file)
	}
	return wf
}

// Restoring a single Go module layer from the Actions cache exhausted the
// entire Docker gate before compilation. Exercise the source build directly,
// even when an older main run has populated a remote cache.
func TestDockerCIRequiresSourceBuildWithoutActionsCache(t *testing.T) {
	t.Parallel()
	wf := readDockerWorkflow(t, "ci.yml")
	found := false
	for _, step := range wf.Jobs["docker"].Steps {
		if !strings.HasPrefix(step.Uses, "docker/build-push-action@") {
			continue
		}
		if step.With["file"] == "deploy/server/Dockerfile" && !step.ContinueOnError && step.With["push"] == "false" {
			found = true
		}
		for _, input := range []string{"cache-from", "cache-to"} {
			if strings.Contains(step.With[input], "type=gha") {
				t.Errorf("Docker gate uses the Actions layer cache via %s", input)
			}
		}
	}
	if !found {
		t.Fatal("Docker gate must require a non-publishing build of the server Dockerfile")
	}
}

// TestDockerPublishWorkflowNoRunInterpolation ensures docker-publish.yml never
// interpolates GitHub Actions expressions (${{ ... }}) directly inside a shell
// run block (where untrusted tag inputs could execute commands or inject
// GITHUB_OUTPUT keys) and that the Resolve tag step binds the tag via env:.
func TestDockerPublishWorkflowNoRunInterpolation(t *testing.T) {
	t.Parallel()
	wf := readDockerWorkflow(t, "docker-publish.yml")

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
