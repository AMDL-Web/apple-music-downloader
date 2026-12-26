package outputrule

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const ruleExample = `{
 "version":1,"name":"Library","match":"any",
 "conditions":[{"field":"album","op":"suffix","value":" - Single"},{"field":"album","op":"suffix","value":" - EP"}],
 "actions":[
  {"processor":"text_replace","params":{"match_mode":"regex","pattern":"( - (Single|EP))+$"}},
  {"processor":"join","params":{"separator":"; "}},
  {"processor":"set","params":{"field":"tag","template":"{album_raw}","tag_key":"ORIGINALALBUM"}}],
 "tests":[
  {"name":"Match","input":{"album":"Sky - EP","album_artist":"A & B","album_artists":["A","B"],"title":"Song","song_number":9,"album_id":"17"},
   "expect":{"matched":true,"tags":{"ALBUM":"Sky","ALBUMARTIST":"A; B","ORIGINALALBUM":"Sky - EP"},"album_folder":"A; B/Sky","collision_folder":"A; B/Sky [17]","track_file":"09. Song.m4a","path_changed":true}},
  {"name":"Keep","input":{"album":"Sky - EP (Live)","artist":"Simon & Garfunkel"},
   "expect":{"matched":false,"path_changed":false,"tags":{"ALBUM":"Sky - EP (Live)","ORIGINALALBUM":null,"ARTIST":"Simon & Garfunkel"}}}
 ]
}`

func TestAgentCheckAndCorrection(t *testing.T) {
	t.Parallel()
	wrong := strings.Replace(ruleExample, "(Single|EP)", "Single", 1)
	first, err := CheckDocument(wrong)
	if err != nil || first.Verified || len(first.Results) != 2 || !first.Results[1].Passed {
		t.Fatalf("expected a failed assertion and an unaffected counterexample: %+v %v", first, err)
	}
	if !strings.Contains(first.ErrorText(), "/tests/0/expect/tags/ALBUM") || !strings.Contains(first.ErrorText(), "expected Sky, got Sky - EP") {
		t.Fatalf("no actionable mismatch: %s", first.ErrorText())
	}
	fixed, err := CheckDocument("```json\r\n" + ruleExample + "\r\n```\r\n")
	if err != nil || !fixed.Verified || len(fixed.Results) != 2 || fixed.ErrorText() != "" {
		t.Fatalf("fixed rule: %+v %v", fixed, err)
	}
	if fixed.Document.Actions[0].Params["apply_to"] != "both" || fixed.Document.Actions[1].Params["separator"] != "; " {
		t.Fatal("missing defaults or spaces")
	}
	round, err := CheckDocument(fixed.Document.JSON())
	if err != nil || !reflect.DeepEqual(round, fixed) {
		t.Fatalf("changed after copying: %v\n%s", err, fixed.Document.JSON())
	}
}

func TestCheckUsesOnlyExplicitTestInputs(t *testing.T) {
	t.Parallel()
	plain := Document{
		Version:    DocumentVersion,
		Conditions: []Condition{{Field: "alac_status", Op: "eq", Value: "damaged"}},
		Actions: []Action{{Processor: ProcessorSet, Params: map[string]string{
			"field": FieldTag, "tag_key": "ROONTRACKTAG", "template": "ALAC Broken", "mode": "set",
		}}},
	}
	unchecked, err := Check(plain)
	if err != nil || unchecked.Verified || unchecked.Results == nil || len(unchecked.Results) > 0 || unchecked.ErrorText() != "" {
		t.Fatalf("unchecked: %+v %v", unchecked, err)
	}
	plain.Tests = []TestCase{
		{Input: &TestInput{Sample: Sample{Title: "Clean"}}, Expect: Expectation{Matched: new(false), Tags: map[string]*string{"ROONTRACKTAG": nil}}},
		{Input: &TestInput{Sample: Sample{ReleaseDate: "2020-06-12"}}, Expect: Expectation{Tags: map[string]*string{"DATE": new("2020-06-12"), "RELEASETIME": nil}}},
		{Input: &TestInput{Sample: Sample{TrackReleaseDate: "2020-03-09"}}, Expect: Expectation{Tags: map[string]*string{"DATE": new("2020-03-09"), "RELEASETIME": new("2020-03-09")}}},
		{Input: &TestInput{Sample: Sample{Title: "Damaged", ALACBroken: "result=damaged; frames=123"}}, Expect: Expectation{Matched: new(true), Tags: map[string]*string{"ROONTRACKTAG": new("ALAC Broken")}}},
	}
	r, err := Check(plain)
	if err != nil || !r.Verified {
		t.Fatalf("%s: %v", r.ErrorText(), err)
	}
	if got := r.Results[0].Actual.AfterTags; !reflect.DeepEqual(got, map[string]string{"TITLE": "Clean", "TITLESORT": "Clean"}) {
		t.Fatalf("unexpected demo data: %#v", got)
	}
	base := presetDocument(t, "strip_album_suffix").Rule("strip", true)
	draft := presetDocument(t, "artist_separator").Rule("", true)
	a, _ := Preview([]Rule{base}, PreviewInput{DraftRule: &draft, Isolated: true})
	b, _ := Preview([]Rule{base}, PreviewInput{DraftRule: &draft})
	if a.AfterTags["ALBUM"] != "Midnight - Single" || b.AfterTags["ALBUM"] != "Midnight" {
		t.Fatalf("isolated %v vs combined %v", a, b)
	}
}

func TestDocumentRejectsAmbiguousInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ key, value, where string }{
		{`"version":1`, `"version":2`, "/version"},
		{`"version":1`, `"version":1,"version":1`, "version"},
		{`"version":1`, `"id":"existing","version":1`, "id"},
		{`"version":1`, `"enabled":true,"version":1`, "enabled"},
		{`"actions"`, `"Actions"`, "Actions"},
		{`"album_folder"`, `"unknown"`, "unknown"},
		{`"separator":"; "`, `"separator":null`, "/actions/1/params/separator"},
		{`"separator":"; "`, `"separator":23`, "/actions/1/params/separator"},
		{`"separator":"; "`, `"separator":"x","separator":"y"`, "separator"},
		{`"params":{"separator":"; "}`, `"params":{"seperator":"; "}`, "/actions/1/params"},
		{`"pattern":"( - (Single|EP))+$"`, `"pattern":"["`, "/actions/0/params"},
		{`"{album_raw}"`, `"{invented}"`, "/actions/2/params/template"},
		{`"song_number":9`, `"song_number":-1`, "/tests/0/input/song_number"},
		{`"song_number":9`, `"library_path_format":"{ArtistName}/{SongName}"`, "/tests/0/input/library_path_format"},
	} {
		_, err := CheckDocument(strings.Replace(ruleExample, tc.key, tc.value, 1))
		var invalid InvalidError
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), tc.where) {
			t.Errorf("expected location %q for %q, got %v", tc.where, tc.value, err)
		}
	}
	for _, raw := range []string{
		ruleExample + "{}", "prefix\n" + ruleExample, "```json\n" + ruleExample + "\n```\n```json\n{}\n```", strings.Repeat(" ", MaxDocumentBytes) + ruleExample,
		`{"version":1,"actions":[]}`,
		`{"version":1,"actions":[{"processor":"map_tag"}]}`,
		`{"version":1,"actions":[{"processor":"write_tag","params":{"tag_key":"X","template":"v"}}]}`,
		`{"version":1,"actions":[{"processor":"format_date_tag","params":{"format":"YYYY"}}]}`,
		`{"version":1,"actions":[{"processor":"artist_separator","params":{"separator":"; "}}]}`,
		`{"version":1,"actions":[{"processor":"strip_album_suffix"}]}`,
		`{"version":1,"actions":[{"processor":"tag_on_alac_damage"}]}`,
		`{"version":1,"actions":[{"processor":"template","params":{"template":"{album}"}}]}`,
		`{"version":1,"actions":[{"processor":"set","params":{"field":"tag","tag_key":"ORIGINALALBUM","template":"{album_raw}"}}],"tests":[{"input":{},"expect":{}}]}`,
		`{"version":1,"actions":[{"processor":"set","params":{"field":"tag","tag_key":"ORIGINALALBUM","template":"{album_raw}"}}],"tests":[{"input":{},"expect":{"tags":{"title":""}}}]}`,
	} {
		if _, err := CheckDocument(raw); err == nil {
			t.Errorf("accepted invalid document %.80q", raw)
		}
	}
}

