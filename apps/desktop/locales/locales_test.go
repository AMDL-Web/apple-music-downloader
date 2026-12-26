package locales

import (
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/i18n"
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

func TestDownloadErrorLocalesFormatting(t *testing.T) {
	t.Cleanup(func() { i18n.SetLocaleFunc(nil) })

	for _, tag := range Supported {
		loc := tag
		i18n.SetLocaleFunc(func() string { return loc })

		if got := DownloadErrPathTaken("album", "1768009408"); !strings.Contains(got, "1768009408") || !strings.Contains(got, "{AlbumId}") {
			t.Errorf("[%s] DownloadErrPathTaken = %q", loc, got)
		}
		if got := DownloadErrStorefrontExpired("JP", "user@example.com"); !strings.Contains(got, "JP") || !strings.Contains(got, "user@example.com") {
			t.Errorf("[%s] DownloadErrStorefrontExpired = %q", loc, got)
		}
		if loc == "en" {
			got := DownloadErrStorefrontExpired("JP", "user@example.com")
			if !strings.Contains(got, "Account user@example.com for storefront JP") {
				t.Errorf("[en] DownloadErrStorefrontExpired arg order wrong: %q", got)
			}
		}
		if got := ActivityRetryingAttempt("Track 1", 2, 3); !strings.Contains(got, "Track 1") || !strings.Contains(got, "2/3") {
			t.Errorf("[%s] ActivityRetryingAttempt = %q", loc, got)
		}
	}
}

func TestMusicVideoSectionAndNavigationAgree(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "zh-Hant" })
	t.Cleanup(func() { i18n.SetLocaleFunc(nil) })
	if nav, group, link := SettingsNavMusicVideo(), FieldGroupMusicVideos(), LinkMusicVideo(); nav != group || nav != link {
		t.Errorf("music video navigation, group and link labels diverge: %q, %q, %q", nav, group, link)
	}
}

func TestUserFacingBrandUsesUppercaseAMDL(t *testing.T) {
	t.Parallel()
	for _, tag := range Supported {
		raw, err := fs.ReadFile(files, tag+".json")
		if err != nil {
			t.Fatalf("read %s.json: %v", tag, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s.json: %v", tag, err)
		}
		for k, v := range doc {
			if strings.HasPrefix(k, "@") || strings.Contains(k, "CLI") {
				continue
			}
			s, ok := v.(string)
			if !ok {
				continue
			}
			// Allow technical filenames, paths, hostnames, and sample flags.
			cleaned := strings.ReplaceAll(s, "amdl.db", "")
			cleaned = strings.ReplaceAll(cleaned, "amdl.example", "")
			cleaned = strings.ReplaceAll(cleaned, "amdl-config", "")
			cleaned = strings.ReplaceAll(cleaned, "/amdl", "")
			if strings.Contains(cleaned, "amdl") {
				t.Errorf("%s.json key %q contains lowercase brand name: %q", tag, k, s)
			}
		}
	}
}
