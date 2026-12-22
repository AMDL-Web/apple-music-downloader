package ui

import (
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/config"
	"amdl/internal/outputrule"
)

func TestEmbeddedTagLabelsAndTooltips(t *testing.T) {
	// Not t.Parallel(): setTestLocale mutates process-wide MYGO_LOCALE.
	ui.TakeTurn(t)

	for _, loc := range locales.Supported {
		t.Run(loc, func(t *testing.T) {
			setTestLocale(t, loc)
			syncTT := stillTester(func() {}, 10, 10)
			syncTT.SetLocale(loc)
			syncTT.Close()
			t.Cleanup(func() {
				rst := stillTester(func() {}, 10, 10)
				rst.SetLocale("")
				rst.Close()
			})

			for _, key := range config.EmbeddedTagNames() {
				lbl, tip, ok := embeddedTagMeta(key)
				if !ok {
					t.Errorf("[%s] embeddedTagMeta(%q) missing explicit entry", loc, key)
					continue
				}
				if strings.TrimSpace(lbl) == "" {
					t.Errorf("[%s] embeddedTagLabel(%q) is empty", loc, key)
				}
				if strings.TrimSpace(tip) == "" {
					t.Errorf("[%s] embeddedTagMeta(%q) tooltip description is empty", loc, key)
				}
				if strings.EqualFold(strings.TrimSpace(lbl), strings.TrimSpace(tip)) {
					t.Errorf("[%s] embeddedTagMeta(%q) tooltip %q duplicates label %q", loc, key, tip, lbl)
				}
				fullTip := embeddedTagTooltip(key)
				if !strings.Contains(fullTip, key) {
					t.Errorf("[%s] embeddedTagTooltip(%q) = %q, must include raw Vorbis key", loc, key, fullTip)
				}
				if !strings.Contains(fullTip, tip) {
					t.Errorf("[%s] embeddedTagTooltip(%q) = %q, must include localized explanation %q", loc, key, fullTip, tip)
				}
				if loc != "en" && key != "ISRC" && key != "UPC" && lbl == key {
					t.Errorf("[%s] embeddedTagLabel(%q) fell back to raw key %q", loc, key, lbl)
				}
			}

			opts := tagOptions()
			if len(opts) != len(config.EmbeddedTagNames())-1 {
				t.Fatalf("[%s] tagOptions() len = %d, want %d", loc, len(opts), len(config.EmbeddedTagNames())-1)
			}
			for _, opt := range opts {
				key := valueText(opt.value)
				if got, want := opt.Label(), embeddedTagLabel(key); got != want {
					t.Errorf("[%s] option %q Label() = %q, want %q", loc, key, got, want)
				}
				if got, want := opt.Tooltip(), embeddedTagTooltip(key); got != want {
					t.Errorf("[%s] option %q Tooltip() = %q, want %q", loc, key, got, want)
				}
			}
		})
	}
}

func TestRuleConditionLabelAllLocales(t *testing.T) {
	// Not t.Parallel(): setTestLocale mutates process-wide MYGO_LOCALE.
	ui.TakeTurn(t)

	allKeys := slices.Concat(outputrule.ConditionFields, outputrule.ConditionOps)

	for _, loc := range locales.Supported {
		t.Run(loc, func(t *testing.T) {
			setTestLocale(t, loc)
			syncTT := stillTester(func() {}, 10, 10)
			syncTT.SetLocale(loc)
			syncTT.Close()
			t.Cleanup(func() {
				rst := stillTester(func() {}, 10, 10)
				rst.SetLocale("")
				rst.Close()
			})

			for _, key := range allKeys {
				lbl, ok := ruleConditionLabelLookup(key)
				if !ok {
					t.Errorf("[%s] ruleConditionLabelLookup(%q) hit fallback", loc, key)
					continue
				}
				if strings.TrimSpace(lbl) == "" {
					t.Errorf("[%s] ruleConditionLabel(%q) is empty", loc, key)
				}
				if got := ruleConditionLabel(key); got != lbl {
					t.Errorf("[%s] ruleConditionLabel(%q) = %q, want %q", loc, key, got, lbl)
				}
			}

			// Verify previously hardcoded or fallback keys localize in non-English locales.
			if loc != "en" {
				for _, tc := range []struct {
					key  string
					prev string
				}{
					{"album_id", "Album ID"},
					{"apple_digital_master", "Apple Digital Master"},
					{"alac_broken", "ALACBROKEN"},
					{"isrc", "ISRC"},
					{"upc", "UPC"},
				} {
					if got := ruleConditionLabel(tc.key); got == tc.prev {
						t.Errorf("[%s] ruleConditionLabel(%q) = %q, still using raw/English string", loc, tc.key, got)
					}
				}
			}
		})
	}
}