func TestCheckCannotPassMissingLowercaseTagWhenPresent(t *testing.T) {
	t.Parallel()
	r, err := CheckDocument(`{"version":1,"actions":[{"processor":"set","params":{"field":"tag","tag_key":"ORIGINALALBUM","template":"{album_raw}"}}],"tests":[{"input":{"album":"A"},"expect":{"tags":{"originalalbum":null}}}]}`)
	if err != nil || r.Verified || len(r.Results[0].Differences) != 1 {
		t.Fatalf("case alias hid existing tag: %v %s", err, r.ErrorText())
	}
}

func TestCheckedImportIsAtomicAndKeepsIndependentTests(t *testing.T) {
	t.Parallel()
	st := &memStore{}
	m, err := NewManager(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	raw := ruleExample
	wrong := strings.Replace(raw, `"song_number":9`, `"song_number":10`, 1)
	for _, p := range []RulePatch{
		{Document: &wrong}, {Document: &raw, Conditions: []Condition{}}, {Document: new(`{"version":99}`)},
	} {
		if _, err = m.Put(ctx, "keep", p); err == nil || len(m.List().Rules) != 0 || len(st.data) != 0 {
			t.Fatalf("invalid import wrote a rule: %v", err)
		}
	}
	var wg sync.WaitGroup
	var created atomic.Int32
	for range 6 {
		wg.Go(func() {
			_, err := m.Put(ctx, "keep", RulePatch{Document: &raw, CreateOnly: true})
			if err == nil {
				created.Add(1)
			} else if !errors.Is(err, ErrAlreadyExists) {
				t.Errorf("unexpected import error %v", err)
			}
		})
	}
	wg.Wait()
	if created.Load() != 1 || len(st.order) != 1 || len(st.data) != 1 {
		t.Fatalf("created %d times: %v", created.Load(), st.order)
	}
	r := m.List().Rules[0]
	copy := r.Document()
	copy.Tests[0].Input.AlbumArtists[0] = "mutated"
	*copy.Tests[0].Expect.Tags["ALBUM"] = "mutated"
	*copy.Tests[0].Expect.Matched = false
	r.Tests[0].Input.Album = "mutated"
	after := m.List().Rules[0]
	checked, err := Check(after.Document())
	if err != nil || !checked.Verified {
		t.Fatalf("snapshot leaked: %v %s", err, checked.ErrorText())
	}
	original := string(st.data["keep"])
	if _, err = m.Put(ctx, "keep", RulePatch{Actions: []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "ORIGINALALBUM", "template": "{album_raw}"}}}}); err == nil || string(st.data["keep"]) != original {
		t.Fatalf("invalidated saved tests: %v", err)
	}
	if _, err = m.Put(ctx, "keep", RulePatch{Actions: []Action{}}); err == nil {
		t.Fatal("saved actionless rule")
	}
	if _, err = m.Put(ctx, "keep", RulePatch{Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	doc := presetDocument(t, "format_date_tag").JSON()
	updated, err := m.Put(ctx, "keep", RulePatch{Document: &doc})
	if err != nil || updated.Enabled || len(updated.Tests) != 0 || len(updated.Conditions) != 0 {
		t.Fatalf("replacement leaked old state: %+v %v", updated, err)
	}
	b, err := json.Marshal(updated.Document())
	if err != nil || strings.Contains(string(b), `"enabled"`) || strings.Contains(string(b), `"id"`) {
		t.Fatal("shared identity or activation")
	}
}

func TestPreviewReportsDisabledDraftCondition(t *testing.T) {
	t.Parallel()
	draft := presetDocument(t, "strip_album_suffix").Rule("inactive", false)
	draft.Conditions = []Condition{{Field: "album", Op: "eq", Value: "Other"}}
	report, err := Preview(nil, PreviewInput{DraftRule: &draft, Sample: Sample{Album: "Sky - EP"}})
	if err != nil || report.Matched == nil || *report.Matched || report.PathChanged {
		t.Fatalf("disabled draft preview: %+v %v", report, err)
	}
}

func TestProcessingRuleReplacementBoundAndUnmatchedText(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"literal", "regex"} {
		d := Document{Version: 1, Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"match_mode": mode, "pattern": "x", "replacement": "xxx"}}}, Tests: []TestCase{
			{Input: &TestInput{Sample: Sample{Album: "  A  "}}, Expect: Expectation{Tags: map[string]*string{"ALBUM": new("  A  ")}}},
			{Input: &TestInput{Sample: Sample{Album: strings.Repeat("x", 30000)}}, Expect: Expectation{PathChanged: new(false)}},
		}}
		result, err := Check(d)
		if err != nil || !result.Verified || len(result.Results[1].Actual.AfterTags["ALBUM"]) != 30000 {
			t.Errorf("unexpected %s replacement: %v %s", mode, err, result.ErrorText())
		}
	}
}

