package outputrule

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/text/unicode/norm"
)

func TestTier1AuthoritativeFieldsAndOperators(t *testing.T) {
	t.Parallel()
	doc := `{
		"version": 1,
		"name": "Hi-Res Japanese Classics",
		"match": "all",
		"conditions": [
			{"field": "genres", "op": "in", "values": ["Classical", "J-Pop"]},
			{"field": "audio_traits", "op": "in", "values": ["hi-res-lossless"]},
			{"field": "apple_digital_master", "op": "not_empty"},
			{"field": "disc_count", "op": "ge", "value": "2"},
			{"field": "track_number", "op": "le", "value": "5"}
		],
		"actions": [
			{"processor": "set", "params": {"field": "tag", "tag_key": "ROONTRACKTAG", "template": "Hi-Res ADM · Disc {disc_number}/{disc_count}", "mode": "append"}},
			{"processor": "join", "params": {"field": "tag", "source": "genres", "tag_key": "ALLGENRES", "separator": " / ", "max_items": "2", "overflow": " +"}}
		],
		"tests": [
			{
				"name": "Matches exact traits and genres",
				"input": {
					"album": "Symphony", "title": "Mov 1", "genres": ["Music", "J-Pop", "Anime"],
					"audio_traits": ["lossless", "hi-res-lossless"], "apple_digital_master": true,
					"disc_number": 1, "disc_count": 2, "track_number": 3
				},
				"expect": {
					"matched": true, "path_changed": false,
					"tags": {
						"GENRE": "J-Pop",
						"ROONTRACKTAG": "Hi-Res ADM · Disc 1/2",
						"ALLGENRES": "Music / J-Pop +"
					}
				}
			},
			{
				"name": "Plain lossless does not match hi-res-lossless",
				"input": {
					"album": "Symphony", "title": "Mov 2", "genres": ["Classical"],
					"audio_traits": ["lossless"], "apple_digital_master": true,
					"disc_number": 1, "disc_count": 2, "track_number": 2
				},
				"expect": {
					"matched": false, "path_changed": false,
					"tags": {"ROONTRACKTAG": null, "ALLGENRES": null}
				}
			}
		]
	}`
	res, err := CheckDocument(doc)
	if err != nil || !res.Verified {
		t.Fatalf("CheckDocument failed: err=%v diff=%s", err, res.ErrorText())
	}
}

func TestTier1TypeAndStageValidation(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		// Boolean fields reject eq "false" and text/numeric ops.
		`{"version":1,"conditions":[{"field":"has_lyrics","op":"eq","value":"false"}],"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`,
		`{"version":1,"conditions":[{"field":"is_compilation","op":"ne","value":"true"}],"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`,
		// List fields reject substring contains to avoid lossless matching hi-res-lossless.
		`{"version":1,"conditions":[{"field":"audio_traits","op":"contains","value":"lossless"}],"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`,
		// in/not_in require values array, not scalar value.
		`{"version":1,"conditions":[{"field":"genre","op":"in","value":"Pop"}],"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`,
		`{"version":1,"conditions":[{"field":"genre","op":"eq","values":["Pop"]}],"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`,
		// Numeric ops reject text fields.
		`{"version":1,"conditions":[{"field":"album","op":"ge","value":"1"}],"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`,
		// Track-level authoritative fields cannot determine album folders.
		`{"version":1,"conditions":[{"field":"content_rating","op":"eq","value":"explicit"}],"actions":[{"processor":"set","params":{"field":"album","template":"{album} [E]","apply_to":"both"}}]}`,
		`{"version":1,"conditions":[{"field":"track_count","op":"gt","value":"10"}],"actions":[{"processor":"set","params":{"field":"album","template":"{album}","apply_to":"paths"}}]}`,
		`{"version":1,"actions":[{"processor":"set","params":{"field":"album","template":"{album} ({disc_number})","apply_to":"paths"}}]}`,
		// join overflow requires max_items.
		`{"version":1,"actions":[{"processor":"join","params":{"field":"source","separator":"; ","overflow":" et al."}}]}`,
	} {
		if _, err := CheckDocument(bad); err == nil {
			t.Errorf("expected error for invalid rule %s", bad)
		}
	}

	// Album-wide fields (is_compilation, album_track_count) ARE allowed for album folders.
	okDoc := `{
		"version": 1,
		"conditions": [
			{"field": "is_compilation", "op": "not_empty"},
			{"field": "album_track_count", "op": "ge", "value": "20"}
		],
		"actions": [
			{"processor": "set", "params": {"field": "album", "template": "{album} (Compilation)", "apply_to": "paths"}}
		],
		"tests": [{
			"input": {"album": "Hits", "album_artist": "Various Artists", "title": "Song", "is_compilation": true, "album_track_count": 24},
			"expect": {"matched": true, "album_folder": "Various Artists/Hits (Compilation)", "tags": {"ALBUM": "Hits"}}
		}]
	}`
	if res, err := CheckDocument(okDoc); err != nil || !res.Verified {
		t.Fatalf("album-wide compilation rule failed: %v %s", err, res.ErrorText())
	}
}

