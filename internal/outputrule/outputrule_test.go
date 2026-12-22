package outputrule

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestStripAlbumSuffix(t *testing.T) {
	t.Parallel()

	p, err := Compile([]Rule{presetDocument(t, "strip_album_suffix").Rule("strip", true)})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if !p.AffectsPaths() || !p.AffectsAlbumPath() || !p.AffectsTags() {
		t.Fatalf("expected AffectsPaths/Album/Tags true, got paths=%v album=%v tags=%v", p.AffectsPaths(), p.AffectsAlbumPath(), p.AffectsTags())
	}

	cases := []struct {
		in   string
		want string
	}{
		{"Midnight - Single", "Midnight"},
		{"Show - EP", "Show"},
		{"Show - EP  - Single", "Show"},
		{"Show - EP (Live)", "Show - EP (Live)"},
		{"夜に駆ける - Single", "夜に駆ける"},
		{"nameless story EP", "nameless story EP"}, // no dash: preserved
		{"Album - Deluxe", "Album - Deluxe"},       // unrelated suffix: preserved
		{" - Single", " - Single"},                 // empty-result guard
		{" - EP", " - EP"},                         // empty-result guard
	}
	for _, tc := range cases {
		gotPath := p.ApplyOutputForPaths(OutputMetadata{Album: tc.in}).Album
		gotTag := p.ApplyOutputForTags(OutputMetadata{Album: tc.in}).Album
		if gotPath != tc.want || gotTag != tc.want {
			t.Errorf("input %q: got path=%q tag=%q, want %q", tc.in, gotPath, gotTag, tc.want)
		}
	}

	// Scope isolation: tags-only must leave paths unchanged.
	tagsOnly, err := Compile([]Rule{{
		ID:      "strip-tags",
		Enabled: true,
		Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"field": "album", "match_mode": "regex", "pattern": "( - Single)+$", "apply_to": ApplyTags}}},
	}})
	if err != nil {
		t.Fatalf("Compile tagsOnly: %v", err)
	}
	if tagsOnly.AffectsPaths() || tagsOnly.AffectsAlbumPath() {
		t.Fatalf("tags-only rule must not mark AffectsPaths")
	}
	if got := tagsOnly.ApplyOutputForPaths(OutputMetadata{Album: "Foo - Single"}).Album; got != "Foo - Single" {
		t.Fatalf("tags-only modified path album: %q", got)
	}
	if got := tagsOnly.ApplyOutputForTags(OutputMetadata{Album: "Foo - Single"}).Album; got != "Foo" {
		t.Fatalf("tags-only failed to strip tag album: %q", got)
	}
	if got := tagsOnly.ApplyOutputForTags(OutputMetadata{Album: "Foo - EP"}).Album; got != "Foo - EP" {
		t.Fatalf("single-only stripped EP: %q", got)
	}
}

func TestTextReplace(t *testing.T) {
	t.Parallel()

	p, err := Compile([]Rule{
		{
			ID:      "deluxe",
			Enabled: true,
			Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{
				"field":       "album",
				"apply_to":    ApplyBoth,
				"match_mode":  "regex",
				"pattern":     `\s*\(Deluxe(?: Edition)?\)$`,
				"replacement": "",
			}}},
		},
		{
			ID:      "prefix",
			Enabled: true,
			Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{
				"field":       "title",
				"apply_to":    ApplyTags,
				"match_mode":  "prefix",
				"pattern":     "[Live] ",
				"replacement": "Live: ",
			}}},
		},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	in := OutputMetadata{Title: "[Live] Intro", Album: "After Hours (Deluxe Edition)"}
	gotPath := p.ApplyOutputForPaths(in)
	if gotPath.Album != "After Hours" || gotPath.Title != "[Live] Intro" {
		t.Fatalf("unexpected path output: %+v", gotPath)
	}
	gotTag := p.ApplyOutputForTags(in)
	if gotTag.Album != "After Hours" || gotTag.Title != "Live: Intro" {
		t.Fatalf("unexpected tag output: %+v", gotTag)
	}

	// Empty-result guard protects required fields.
	wipe, err := Compile([]Rule{{
		ID:      "wipe",
		Enabled: true,
		Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{
			"field":       "album",
			"apply_to":    ApplyBoth,
			"match_mode":  "literal",
			"pattern":     "OnlyName",
			"replacement": "",
		}}},
	}})
	if err != nil {
		t.Fatalf("Compile wipe: %v", err)
	}
	if got := wipe.ApplyOutputForTags(OutputMetadata{Album: "OnlyName"}).Album; got != "OnlyName" {
		t.Fatalf("empty-result guard failed, got %q", got)
	}

	// Invalid regex rejected.
	if _, err := Compile([]Rule{{
		ID:      "bad-re",
		Enabled: true,
		Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{
			"field":      "album",
			"apply_to":   ApplyTags,
			"match_mode": "regex",
			"pattern":    "[unclosed",
		}}},
	}}); err == nil {
		t.Fatalf("expected invalid regex error")
	}
}