func TestTemplateVariablesInlineSamplePreviews(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// Verify sample resolution for both formatted and unformatted tokens.
	for _, tc := range []struct {
		field, token, lossless, want string
	}{
		{"download.library_path_format", "{SongName}", "alac", "Nikes"},
		{"download.library_path_format", "{SongNumber:02d}", "alac", "01"},
		{"download.library_path_format", "{ReleaseDate:YYYY.MM.DD}", "alac", "2016.08.20"},
		{"download.library_path_format", "{Codec}", "alac", "ALAC"},
		{"download.library_path_format", "{Codec}", "flac", "FLAC"},
		{"download.music_video_path_format", "{Codec}", "alac", "H264"},
		{"download.music_video_path_format", "{Quality}", "alac", "1080p"},
		{"download.playlist_path_format", "{PlaylistName}", "alac", "Summer Mix"},
		{"download.station_path_format", "{StationName}", "alac", "Frank Ocean Radio"},
	} {
		if got := templateVariableSample(tc.field, tc.token, tc.lossless); got != tc.want {
			t.Errorf("templateVariableSample(%q, %q, %q) = %q, want %q", tc.field, tc.token, tc.lossless, got, tc.want)
		}
	}

	// Exercise the real Variables popover in Settings -> Files and verify that:
	// 1. Sample values appear alongside tokens in the menu.
	// 2. Clicking an item inserts only the raw {token} into the text input.
	a, until := demoApp(t)
	a.GoSettings("files")
	tt := stillTester(a.View, 1280, 1750)
	defer tt.Close()
	tt.Frame()
	until(func() bool { return a.Store.Config.Values != nil })
	for range 6 {
		tt.Frame()
	}

	var libField *configField
	for i := range configFields {
		if configFields[i].key == "download.library_path_format" {
			libField = &configFields[i]
			break
		}
	}
	if libField == nil {
		t.Fatal("download.library_path_format field not found")
	}
	beforeText := valueText(a.configVal(libField.key))

	btnLabel := locales.FieldVariables() + " · " + libField.Label()
	if err := tt.Click(btnLabel); err != nil {
		t.Fatalf("open variables popover %q: %v", btnLabel, err)
	}
	tt.Frame()

	for _, want := range []string{"{SongNumber:02d}", "01", "{SongName}", "Nikes", "{ReleaseYear}", "2016"} {
		if !tt.HasText(want) {
			t.Errorf("variables popover missing %q in %q", want, tt.Texts())
		}
	}

	if err := tt.Click("{SongNumber:02d}"); err != nil {
		t.Fatalf("click {SongNumber:02d}: %v", err)
	}
	tt.Frame()

	afterText := a.set.edit.text[libField.key]
	if !strings.Contains(afterText, "{SongNumber:02d}") {
		t.Fatalf("clicking {SongNumber:02d} did not insert raw token: before=%q after=%q", beforeText, afterText)
	}
	if strings.Contains(afterText, "{SongNumber:02d}01") || strings.Contains(afterText, "01{SongNumber:02d}") {
		t.Fatalf("clicking {SongNumber:02d} leaked sample preview into input: %q", afterText)
	}
}
