package outputrule

import (
	"strings"
	"testing"
)

func TestConditionGroupUsesSourceAndActionsUseCurrentValues(t *testing.T) {
	t.Parallel()
	draft := Rule{
		Enabled:    true,
		Conditions: []Condition{{Field: "album", Op: "suffix", Value: " - EP"}, {Field: "release_year", Op: "gt", Value: "2018"}},
		Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"field": "album", "match_mode": "regex", "pattern": "( - (Single|EP))+$", "apply_to": ApplyBoth}}, {Processor: ProcessorSet, Params: map[string]string{"field": "album", "template": "{album} [{release_year}]"}},
			{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "ORIGINALALBUM", "template": "{album_raw}"}},
			{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "ALBUM", "template": "{album} / {artist}"}},
			{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "DISPLAY", "template": "{album}"}},
			{Processor: ProcessorRemoveTag, Params: map[string]string{"tag_key": "label"}}},
	}
	in := PreviewInput{
		DraftRule:         &draft,
		LibraryPathFormat: "Music/{ReleaseYear}/{AlbumName}/Disc/{SongNumber:02d} {SongName}",
		DisabledTags:      []string{"GENRE"},
		Sample:            Sample{Album: "Sky - EP", ReleaseDate: "2019-06-02", Artist: "Rin", AlbumArtist: "Rin"},
	}
	r, err := Preview(nil, in)
	if err != nil {
		t.Fatal(err)
	}
	if r.Matched == nil || !*r.Matched || r.AfterAlbumFolder != "Music/2019/Sky [2019]/Disc" || r.CollisionFolder != "Music/2019/Sky [2019] [1440857781]/Disc" || r.AfterTags["ORIGINALALBUM"] != "Sky - EP" || r.AfterTags["DISPLAY"] != "Sky [2019] / Rin" || r.AfterTags["LABEL"] != "" || r.AfterTags["GENRE"] != "" {
		t.Fatalf("unexpected pipeline: %+v", r)
	}
	in.ReleaseDate = "2017"
	r, err = Preview(nil, in)
	if err != nil || *r.Matched || r.PathChanged || len(r.ChangedTags) > 0 {
		t.Fatalf("all: %+v %v", r, err)
	}
	draft.Match = "any"
	r, err = Preview(nil, in)
	if err != nil || !*r.Matched || r.AfterTags["DISPLAY"] != "Sky [2017] / Rin" {
		t.Fatalf("any: %+v %v", r, err)
	}
}

func TestRuleRuntimeConditionAndSafeMissingValue(t *testing.T) {
	t.Parallel()
	r := Rule{
		ID:         "hi",
		Enabled:    true,
		Conditions: []Condition{{Field: "bit_depth", Op: "gt", Value: "16"}, {Field: "codec", Op: "regex", Value: "^(alac|flac)$"}},
		Actions:    []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "QUALITY", "template": "{bit_depth} bit / {sample_rate} Hz"}}},
	}
	p, err := Compile([]Rule{r})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		bits, hz int
		want     string
	}{{16, 44100, ""}, {24, 0, ""}, {24, 96000, "24 bit / 96000 Hz"}} {
		tags := TagSet{}
		p.ApplyTags(&tags, TagContext{Codec: "flac", BitDepth: tc.bits, SampleRate: tc.hz})
		if got := tags.Get("QUALITY"); got != tc.want {
			t.Errorf("%d/%d: %q", tc.bits, tc.hz, got)
		}
	}
}

func TestCompoundRuleRejectsUnavailableInputs(t *testing.T) {
	t.Parallel()
	for _, r := range []Rule{
		{
			Conditions: []Condition{{Field: "bad_frames", Op: "gt", Value: "0"}},
			Actions:    []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"field": "album", "match_mode": "regex", "pattern": "( - (Single|EP))+$", "apply_to": ApplyBoth}}},
		},
		{Actions: []Action{{Processor: ProcessorSet, Params: map[string]string{"template": "{title}"}}}},
		{Actions: []Action{{Processor: ProcessorSet, Params: map[string]string{"template": "{quality}"}}}},
		{Actions: []Action{dateAction(yearPattern), {Processor: ProcessorJoin}}},
		{Actions: []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "COPY", "template": "{unknown}"}}}},
		{Actions: []Action{{Processor: ProcessorRemoveTag, Params: map[string]string{"tag_key": "alacbroken"}}}},
		{Actions: []Action{{Processor: ProcessorJoin, Params: map[string]string{"separator": " / "}}}},
		{
			Conditions: []Condition{{Field: "album", Op: "regex", Value: "["}},
			Actions:    []Action{{Processor: ProcessorJoin}},
		},
		{
			Conditions: []Condition{{Field: "quality", Op: "gt", Value: "hi"}},
			Actions:    []Action{{Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "ORIGINALALBUM", "template": "{album_raw}"}}},
		},
	} {
		r.ID = "invalid"
		if _, err := Compile([]Rule{r}); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}