func TestDocumentAtByteLimitRoundTrips(t *testing.T) {
	t.Parallel()
	d := Document{
		Version:    1,
		Name:       "MaxSize",
		Match:      "all",
		Conditions: []Condition{{Field: "album", Op: "eq", Value: "x"}},
		Actions:    []Action{dateAction(yearPattern)},
	}
	d.Conditions[0].Value = strings.Repeat("x", MaxDocumentBytes-len(d.JSON()))
	report, err := CheckDocument(d.JSON())
	if err != nil {
		t.Fatal(err)
	}
	if again, err := CheckDocument(report.Document.JSON()); err != nil || !reflect.DeepEqual(report, again) {
		t.Fatalf("normalized document cannot be imported again: %v", err)
	}
	manager, err := NewManager(nil, []Rule{report.Document.Rule("max-size", true)})
	if err != nil {
		t.Fatal(err)
	}
	if toggled, err := manager.Put(t.Context(), "max-size", RulePatch{Enabled: new(false)}); err != nil || toggled.Enabled {
		t.Fatalf("toggle failed: %v", err)
	}
}

func TestValidateIDRejectsReservedEndpoints(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"catalog", "check", "CHECK", "order", "preview", "import", "export", "samples", "SAMPLES"} {
		if err := ValidateID(id); err == nil {
			t.Errorf("ValidateID(%q) accepted reserved endpoint id", id)
		}
	}
	if err := ValidateID("check-album"); err != nil {
		t.Errorf("ValidateID(check-album) rejected valid id: %v", err)
	}
}

func TestGuideURLForVersion(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]string{
		"":                        guideRawBase + "refs/heads/main" + guideDocPath,
		"dev":                     guideRawBase + "refs/heads/main" + guideDocPath,
		"v0.0.0-ci":               guideRawBase + "refs/heads/main" + guideDocPath,
		"v2.4.0-dirty":            guideRawBase + "refs/heads/main" + guideDocPath,
		"v2.4.0-15-gb2e25aed":     guideRawBase + "refs/heads/main" + guideDocPath,
		"v2.4.0-rc.1-2-g1234abcd": guideRawBase + "refs/heads/main" + guideDocPath,
		"v2.5.0":                  guideRawBase + "refs/tags/v2.5.0" + guideDocPath,
		"v2.5.0-rc.1":             guideRawBase + "refs/tags/v2.5.0-rc.1" + guideDocPath,
		"v2.5.0-beta.2":           guideRawBase + "refs/tags/v2.5.0-beta.2" + guideDocPath,
	} {
		if got := guideURLForVersion(version); got != want {
			t.Errorf("guideURLForVersion(%q) = %q, want %q", version, got, want)
		}
	}
}

func TestRegexOverflowDoesNotRestoreARemovedTag(t *testing.T) {
	t.Parallel()
	d := Document{Version: 1, Actions: []Action{
		{Processor: "remove_tag", Params: map[string]string{"tag_key": "TITLE"}},
		{Processor: "text_replace", Params: map[string]string{"field": "tag", "tag_key": "TITLE", "match_mode": "regex", "pattern": "X", "replacement": strings.Repeat("Y", 4096), "on_empty": "original"}},
	}, Tests: []TestCase{{
		Input:  &TestInput{Sample: Sample{Title: strings.Repeat("X", 17)}},
		Expect: Expectation{Tags: map[string]*string{"TITLE": nil}},
	}}}
	if got, err := Check(d); err != nil || !got.Verified {
		t.Fatalf("overflow restored a deleted tag: %v %s", err, got.ErrorText())
	}
}