func TestTagsStageProcessorsAndChaining(t *testing.T) {
	t.Parallel()

	p, err := Compile([]Rule{
		{
			ID:      "strip",
			Enabled: true,
			Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"field": "album", "match_mode": "regex", "pattern": "( - (Single|EP))+$", "apply_to": ApplyBoth}}},
		},
		{
			ID:      "date-year",
			Enabled: true,
			Actions: []Action{dateAction(yearPattern)},
		},
		{
			ID:         "roon-alac",
			Enabled:    true,
			Conditions: []Condition{{Field: "alac_status", Op: "eq", Value: "damaged"}},
			Actions:    []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "ROONTRACKTAG", "template": "ALAC Broken ({alac_format})", "mode": "append"}}},
		},
		{
			ID:      "preserve-raw",
			Enabled: true,
			Actions: []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "template": "{album_raw}", "tag_key": "ORIGALBUM", "mode": "set"}}},
		},
		{
			ID:      "static-source",
			Enabled: true,
			Actions: []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "template": "Apple Music", "tag_key": "SOURCE", "mode": "if_empty"}}},
		},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	raw := OutputMetadata{Album: "Midnight - Single", Title: "Midnight", Artist: "A", AlbumArtist: "A"}
	tagOut := p.ApplyOutputForTags(raw)
	if tagOut.Album != "Midnight" {
		t.Fatalf("expected stripped album, got %q", tagOut.Album)
	}
	tags := TagSet{
		Title:     tagOut.Title,
		Album:     tagOut.Album,
		AlbumSort: tagOut.Album,
		Date:      "2026-04-12",
		Custom:    map[string]string{"RELEASETIME": "2026-04-12", "ROONTRACKTAG": "Hi-Res"},
	}
	p.ApplyTags(&tags, TagContext{
		Raw:         raw,
		Transformed: tagOut,
		ReleaseDate: "2026-04-12",
		ALACBroken:  "result=damaged; noEnd=1; format=24/96000; by=amdl",
		ALACStatus:  "damaged",
		ALACFormat:  "24/96000",
	})

	if tags.Date != "2026" {
		t.Errorf("Date = %q, want 2026", tags.Date)
	}
	if got := tags.Get("RELEASETIME"); got != "2026-04-12" {
		t.Errorf("RELEASETIME mutated: %q", got)
	}
	if got := tags.Get("ROONTRACKTAG"); got != "Hi-Res; ALAC Broken (24/96000)" {
		t.Errorf("ROONTRACKTAG = %q", got)
	}
	if got := tags.Get("ORIGALBUM"); got != "Midnight - Single" {
		t.Errorf("ORIGALBUM = %q, want raw album", got)
	}
	if got := tags.Get("SOURCE"); got != "Apple Music" {
		t.Errorf("SOURCE = %q", got)
	}

	// Clean tracks must not receive ALAC damage tag.
	clean := TagSet{Date: "2026-04-12"}
	p.ApplyTags(&clean, TagContext{Raw: raw, Transformed: tagOut, ReleaseDate: "2026-04-12"})
	if got := clean.Get("ROONTRACKTAG"); got != "" {
		t.Errorf("clean track got ROONTRACKTAG=%q", got)
	}
}

