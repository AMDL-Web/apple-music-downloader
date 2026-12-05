package locales

import (
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

func TestAllSupportedLanguagesCompleteAndValid(t *testing.T) {
	t.Parallel()
	got := Catalog.Languages()
	for _, want := range Supported {
		if !slices.Contains(got, want) {
			t.Errorf("catalog missing language %q (have %v)", want, got)
		}
	}

	readKeys := func(name string) map[string]string {
		raw, err := fs.ReadFile(files, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		out := map[string]string{}
		for k, v := range doc {
			if strings.HasPrefix(k, "@") {
				continue
			}
			s, ok := v.(string)
			if !ok {
				t.Fatalf("%s: key %q is not a string", name, k)
			}
			out[k] = s
		}
		return out
	}

	src := readKeys("en.json")
	for _, tag := range Supported[1:] {
		tr := readKeys(tag + ".json")
		for k := range src {
			if _, ok := tr[k]; !ok {
				t.Errorf("%s.json missing key %q", tag, k)
			}
		}
		for k := range tr {
			if _, ok := src[k]; !ok {
				t.Errorf("%s.json has unknown key %q", tag, k)
			}
		}
	}
}
