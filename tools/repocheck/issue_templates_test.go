package repocheck

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type issueTemplateConfig struct {
	BlankIssuesEnabled *bool `yaml:"blank_issues_enabled"`
	ContactLinks       []struct {
		Name  string `yaml:"name"`
		URL   string `yaml:"url"`
		About string `yaml:"about"`
	} `yaml:"contact_links"`
}

type issueForm struct {
	Name        string            `yaml:"name"`
	Description string            `yaml:"description"`
	Title       string            `yaml:"title"`
	Labels      []string          `yaml:"labels"`
	Assignees   []string          `yaml:"assignees"`
	Projects    []string          `yaml:"projects"`
	Type        string            `yaml:"type"`
	Body        []issueFormWidget `yaml:"body"`
}

type issueFormWidget struct {
	Type        string               `yaml:"type"`
	ID          string               `yaml:"id"`
	Attributes  issueFormAttributes  `yaml:"attributes"`
	Validations *issueFormValidation `yaml:"validations"`
}

type issueFormAttributes struct {
	Label       string    `yaml:"label"`
	Description string    `yaml:"description"`
	Placeholder string    `yaml:"placeholder"`
	Value       string    `yaml:"value"`
	Render      string    `yaml:"render"`
	Multiple    bool      `yaml:"multiple"`
	Default     *int      `yaml:"default"`
	Options     yaml.Node `yaml:"options"`
}

type issueFormValidation struct {
	Required bool `yaml:"required"`
}

type issueCheckboxOption struct {
	Label    string `yaml:"label"`
	Required bool   `yaml:"required"`
}

var (
	issueFormIDRe   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	repoBlobPrefix  = "https://github.com/AMDL-Web/apple-music-downloader/blob/main/"
	issueTemplatesD = filepath.Join("..", "..", ".github", "ISSUE_TEMPLATE")
)

func decodeStrictYAML(raw []byte, dst any) error {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	return dec.Decode(dst)
}

func TestIssueTemplatesValid(t *testing.T) {
	entries, err := os.ReadDir(issueTemplatesD)
	if err != nil {
		t.Fatalf("read %s: %v", issueTemplatesD, err)
	}
	repoRoot := filepath.Join("..", "..")
	var forms int
	var hasConfig bool

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".yml" && ext != ".yaml" {
			t.Errorf("%s: unexpected non-YAML file in .github/ISSUE_TEMPLATE", name)
			continue
		}
		path := filepath.Join(issueTemplatesD, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if name == "config.yml" || name == "config.yaml" {
			hasConfig = true
			validateIssueTemplateConfig(t, name, raw, repoRoot)
			continue
		}
		forms++
		validateIssueForm(t, name, raw)
	}

	if !hasConfig {
		t.Error("missing .github/ISSUE_TEMPLATE/config.yml")
	}
	if forms == 0 {
		t.Error("expected at least one YAML issue form in .github/ISSUE_TEMPLATE")
	}
}

func validateIssueTemplateConfig(t *testing.T, name string, raw []byte, repoRoot string) {
	t.Helper()
	var cfg issueTemplateConfig
	if err := decodeStrictYAML(raw, &cfg); err != nil {
		t.Errorf("%s: invalid YAML: %v", name, err)
		return
	}
	if cfg.BlankIssuesEnabled == nil {
		t.Errorf("%s: blank_issues_enabled should be set explicitly", name)
	}
	for i, link := range cfg.ContactLinks {
		if strings.TrimSpace(link.Name) == "" {
			t.Errorf("%s: contact_links[%d].name is empty", name, i)
		}
		if strings.TrimSpace(link.About) == "" {
			t.Errorf("%s: contact_links[%d].about is empty", name, i)
		}
		u, err := url.Parse(link.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			t.Errorf("%s: contact_links[%d].url %q is not a valid HTTP(S) URL", name, i, link.URL)
			continue
		}
		if rel, ok := strings.CutPrefix(link.URL, repoBlobPrefix); ok {
			rel, _, _ = strings.Cut(rel, "#")
			if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(rel))); err != nil {
				t.Errorf("%s: contact_links[%d].url points to missing repo file %q", name, i, rel)
			}
		}
	}
}