func TestPreview(t *testing.T) {
	t.Parallel()

	draft := Rule{
		ID:      "strip",
		Enabled: true,
		Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"field": "album", "match_mode": "regex", "pattern": "( - (Single|EP))+$", "apply_to": ApplyBoth}}},
	}
	res, err := Preview(nil, PreviewInput{DraftRule: &draft, Sample: Sample{Album: "Midnight - Single", AlbumArtist: "Ado", AlbumID: "123456"}})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if !res.PathChanged || res.AfterAlbumFolder != "Ado/Midnight" {
		t.Fatalf("unexpected folder preview: %+v", res)
	}
	if res.CollisionFolder != "Ado/Midnight [123456]" {
		t.Fatalf("CollisionFolder = %q, want Ado/Midnight [123456]", res.CollisionFolder)
	}
	if res.AfterTags["ALBUM"] != "Midnight" || res.AfterTags["ALBUMSORT"] != "Midnight" {
		t.Fatalf("unexpected album tags: %+v", res.AfterTags)
	}
	if !slices.Contains(res.ChangedTags, "ALBUM") || !slices.Contains(res.ChangedTags, "ALBUMSORT") {
		t.Fatalf("ChangedTags missing ALBUM/ALBUMSORT: %v", res.ChangedTags)
	}

	tagPreview, err := Preview(nil, PreviewInput{
		LibraryPathFormat: "library/{AlbumArtist}/{AlbumName} {Tag}/{SongNumber:02d}. {SongName} {Tag}",
		Sample: Sample{
			Title: "Nikes", Album: "Blonde", AlbumArtist: "Frank Ocean",
			SongNumber: 1, AppleDigitalMaster: true, ContentRating: "explicit",
		},
	})
	if err != nil {
		t.Fatalf("Preview with {Tag}: %v", err)
	}
	if tagPreview.BeforeAlbumFolder != "library/Frank Ocean/Blonde [M] [E]" || tagPreview.BeforeTrackFile != "01. Nikes [M] [E].m4a" {
		t.Fatalf("Preview with {Tag} = folder %q file %q, want Blonde [M] [E] / 01. Nikes [M] [E].m4a", tagPreview.BeforeAlbumFolder, tagPreview.BeforeTrackFile)
	}
}

