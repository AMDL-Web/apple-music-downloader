package locales

import (
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/i18n"
)

func TestAllSupportedLanguagesCompleteAndValid(t *testing.T) {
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

func TestDefaultLocaleAndCJKDetection(t *testing.T) {
	if got := Current(); got != "en" {
		t.Errorf("Current() = %q, want en in default test environment", got)
	}
	if got := NavHome(); got != "Home" {
		t.Errorf("NavHome() = %q, want Home", got)
	}
	if got := In("zh-Hans").NavHome(); got != "主页" {
		t.Errorf("zh-Hans NavHome() = %q", got)
	}
	if got := In("zh-Hant").NavQueue(); got != "佇列" {
		t.Errorf("zh-Hant NavQueue() = %q", got)
	}
	if got := In("ja").NavSettings(); got != "設定" {
		t.Errorf("ja NavSettings() = %q", got)
	}
	if !IsCJK("zh-Hans") || !IsCJK("zh-Hant") || !IsCJK("ja") || IsCJK("en") {
		t.Errorf("IsCJK unexpected results")
	}
}

func TestHelpersFormatAcrossLocales(t *testing.T) {
	orig := i18n.Locale()
	_ = orig
	t.Cleanup(func() { i18n.SetLocaleFunc(nil) })

	tm := time.Date(2026, 3, 5, 14, 30, 0, 0, time.UTC)
	i18n.SetLocaleFunc(func() string { return "en" })
	if got := FormatDateMedium(tm); got != "Mar 5, 2026" {
		t.Errorf("en FormatDateMedium = %q", got)
	}
	if got := FormatRemaining(95 * time.Second); got != "~2 min" {
		t.Errorf("en FormatRemaining = %q", got)
	}

	i18n.SetLocaleFunc(func() string { return "zh-Hans" })
	if got := FormatDateMedium(tm); !strings.Contains(got, "2026") || !strings.Contains(got, "3") {
		t.Errorf("zh-Hans FormatDateMedium = %q", got)
	}
	if got := FormatRemaining(95 * time.Second); got != "约 2 分钟" {
		t.Errorf("zh-Hans FormatRemaining = %q", got)
	}

	i18n.SetLocaleFunc(func() string { return "ja" })
	if got := FormatRemaining(95 * time.Second); got != "約 2 分" {
		t.Errorf("ja FormatRemaining = %q", got)
	}
}