func validateIssueForm(t *testing.T, name string, raw []byte) {
	t.Helper()
	var form issueForm
	if err := decodeStrictYAML(raw, &form); err != nil {
		t.Errorf("%s: invalid issue form YAML: %v", name, err)
		return
	}
	if strings.TrimSpace(form.Name) == "" {
		t.Errorf("%s: missing name", name)
	}
	if strings.TrimSpace(form.Description) == "" {
		t.Errorf("%s: missing description", name)
	}
	if len(form.Body) == 0 {
		t.Errorf("%s: body must not be empty", name)
	}

	seenIDs := map[string]bool{}
	for i, item := range form.Body {
		if item.ID != "" {
			if item.Type == "markdown" {
				t.Errorf("%s: body[%d] (markdown) must not set id", name, i)
			} else if !issueFormIDRe.MatchString(item.ID) {
				t.Errorf("%s: body[%d].id %q contains invalid characters", name, i, item.ID)
			} else if seenIDs[item.ID] {
				t.Errorf("%s: duplicate body id %q", name, item.ID)
			}
			seenIDs[item.ID] = true
		}

		switch item.Type {
		case "markdown":
			if strings.TrimSpace(item.Attributes.Value) == "" {
				t.Errorf("%s: body[%d] (markdown) requires attributes.value", name, i)
			}
			if item.Validations != nil {
				t.Errorf("%s: body[%d] (markdown) must not set validations", name, i)
			}
		case "input", "textarea":
			if strings.TrimSpace(item.Attributes.Label) == "" {
				t.Errorf("%s: body[%d] (%s) requires attributes.label", name, i, item.Type)
			}
		case "dropdown":
			if strings.TrimSpace(item.Attributes.Label) == "" {
				t.Errorf("%s: body[%d] (dropdown) requires attributes.label", name, i)
			}
			var opts []string
			if err := item.Attributes.Options.Decode(&opts); err != nil || len(opts) == 0 {
				t.Errorf("%s: body[%d] (dropdown) requires non-empty string options", name, i)
				continue
			}
			seenOpt := map[string]bool{}
			for j, opt := range opts {
				if strings.TrimSpace(opt) == "" {
					t.Errorf("%s: body[%d] (dropdown) option[%d] is empty", name, i, j)
				}
				if seenOpt[opt] {
					t.Errorf("%s: body[%d] (dropdown) duplicate option %q", name, i, opt)
				}
				seenOpt[opt] = true
			}
			if item.Attributes.Default != nil {
				if item.Attributes.Multiple {
					t.Errorf("%s: body[%d] (dropdown) must not set default when multiple is true", name, i)
				} else if *item.Attributes.Default < 0 || *item.Attributes.Default >= len(opts) {
					t.Errorf("%s: body[%d] (dropdown) default %d out of range", name, i, *item.Attributes.Default)
				}
			}
		case "checkboxes":
			if strings.TrimSpace(item.Attributes.Label) == "" {
				t.Errorf("%s: body[%d] (checkboxes) requires attributes.label", name, i)
			}
			if item.Validations != nil {
				t.Errorf("%s: body[%d] (checkboxes) must not set top-level validations; set required on options", name, i)
			}
			var opts []issueCheckboxOption
			if err := item.Attributes.Options.Decode(&opts); err != nil || len(opts) == 0 {
				t.Errorf("%s: body[%d] (checkboxes) requires non-empty checkbox options", name, i)
				continue
			}
			for j, opt := range opts {
				if strings.TrimSpace(opt.Label) == "" {
					t.Errorf("%s: body[%d] (checkboxes) option[%d].label is empty", name, i, j)
				}
			}
		default:
			t.Errorf("%s: body[%d] has unsupported type %q", name, i, item.Type)
		}
	}
}