func TestValidationAndPreviewEdgeCases(t *testing.T) {
	t.Parallel()

	// Explicit empty multi_choice must return InvalidError rather than falling back to defaults.
	if _, err := NormalizeRule(Rule{
		ID:      "empty-suffix",
		Enabled: true,
		Actions: []Action{{Processor: ProcessorJoin, Params: map[string]string{"targets": ""}}},
	}); err == nil {
		t.Fatal("expected explicit empty targets to fail validation")
	}

	// Rule name length counts Unicode runes (80 CJK runes allowed, 81 rejected).
	if _, err := NormalizeRule(Rule{
		ID:      "cjk-80",
		Name:    strings.Repeat("日", 80),
		Enabled: true,
		Actions: []Action{dateAction(yearPattern)},
	}); err != nil {
		t.Fatalf("80 CJK runes should be valid, got: %v", err)
	}
	if _, err := NormalizeRule(Rule{
		ID:      "cjk-81",
		Name:    strings.Repeat("日", 81),
		Enabled: true,
		Actions: []Action{dateAction(yearPattern)},
	}); err == nil {
		t.Fatal("expected 81 CJK runes to fail validation")
	}

	// Container-managed keys must be rejected by tag operations.
	for _, key := range []string{"TRACKNUMBER", "alacbroken", "DiscNumber"} {
		if _, err := NormalizeRule(Rule{
			ID:      "bad-key",
			Enabled: true,
			Actions: []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "template": "x", "tag_key": key, "mode": "if_empty"}}},
		}); err == nil {
			t.Errorf("expected managed key %q to fail validation", key)
		}
	}

	// Standard custom keys canonicalize to uppercase.
	ts := TagSet{}
	ts.Set("isrc", "US123")
	if _, ok := ts.Custom["ISRC"]; !ok {
		t.Fatalf("expected canonical uppercase ISRC key, got %+v", ts.Custom)
	}

	// Unsaved draft preview (empty ID) must NOT overwrite an existing rule named "preview-draft".
	existing := []Rule{{
		ID:      "preview-draft",
		Enabled: true,
		Actions: []Action{dateAction(yearPattern)},
	}}
	newDraft := Rule{
		ID:      "",
		Enabled: true,
		Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"field": "album", "match_mode": "regex", "pattern": "( - Single)+$", "apply_to": ApplyBoth}}},
	}
	res, err := Preview(existing, PreviewInput{DraftRule: &newDraft})
	if err != nil {
		t.Fatalf("Preview with existing preview-draft: %v", err)
	}
	if res.AfterTags["DATE"] != "2026" || res.AfterTags["ALBUM"] != "Midnight" {
		t.Fatalf("unsaved draft overwrote existing preview-draft rule: %+v", res.AfterTags)
	}

	// Filename-only title replacement reports PathChanged and BeforeTrackFile/AfterTrackFile.
	titleDraft := Rule{
		Enabled: true,
		Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"field": "title", "apply_to": ApplyPaths, "match_mode": "literal", "pattern": "Midnight", "replacement": "Night"}}},
	}
	resFile, err := Preview(nil, PreviewInput{DraftRule: &titleDraft, Sample: Sample{Title: "Midnight"}})
	if err != nil {
		t.Fatalf("Preview title path replace: %v", err)
	}
	if !resFile.PathChanged || resFile.BeforeTrackFile != "01. Midnight.m4a" || resFile.AfterTrackFile != "01. Night.m4a" {
		t.Fatalf("unexpected track-file preview: %+v", resFile)
	}

	// Custom ALACBroken diagnostic values parse dynamically in Preview, and PERFORMER is pre-seeded.
	alacDraft := Rule{
		Enabled:    true,
		Conditions: []Condition{{Field: "alac_status", Op: "eq", Value: "damaged"}},
		Actions:    []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "ROONTRACKTAG", "template": "{alac_frames}/{alac_format}", "mode": "set"}}},
	}
	resALAC, err := Preview(nil, PreviewInput{DraftRule: &alacDraft, Sample: Sample{ALACBroken: "result=damaged; noEnd=3; frames=999; format=16/44100"}})
	if err != nil {
		t.Fatalf("Preview custom alac_broken: %v", err)
	}
	if resALAC.AfterTags["ROONTRACKTAG"] != "999/16/44100" {
		t.Fatalf("custom ALACBroken not parsed: got %q", resALAC.AfterTags["ROONTRACKTAG"])
	}
	if resALAC.BeforeTags["PERFORMER"] == "" {
		t.Fatalf("expected PERFORMER seeded in preview BeforeTags: %+v", resALAC.BeforeTags)
	}
}

type memStore struct {
	mu    sync.Mutex
	order []string
	data  map[string]json.RawMessage
}

func (s *memStore) LoadOutputRules(_ context.Context) ([]StoredRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]StoredRule, 0, len(s.order))
	for i, id := range s.order {
		out = append(out, StoredRule{ID: id, Position: i + 1, RuleJSON: s.data[id]})
	}
	return out, nil
}

func (s *memStore) UpsertOutputRule(_ context.Context, id string, ruleJSON []byte) error {
	return s.UpsertOutputRules(context.Background(), []StoredRule{{ID: id, RuleJSON: ruleJSON}})
}