func TestPreviewDraftRuleAcceptsDocumentDefaultsEnabledAndDoesNotFakeDisabledMatch(t *testing.T) {
	t.Parallel()

	// 1. Portable Document (with version: 1, no enabled) unmarshals cleanly into
	// PreviewInput and defaults Enabled=true so actions run.
	var in PreviewInput
	rawDoc := `{"album":"Sky - EP","draft_rule":` + ruleExample + `}`
	if err := json.Unmarshal([]byte(rawDoc), &in); err != nil {
		t.Fatalf("unmarshal portable document draft_rule: %v", err)
	}
	if in.DraftRule == nil || !in.DraftRule.Enabled {
		t.Fatalf("portable document draft_rule Enabled = %+v, want true", in.DraftRule)
	}
	res, err := Preview(nil, in)
	if err != nil {
		t.Fatalf("Preview(portable document): %v", err)
	}
	if res.Matched == nil || !*res.Matched || res.AfterTags["ALBUM"] != "Sky" {
		t.Fatalf("portable document preview = %+v, want matched=true and ALBUM=Sky", res)
	}

	// 2. Rule JSON omitting "enabled" defaults to Enabled=true so actions execute.
	var omitted PreviewInput
	if err := json.Unmarshal([]byte(`{
		"album":"Sky - EP",
		"draft_rule":{"name":"Strip","actions":[{"processor":"text_replace","params":{"field":"album","match_mode":"regex","pattern":" - EP$","replacement":"","apply_to":"both"}}]}
	}`), &omitted); err != nil {
		t.Fatalf("unmarshal rule without enabled: %v", err)
	}
	resOmitted, err := Preview(nil, omitted)
	if err != nil || resOmitted.Matched == nil || !*resOmitted.Matched || resOmitted.AfterTags["ALBUM"] != "Sky" {
		t.Fatalf("omitted enabled preview = %+v (err=%v), want matched=true and ALBUM=Sky", resOmitted, err)
	}

	// 3. Explicit enabled: false skips actions AND reports matched=false (never
	// lying matched=true while leaving tags/paths untouched).
	var disabled PreviewInput
	if err := json.Unmarshal([]byte(`{
		"album":"Sky - EP",
		"draft_rule":{"name":"Strip","enabled":false,"conditions":[{"field":"album","op":"suffix","value":" - EP"}],"actions":[{"processor":"text_replace","params":{"field":"album","match_mode":"regex","pattern":" - EP$","replacement":"","apply_to":"both"}}]}
	}`), &disabled); err != nil {
		t.Fatalf("unmarshal disabled draft_rule: %v", err)
	}
	resDisabled, err := Preview(nil, disabled)
	if err != nil {
		t.Fatalf("Preview(disabled): %v", err)
	}
	if resDisabled.Matched == nil || *resDisabled.Matched || resDisabled.PathChanged || resDisabled.AfterTags["ALBUM"] != "Sky - EP" {
		t.Fatalf("disabled draft preview = %+v, want matched=false and untouched ALBUM", resDisabled)
	}

	// 4. LibraryPreviewRequest also accepts portable Document and rejects bad version.
	var libReq LibraryPreviewRequest
	if err := json.Unmarshal([]byte(`{"draft_rule":`+ruleExample+`}`), &libReq); err != nil {
		t.Fatalf("unmarshal LibraryPreviewRequest document: %v", err)
	}
	if libReq.DraftRule == nil || !libReq.DraftRule.Enabled {
		t.Fatalf("LibraryPreviewRequest draft_rule = %+v, want enabled=true", libReq.DraftRule)
	}
	var badVer PreviewInput
	err = json.Unmarshal([]byte(`{"draft_rule":{"version":2,"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}}`), &badVer)
	var invalid InvalidError
	if !errors.As(err, &invalid) {
		t.Fatalf("bad version error = %v, want InvalidError", err)
	}
}
