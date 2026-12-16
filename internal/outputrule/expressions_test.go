package outputrule

import (
	"strings"
	"testing"
)

func TestConditionGroupUsesSourceAndActionsUseCurrentValues(t *testing.T) {
	t.Parallel()
	draft := Rule{
		Enabled: true, Processor: ProcessorStripAlbumSuffix,
		Conditions: []Condition{{Field: "album", Op: "suffix", Value: " - EP"}, {Field: "release_year", Op: "gt", Value: "2018"}},
		Actions: []Action{
			{Processor: ProcessorTemplate, Params: map[string]string{"field": "album", "template": "{album} [{release_year}]"}},
			{Processor: ProcessorWriteTag, Params: map[string]string{"tag_key": "ORIGINALALBUM", "template": "{album_raw}"}},
			{Processor: ProcessorWriteTag, Params: map[string]string{"tag_key": "ALBUM", "template": "{album} / {artist}"}},
			{Processor: ProcessorWriteTag, Params: map[string]string{"tag_key": "DISPLAY", "template": "{album}"}},
			{Processor: ProcessorRemoveTag, Params: map[string]string{"tag_key": "label"}},
		},
	}
	in := PreviewInput{DraftRule: &draft, Album: "Sky - EP", ReleaseDate: "2019-06-02", Artist: "Rin", AlbumArtist: "Rin", LibraryPathFormat: "Music/{ReleaseYear}/{AlbumName}/Disc/{SongNumber:02d} {SongName}", DisabledTags: []string{"GENRE"}}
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
	r := Rule{ID: "hi", Enabled: true, Processor: ProcessorWriteTag, Conditions: []Condition{{Field: "bit_depth", Op: "gt", Value: "16"}, {Field: "codec", Op: "regex", Value: "^(alac|flac)$"}}, Params: map[string]string{"tag_key": "QUALITY", "template": "{bit_depth} bit / {sample_rate} Hz"}}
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
		{Processor: ProcessorStripAlbumSuffix, Conditions: []Condition{{Field: "bad_frames", Op: "gt", Value: "0"}}},
		{Processor: ProcessorTemplate, Params: map[string]string{"template": "{title}"}},
		{Processor: ProcessorTemplate, Params: map[string]string{"template": "{quality}"}},
		{Processor: ProcessorFormatDateTag, Actions: []Action{{Processor: ProcessorStripAlbumSuffix}}},
		{Processor: ProcessorWriteTag, Params: map[string]string{"template": "{unknown}"}},
		{Processor: ProcessorRemoveTag, Params: map[string]string{"tag_key": "alacbroken"}},
		{Processor: ProcessorArtistSeparator, Params: map[string]string{"separator": " / "}},
		{Processor: ProcessorArtistSeparator, Conditions: []Condition{{Field: "album", Op: "regex", Value: "["}}},
		{Processor: ProcessorWriteTag, Conditions: []Condition{{Field: "quality", Op: "gt", Value: "hi"}}},
	} {
		r.ID = "invalid"
		if _, err := Compile([]Rule{r}); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}

func TestCompoundPatchPreservesOrClearsChildren(t *testing.T) {
	t.Parallel()
	m, err := NewManager(nil, []Rule{{ID: "r", Enabled: true, Processor: ProcessorStripAlbumSuffix, Conditions: []Condition{{Field: "album", Op: "not_empty"}}, Actions: []Action{{Processor: ProcessorWriteTag, Params: map[string]string{"template": "{artist}"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	r := m.List().Rules[0]
	r.Conditions[0].Op = "invalid"
	r.Actions[0].Params["template"] = "corrupted"
	off := false
	r, err = m.Put(t.Context(), "r", RulePatch{Enabled: &off})
	if err != nil || r.Conditions[0].Op != "not_empty" || r.Actions[0].Params["template"] != "{artist}" {
		t.Fatalf("lost immutable snapshot: %+v %v", r, err)
	}
	r, err = m.Put(t.Context(), "r", RulePatch{Actions: []Action{}, Conditions: []Condition{}})
	if err != nil || len(r.Actions) != 0 || len(r.Conditions) != 0 {
		t.Fatalf("clear: %+v %v", r, err)
	}
}

func TestSeparatorDoesNotSplitArtistDisplayStrings(t *testing.T) {
	t.Parallel()
	rule := Rule{ID: "credits", Enabled: true, Processor: ProcessorArtistSeparator, Params: map[string]string{"separator": "; ", "targets": "artist", "apply_to": "tags"}, Actions: []Action{{Processor: ProcessorArtistSeparator, Params: map[string]string{"separator": "、", "apply_to": "paths"}}}}
	r, err := Preview(nil, PreviewInput{DraftRule: &rule, Artists: []string{"Simon & Garfunkel"}, AlbumArtists: []string{"A", "B"}})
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
		{ID: "rewrite", Enabled: true, Processor: ProcessorTextReplace, Params: map[string]string{"field": "artist", "match_mode": "prefix", "pattern": "A", "replacement": "Alpha"}},
		{ID: "legacy", Enabled: true, Processor: ProcessorArtistSeparator},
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
		check, err := compileConditions("all", []Condition{{Field: "composer", Op: op, Value: "A"}})
		if err != nil {
			t.Fatal(err)
		}
		if check(TagContext{}) != (op == "empty") {
			t.Errorf("unexpected %s for unknown composer", op)
		}
	}
}