func TestJoinMaxItemsAndOverflow(t *testing.T) {
	t.Parallel()
	doc := `{
		"version": 1,
		"actions": [
			{"processor": "join", "params": {"field": "source", "targets": "artist,album_artist", "separator": ", ", "max_items": "2", "overflow": " et al.", "apply_to": "paths"}},
			{"processor": "join", "params": {"field": "tag", "source": "audio_traits", "tag_key": "TRAITS", "separator": " · "}}
		],
		"tests": [
			{
				"name": "Truncates 3 artists on path only",
				"input": {"album": "Collab", "title": "Track", "artists": ["A", "B", "C"], "album_artists": ["A", "B", "C"], "audio_traits": ["lossless", "atmos"]},
				"expect": {
					"album_folder": "A, B et al/Collab",
					"tags": {"ARTIST": "A & B & C", "ALBUMARTIST": "A & B & C", "TRAITS": "lossless · atmos"}
				}
			},
			{
				"name": "Two artists stay intact without overflow",
				"input": {"album": "Duo", "title": "Track", "artists": ["A", "B"], "album_artists": ["A", "B"]},
				"expect": {
					"album_folder": "A, B/Duo",
					"tags": {"ARTIST": "A & B"}
				}
			}
		]
	}`
	if res, err := CheckDocument(doc); err != nil || !res.Verified {
		t.Fatalf("join max_items failed: %v %s", err, res.ErrorText())
	}
}

func TestTier2ExtractMapAndNormalizePrimitives(t *testing.T) {
	t.Parallel()
	doc := `{
		"version": 1,
		"name": "Normalize, map genre and extract guest",
		"actions": [
			{"processor": "normalize", "params": {"field": "title", "apply_to": "both", "ops": "nfc,width,space"}},
			{"processor": "map", "params": {"field": "genre", "apply_to": "tags", "case_sensitive": "false"}, "entries": {"J-Pop": "日本流行", "Hip-Hop/Rap": "嘻哈"}},
			{"processor": "extract", "params": {"field": "tag", "tag_key": "GUEST", "from": "title", "pattern": "(?i)\\((?:feat|ft)\\. ([^)]+)\\)", "output": "$1", "mode": "set"}}
		],
		"tests": [
			{
				"name": "Normalizes fullwidth/NFD, maps genre, extracts guest",
				"input": {"album": "A", "album_artist": "Art", "title": "か\u3099　Song　（feat.   Luna）", "genre": "j-pop"},
				"expect": {
					"track_file": "01. が Song (feat. Luna).m4a",
					"tags": {"TITLE": "が Song (feat. Luna)", "GENRE": "日本流行", "GUEST": "Luna"}
				}
			},
			{
				"name": "Unmatched extract skips writing and unmatched map keeps genre",
				"input": {"album": "A", "album_artist": "Art", "title": "Plain Song", "genre": "Jazz"},
				"expect": {
					"path_changed": false,
					"tags": {"TITLE": "Plain Song", "GENRE": "Jazz", "GUEST": null}
				}
			}
		]
	}`
	if res, err := CheckDocument(doc); err != nil || !res.Verified {
		t.Fatalf("tier 2 primitives failed: %v %s", err, res.ErrorText())
	}

	// Verify map validation errors.
	for _, bad := range []string{
		`{"version":1,"actions":[{"processor":"map","params":{"field":"genre"}}]}`,
		`{"version":1,"actions":[{"processor":"map","params":{"field":"genre","case_sensitive":"false"},"entries":{"Pop":"流行","pop":"流行2"}}]}`,
		`{"version":1,"actions":[{"processor":"set","params":{"field":"album","template":"X"},"entries":{"a":"b"}}]}`,
		`{"version":1,"actions":[{"processor":"extract","params":{"field":"album","from":"title","pattern":"(.*)","apply_to":"paths"}}]}`,
	} {
		if _, err := CheckDocument(bad); err == nil {
			t.Errorf("expected validation failure for %s", bad)
		}
	}
}