func (s *memStore) UpsertOutputRules(_ context.Context, entries []StoredRule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = map[string]json.RawMessage{}
	}
	for _, entry := range entries {
		if _, exists := s.data[entry.ID]; !exists {
			s.order = append(s.order, entry.ID)
		}
		s.data[entry.ID] = append(json.RawMessage(nil), entry.RuleJSON...)
	}
	return nil
}

func (s *memStore) DeleteOutputRule(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.data[id]; !exists {
		return false, nil
	}
	delete(s.data, id)
	s.order = slices.DeleteFunc(s.order, func(v string) bool { return v == id })
	return true, nil
}

func (s *memStore) ReorderOutputRules(_ context.Context, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.order = append([]string(nil), ids...)
	return nil
}

func TestManagerCRUDAndReorder(t *testing.T) {
	t.Parallel()

	st := &memStore{}
	mgr, err := NewManager(st, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	ctx := context.Background()

	proc1 := presetDocument(t, "strip_album_suffix").Actions
	r1, err := mgr.Put(ctx, "strip-suffix", RulePatch{Actions: proc1})
	if err != nil {
		t.Fatalf("Put r1: %v", err)
	}
	if !r1.Enabled || r1.Actions[0].Params["apply_to"] != ApplyBoth || r1.Actions[0].Params["pattern"] != suffixPattern {
		t.Fatalf("defaults not applied: %+v", r1)
	}

	proc2 := []Action{dateAction(yearPattern)}
	if _, err := mgr.Put(ctx, "year-only", RulePatch{Actions: proc2}); err != nil {
		t.Fatalf("Put r2: %v", err)
	}

	listing, err := mgr.Reorder(ctx, []string{"year-only", "strip-suffix"})
	if err != nil {
		t.Fatalf("Reorder: %v", err)
	}
	if len(listing.Rules) != 2 || listing.Rules[0].ID != "year-only" || listing.Rules[1].ID != "strip-suffix" {
		t.Fatalf("unexpected order: %+v", listing.Rules)
	}

	off := false
	updated, err := mgr.Put(ctx, "strip-suffix", RulePatch{Enabled: &off})
	if err != nil {
		t.Fatalf("toggle off: %v", err)
	}
	if updated.Enabled || mgr.Pipeline().AffectsPaths() {
		t.Fatalf("disabling strip-suffix should deactivate AffectsPaths")
	}

	if err := mgr.Delete(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete missing = %v, want ErrNotFound", err)
	}
	if err := mgr.Delete(ctx, "year-only"); err != nil {
		t.Fatalf("Delete year-only: %v", err)
	}
	if got := mgr.List().Rules; len(got) != 1 || got[0].ID != "strip-suffix" {
		t.Fatalf("unexpected remaining rules: %+v", got)
	}
}

func TestValidateRejectsBadInputs(t *testing.T) {
	t.Parallel()

	if _, err := NormalizeRule(Rule{ID: "../bad", Actions: []Action{dateAction(yearPattern)}}); err == nil {
		t.Errorf("expected bad id error")
	}
	if _, err := NormalizeRule(Rule{ID: "ok", Actions: []Action{{Processor: "unknown"}}}); err == nil {
		t.Errorf("expected unknown processor error")
	}
	if _, err := NormalizeRule(Rule{
		ID:         "bad-key",
		Conditions: []Condition{{Field: "alac_status", Op: "eq", Value: "damaged"}},
		Actions:    []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "BAD=KEY", "template": "x"}}},
	}); err == nil {
		t.Errorf("expected invalid tag key error")
	}
	if _, err := NormalizeRule(Rule{
		ID:      "static-empty",
		Actions: []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "FOO", "template": ""}}},
	}); err == nil {
		t.Errorf("expected template required error")
	}
	if _, err := NormalizeRule(Rule{
		ID:      "long-regex",
		Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"match_mode": "regex", "pattern": strings.Repeat("a", 300)}}},
	}); err == nil {
		t.Errorf("expected regex length error")
	}
}
