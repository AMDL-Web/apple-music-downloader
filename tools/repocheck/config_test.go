package repocheck

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"amdl/internal/config"
)

// The checks on configs/config.example.yaml, the committed example that
// documents every key: it lists exactly the keys of config.Config and its
// values are config.Default().

var configExample = filepath.Join("..", "..", "configs", "config.example.yaml")

// exampleKey is one leaf of config.Config: its dotted YAML key and its field
// index. Config is sections of leaves, so the walk is two levels deep, the
// same as the config package's own (which Load uses to reject unknown keys).
type exampleKey struct {
	key   string
	index []int
}

func configKeys(t *testing.T) []exampleKey {
	t.Helper()
	tag := func(f reflect.StructField) string {
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		return name
	}
	var keys []exampleKey
	cfg := reflect.TypeFor[config.Config]()
	for i := range cfg.NumField() {
		section := cfg.Field(i)
		if section.Type.Kind() != reflect.Struct {
			t.Fatalf("config.Config.%s is a %s, want a section struct", section.Name, section.Type.Kind())
		}
		for j := range section.Type.NumField() {
			keys = append(keys, exampleKey{key: tag(section) + "." + tag(section.Type.Field(j)), index: []int{i, j}})
		}
	}
	if len(keys) < 30 {
		t.Fatalf("config.Config has only %d keys; the walk is broken", len(keys))
	}
	return keys
}

func TestCommittedExampleDocumentsEveryConfigKey(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(configExample)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, k := range configKeys(t) {
		want[k.key] = true
	}
	got := map[string]bool{}
	for section, fields := range doc {
		for field := range fields {
			got[section+"."+field] = true
		}
	}
	var missing, extra []string
	for key := range want {
		if !got[key] {
			missing = append(missing, key)
		}
	}
	for key := range got {
		if !want[key] {
			extra = append(extra, key)
		}
	}
	slices.Sort(missing)
	slices.Sort(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("config.example.yaml keys: missing=%v extra=%v", missing, extra)
	}
	if _, err := config.Load(configExample); err != nil {
		t.Fatalf("config.example.yaml does not load: %v", err)
	}
}

// A key missing from config.yaml must behave the way the example documents,
// so every Default value equals the example's. The example is decoded onto a
// zero Config, so a key the example lacks shows up as a mismatch too.
func TestDefaultMatchesExample(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(configExample)
	if err != nil {
		t.Fatal(err)
	}
	var example config.Config
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&example); err != nil {
		t.Fatal(err)
	}
	defaults, documented := reflect.ValueOf(config.Default()), reflect.ValueOf(example)
	for _, field := range configKeys(t) {
		got := defaults.FieldByIndex(field.index).Interface()
		want := documented.FieldByIndex(field.index).Interface()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("config.Default() %s = %#v, config.example.yaml sets %#v", field.key, got, want)
		}
	}
}