type failingRuleStore struct {
	memStore
	failAfter int
	writes    int
}

func (f *failingRuleStore) UpsertOutputRule(ctx context.Context, id string, raw []byte) error {
	return f.UpsertOutputRules(ctx, []StoredRule{{ID: id, RuleJSON: raw}})
}

func (f *failingRuleStore) UpsertOutputRules(ctx context.Context, entries []StoredRule) error {
	for i := range entries {
		f.writes++
		if f.failAfter > 0 && f.writes > f.failAfter {
			return errors.New("simulated disk full")
		}
		_ = i
	}
	return f.memStore.UpsertOutputRules(ctx, entries)
}

func TestRuleBundleCheckExportAndAtomicImport(t *testing.T) {
	t.Parallel()
	bundleJSON := `{
		"version": 1,
		"rules": [
			{
				"version": 1,
				"name": "Clean suffixes",
				"actions": [{"processor": "text_replace", "params": {"field": "album", "match_mode": "regex", "pattern": "( - (Single|EP))+$", "replacement": "", "apply_to": "both"}}],
				"tests": [{"name": "EP", "input": {"album": "Sky - EP", "album_artist": "A", "title": "Intro"}, "expect": {"album_folder": "A/Sky", "tags": {"ALBUM": "Sky"}}}]
			},
			{
				"version": 1,
				"name": "Mark damaged ALAC",
				"conditions": [{"field": "alac_status", "op": "eq", "value": "damaged"}],
				"actions": [{"processor": "set", "params": {"field": "tag", "tag_key": "ROONTRACKTAG", "template": "ALAC Broken", "mode": "append"}}]
			}
		],
		"tests": [
			{
				"name": "Combined chain",
				"input": {"album": "Sky - Single", "album_artist": "A", "title": "Intro", "alac_broken": "result=damaged; frames=10"},
				"expect": {"album_folder": "A/Sky", "tags": {"ALBUM": "Sky", "ROONTRACKTAG": "ALAC Broken"}}
			}
		]
	}`

	res, err := CheckText("```json\n" + bundleJSON + "\n```")
	if err != nil || res.Kind != "bundle" || !res.Verified || len(res.Rules) != 2 || len(res.Results) != 1 {
		t.Fatalf("CheckText bundle = %+v, err=%v", res, err)
	}

	// Mixed actions + rules must fail.
	if _, err := CheckText(`{"version":1,"actions":[],"rules":[]}`); err == nil {
		t.Fatal("accepted mixed single rule + bundle")
	}

	// Bundle chain test forbids matched.
	badChain := strings.Replace(bundleJSON, `"expect": {"album_folder": "A/Sky", "tags": {"ALBUM": "Sky", "ROONTRACKTAG": "ALAC Broken"}}`, `"expect": {"matched": true, "album_folder": "A/Sky", "tags": {"ALBUM": "Sky", "ROONTRACKTAG": "ALAC Broken"}}`, 1)
	if _, err := CheckText(badChain); err == nil {
		t.Fatal("accepted matched assertion on bundle chain test")
	}

	// Atomic rollback on store error.
	failing := &failingRuleStore{failAfter: 1}
	mgrFail, err := NewManager(failing, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgrFail.ImportBundle(t.Context(), bundleJSON); err == nil {
		t.Fatal("expected store failure")
	}
	if len(mgrFail.List().Rules) != 0 || len(failing.data) != 0 {
		t.Fatalf("rollback leaked rules: live=%d stored=%d", len(mgrFail.List().Rules), len(failing.data))
	}

	// Clean import + ExportBundle roundtrip.
	st := &memStore{}
	mgr, err := NewManager(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	added, err := mgr.ImportBundle(t.Context(), bundleJSON)
	if err != nil || len(added) != 2 || added[0].ID != "clean-suffixes" || added[1].ID != "mark-damaged-alac" {
		t.Fatalf("ImportBundle: %+v err=%v", added, err)
	}
	exported := ExportBundle(mgr.List().Rules)
	rechecked, err := CheckText(exported.JSON())
	if err != nil || rechecked.Kind != "bundle" || len(rechecked.Rules) != 2 {
		t.Fatalf("exported bundle recheck: %+v err=%v", rechecked, err)
	}
}

func TestFormatFixPromptIncludesErrorsAndSource(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "zh-Hans", "zh-Hant", "ja"} {
		got := FormatFixPrompt(lang, `{"version":1}`, `/tests/0/expect/tags/ALBUM: expected Sky, got Sky - EP`)
		if !strings.Contains(got, `{"version":1}`) || !strings.Contains(got, `expected Sky, got Sky - EP`) {
			t.Errorf("FormatFixPrompt(%q) missing context: %q", lang, got)
		}
	}
}

func TestNormalizeWidthBeforeNFCProducesCanonicalNFC(t *testing.T) {
	t.Parallel()
	doc := `{
		"version": 1,
		"name": "Halfwidth dakuten to NFC",
		"actions": [{"processor": "normalize", "params": {"field": "title", "ops": "nfc,width,space", "apply_to": "both"}}],
		"tests": [
			{"name": "halfwidth ga", "input": {"title": "ｶﾞ　テスト"}, "expect": {"tags": {"TITLE": "ガ テスト"}}}
		]
	}`
	res, err := CheckDocument(doc)
	if err != nil || !res.Verified {
		t.Fatalf("halfwidth dakuten normalize failed: %+v err=%v", res, err)
	}
	got := res.Results[0].Actual.AfterTags["TITLE"]
	if !norm.NFC.IsNormalString(got) {
		t.Fatalf("normalized title %q is not NFC", got)
	}
}

func TestMapRejectsImpossibleIfEmptyMode(t *testing.T) {
	t.Parallel()
	raw := `{"version":1,"actions":[{"processor":"map","params":{"field":"tag","tag_key":"GENRE","mode":"if_empty"},"entries":{"Pop":"流行"}}]}`
	if _, err := CheckDocument(raw); err == nil {
		t.Fatal("accepted map with impossible mode=if_empty")
	}
}

func TestExtractBoundedExpansionSkipsOversizedTemplate(t *testing.T) {
	t.Parallel()
	// 1000 copies of $0 against a 200-byte title would expand to 200 KB (> 64 KiB cap).
	outputTpl := strings.Repeat("$0", 1000)
	rule := Rule{
		ID: "big-extract", Enabled: true,
		Actions: []Action{{
			Processor: ProcessorExtract,
			Params: map[string]string{
				"field": "tag", "tag_key": "BIG", "from": "title",
				"pattern": ".+", "output": outputTpl, "mode": "set",
			},
		}},
	}
	res, err := Preview(nil, PreviewInput{
		DraftRule: &rule, ExactSample: true,
		Sample: Sample{Title: strings.Repeat("a", 200)},
	})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if res.AfterTags["BIG"] != "" {
		t.Fatalf("oversized extract unexpectedly wrote %d bytes", len(res.AfterTags["BIG"]))
	}

	// boundedExpandString must match stdlib regexp.ExpandString including Unicode
	// identifiers ("A-$1曲") and reject malformed brace repetition before bloating.
	re := regexp.MustCompile(`(?P<word>\w+)`)
	src := "Summer"
	m := re.FindStringSubmatchIndex(src)
	for _, tpl := range []string{"A-$1曲", "A-${1}曲", "$0", "${word}", "$$1", "${unclosed", "${01}", "$99", "${}"} {
		want := string(re.ExpandString(nil, tpl, src, m))
		gotBytes, ok := boundedExpandString(re, tpl, src, m, maxValueBytes)
		if !ok || string(gotBytes) != want {
			t.Errorf("boundedExpandString(%q) = (%q, %v), want (%q, true)", tpl, string(gotBytes), ok, want)
		}
	}
	bigSrc := strings.Repeat("x", maxValueBytes)
	bigMatch := []int{0, len(bigSrc)}
	if _, ok := boundedExpandString(regexp.MustCompile(`.+`), "${"+strings.Repeat("$0", 128), bigSrc, bigMatch, maxValueBytes); ok {
		t.Fatal("malformed brace repetition unexpectedly succeeded past maxValueBytes")
	}

	// Duplicate named capture groups must select the first matched group (matching stdlib).
	dupRe := regexp.MustCompile(`(?P<x>a)|(?P<x>b)`)
	dupMatch := dupRe.FindStringSubmatchIndex("b")
	for _, tpl := range []string{"$x", "${x}"} {
		want := string(dupRe.ExpandString(nil, tpl, "b", dupMatch))
		gotBytes, ok := boundedExpandString(dupRe, tpl, "b", dupMatch, maxValueBytes)
		if !ok || string(gotBytes) != want || string(gotBytes) != "b" {
			t.Errorf("duplicate named capture %q = (%q, %v), want (%q, true)", tpl, string(gotBytes), ok, want)
		}
	}
}

func TestPreviewExactSampleOmitsDemoDefaults(t *testing.T) {
	t.Parallel()
	draft := Rule{
		Enabled:    true,
		Conditions: []Condition{{Field: "alac_status", Op: "eq", Value: "damaged"}},
		Actions:    []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "ROONTRACKTAG", "template": "Broken", "mode": "set"}}},
	}
	sample := Sample{AlbumID: "1", SongID: "2", Title: "Quiet Track", Artist: "A", Album: "B", AlbumArtist: "A"}
	exact, err := Preview(nil, PreviewInput{DraftRule: &draft, ExactSample: true, Sample: sample})
	if err != nil {
		t.Fatal(err)
	}
	if exact.Matched == nil || *exact.Matched {
		t.Fatalf("ExactSample should not synthesize alac_status=damaged: %+v", exact)
	}
	if exact.BeforeTags["GENRE"] != "" || exact.BeforeTags["ISRC"] != "" {
		t.Fatalf("ExactSample backfilled demo tags: %+v", exact.BeforeTags)
	}
}

func TestManagerEnforcesBundleCapSoExportAlwaysRoundTrips(t *testing.T) {
	t.Parallel()
	mgr, err := NewManager(&memStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := `{"version":1,"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`
	for i := range MaxBundleRules {
		if _, err := mgr.Put(t.Context(), fmt.Sprintf("r-%02d", i+1), RulePatch{Document: &doc}); err != nil {
			t.Fatalf("Put #%d: %v", i+1, err)
		}
	}
	if _, err := mgr.Put(t.Context(), "r-33", RulePatch{Document: &doc}); err == nil {
		t.Fatal("Manager.Put accepted rule beyond MaxBundleRules")
	}
	if _, err := mgr.ImportBundle(t.Context(), doc); err == nil {
		t.Fatal("Manager.ImportBundle accepted rule beyond MaxBundleRules")
	}
	exported := ExportBundle(mgr.List().Rules)
	if res, err := CheckText(exported.JSON()); err != nil || len(res.Rules) != MaxBundleRules {
		t.Fatalf("exported %d-rule bundle failed CheckText: %+v err=%v", MaxBundleRules, res, err)
	}
}