func TestCompoundPatchPreservesOrClearsChildren(t *testing.T) {
	t.Parallel()
	m, err := NewManager(nil, []Rule{{
		ID:         "r",
		Enabled:    true,
		Conditions: []Condition{{Field: "album", Op: "not_empty"}},
		Actions:    []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"field": "album", "match_mode": "regex", "pattern": "( - (Single|EP))+$", "apply_to": ApplyBoth}}, {Processor: ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "COPY", "template": "{artist}"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := m.List().Rules[0]
	r.Conditions[0].Op = "invalid"
	r.Actions[1].Params["template"] = "corrupted"
	off := false
	r, err = m.Put(t.Context(), "r", RulePatch{Enabled: &off})
	if err != nil || r.Conditions[0].Op != "not_empty" || r.Actions[1].Params["template"] != "{artist}" {
		t.Fatalf("lost immutable snapshot: %+v %v", r, err)
	}
	r, err = m.Put(t.Context(), "r", RulePatch{Actions: r.Actions[:1], Conditions: []Condition{}})
	if err != nil || len(r.Actions) != 1 || len(r.Conditions) != 0 {
		t.Fatalf("clear: %+v %v", r, err)
	}
}

func TestSeparatorDoesNotSplitArtistDisplayStrings(t *testing.T) {
	t.Parallel()
	rule := Rule{
		ID:      "credits",
		Enabled: true,
		Actions: []Action{{Processor: ProcessorJoin, Params: map[string]string{"separator": "; ", "targets": "artist", "apply_to": "tags"}}, {Processor: ProcessorJoin, Params: map[string]string{"separator": "、", "apply_to": "paths"}}},
	}
	r, err := Preview(nil, PreviewInput{DraftRule: &rule, Sample: Sample{Artists: []string{"Simon & Garfunkel"}, AlbumArtists: []string{"A", "B"}}})
	if err != nil {
		t.Fatal(err)
	}
	if r.AfterTags["ARTIST"] != "Simon & Garfunkel" || r.AfterTags["ALBUMARTIST"] != "A & B" || !strings.HasPrefix(r.AfterAlbumFolder, "A、B/") {
		t.Fatalf("unexpected preview: %+v", r)
	}
}

func TestSeparatorPreservesExplicitArtistRewrite(t *testing.T) {
	t.Parallel()
	p, err := Compile([]Rule{
		{
			ID:      "rewrite",
			Enabled: true,
			Actions: []Action{{Processor: ProcessorTextReplace, Params: map[string]string{"field": "artist", "match_mode": "prefix", "pattern": "A", "replacement": "Alpha"}}},
		},
		{ID: "legacy", Enabled: true, Actions: []Action{{Processor: ProcessorJoin}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := OutputMetadata{Artist: "A & B", Artists: []string{"A", "B"}, AlbumArtist: "A & B", AlbumArtists: []string{"A", "B"}}
	for _, out := range []OutputMetadata{p.ApplyOutputForPaths(raw), p.ApplyOutputForTags(raw)} {
		if out.Artist != "Alpha & B" || out.AlbumArtist != "A; B" {
			t.Errorf("lost explicit rewrite: %+v", out)
		}
	}
}

func TestAbsentCreditNeedsExplicitEmptyCondition(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"empty", "not_empty", "ne"} {
		val := ""
		if op == "ne" {
			val = "A"
		}
		_, check, err := compileConditions("all", []Condition{{Field: "composer", Op: op, Value: val}})
		if err != nil {
			t.Fatal(err)
		}
		if check(TagContext{}) != (op == "empty") {
			t.Errorf("unexpected %s for unknown composer", op)
		}
	}
}
