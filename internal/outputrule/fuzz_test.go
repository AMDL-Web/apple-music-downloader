package outputrule

import (
	"bytes"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"amdl/internal/pathformat"
)

func assertSafePreviewResult(t *testing.T, res PreviewResult) {
	t.Helper()
	for label, p := range map[string]string{
		"after_album_folder": res.AfterAlbumFolder,
		"collision_folder":   res.CollisionFolder,
	} {
		if p == "" {
			continue
		}
		for _, seg := range strings.Split(p, "/") {
			if seg == "" || seg == "." || seg == ".." {
				t.Fatalf("%s has unsafe segment %q in %q", label, seg, p)
			}
			if strings.ContainsAny(seg, `\<>:"|?*`+"\x00") {
				t.Fatalf("%s has unsafe character in segment %q", label, seg)
			}
			if len(seg) > pathformat.MaxSegmentBytes {
				t.Fatalf("%s segment exceeds MaxSegmentBytes (%d > %d): %q", label, len(seg), pathformat.MaxSegmentBytes, seg)
			}
		}
	}
	if res.AfterTrackFile != "" {
		if strings.ContainsAny(res.AfterTrackFile, `/\<>:"|?*`+"\x00") {
			t.Fatalf("after_track_file has unsafe character: %q", res.AfterTrackFile)
		}
	}
	for k, v := range res.AfterTags {
		if len(v) > maxValueBytes {
			t.Fatalf("AfterTags[%q] len=%d exceeds maxValueBytes=%d", k, len(v), maxValueBytes)
		}
	}
}

func FuzzCheckText(f *testing.F) {
	for _, p := range Presets() {
		j := p.Document.JSON()
		f.Add(j)
		f.Add("```json\n" + j + "\n```")
	}
	f.Add(`{
		"version": 1,
		"name": "All primitives",
		"match": "all",
		"conditions": [
			{"field": "album", "op": "contains", "value": "Deluxe"},
			{"field": "genres", "op": "in", "values": ["Pop", "Rock"]},
			{"field": "track_number", "op": "ge", "value": "1"},
			{"field": "is_compilation", "op": "empty"}
		],
		"actions": [
			{"processor": "normalize", "params": {"field": "album", "ops": "nfc,width,space"}},
			{"processor": "text_replace", "params": {"field": "album", "match_mode": "regex", "pattern": " \\(Deluxe\\)$", "replacement": ""}},
			{"processor": "map", "params": {"field": "genre", "case_sensitive": "false"}, "entries": {"pop": "Pop Music"}},
			{"processor": "extract", "params": {"field": "tag", "tag_key": "FEAT", "from": "title", "pattern": "\\(feat\\. ([^)]+)\\)", "output": "$1"}},
			{"processor": "set", "params": {"field": "tag", "tag_key": "SUMMARY", "template": "{album} [{release_year|}]"}},
			{"processor": "remove_tag", "params": {"tag_key": "COMPOSER"}}
		],
		"tests": [{
			"name": "sample",
			"input": {"album": "Sky (Deluxe)", "title": "Song (feat. Nova)", "album_artist": "A", "genres": ["Pop"], "track_number": 1, "release_date": "2026-01-02", "composer": "C"},
			"expect": {"matched": true, "album_folder": "A/Sky", "tags": {"FEAT": "Nova", "COMPOSER": null}}
		}]
	}`)
	f.Add(`{
		"version": 1,
		"rules": [
			{"version": 1, "name": "R1", "actions": [{"processor": "text_replace", "params": {"field": "album", "match_mode": "suffix", "pattern": " - Single"}}]},
			{"version": 1, "name": "R2", "actions": [{"processor": "set", "params": {"field": "tag", "tag_key": "COPY", "template": "{album}"}}]}
		],
		"tests": [{
			"input": {"album": "Echo - Single", "album_artist": "B"},
			"expect": {"album_folder": "B/Echo", "tags": {"COPY": "Echo"}}
		}]
	}`)
	// Adversarial seeds: BOM, CRLF fence, null in non-tag, duplicate keys, regex bomb, deep nesting.
	f.Add("\ufeff```JSON\r\n{\"version\":1,\"actions\":[{\"processor\":\"remove_tag\",\"params\":{\"tag_key\":\"COMMENT\"}}]}\r\n```")
	f.Add(`{"version":1,"actions":[{"processor":"text_replace","params":{"field":"title","match_mode":"regex","pattern":".*","replacement":"` + strings.Repeat("$0", 200) + `"}}],"tests":[{"input":{"title":"` + strings.Repeat("A", 1000) + `"},"expect":{"matched":true}}]}`)
	f.Add(`{"version":1,"actions":null}`)
	f.Add(`{"version":1,"actions":[],"rules":[]}`)
	f.Add(strings.Repeat("[", 512) + strings.Repeat("]", 512))
	f.Add(`{"version":1,"version":1,"actions":[{"processor":"remove_tag","params":{"tag_key":"COMMENT"}}]}`)

	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > MaxBundleBytes+64 {
			text = text[:MaxBundleBytes+64]
		}
		res, err := CheckText(text)
		if err != nil {
			return
		}
		switch res.Kind {
		case "rule":
			if res.Document == nil {
				t.Fatalf("CheckText returned kind=rule with nil Document")
			}
			for _, tr := range res.Results {
				assertSafePreviewResult(t, tr.Actual)
			}
			normJSON := res.Document.JSON()
			again, err := CheckText(normJSON)
			if err != nil {
				t.Fatalf("re-checking normalized document failed: %v\n%s", err, normJSON)
			}
			if !reflect.DeepEqual(res, again) {
				t.Fatalf("CheckText not idempotent on normalized document")
			}
		case "bundle":
			if res.Bundle == nil {
				t.Fatalf("CheckText returned kind=bundle with nil Bundle")
			}
			for _, rr := range res.Rules {
				for _, tr := range rr.Results {
					assertSafePreviewResult(t, tr.Actual)
				}
			}
			for _, tr := range res.Results {
				assertSafePreviewResult(t, tr.Actual)
			}
			normJSON := res.Bundle.JSON()
			again, err := CheckText(normJSON)
			if err != nil {
				t.Fatalf("re-checking normalized bundle failed: %v\n%s", err, normJSON)
			}
			if !reflect.DeepEqual(res, again) {
				t.Fatalf("CheckText not idempotent on normalized bundle")
			}
		default:
			t.Fatalf("unexpected CheckText kind %q", res.Kind)
		}
	})
}

func FuzzParseAndExpandTemplate(f *testing.F) {
	f.Add("{album} [{release_year}]", "album", "both", "Sky", "Title {album}", "2026-04-12")
	f.Add("{?album}{album} ({release_year|})", "title", "both", "Sky", "Song", "")
	f.Add("{tag:CREDITS|album_artist} / {initial:ALBUM} / {{escaped}}", "tag", "both", "Sky", "Song", "2026")
	f.Add("{album|title}", "album", "both", "Sky", "Song", "2026")
	f.Add("{?album|}", "tag", "both", "Sky", "Song", "2026")
	f.Add("unmatched } brace", "title", "both", "Sky", "Song", "2026")
	f.Add("{unclosed", "title", "both", "Sky", "Song", "2026")
	f.Add(strings.Repeat("{album}", 100), "tag", "both", strings.Repeat("X", 2000), "Song", "2026")

	fields := []string{"album", "title", "artist", "album_artist", "genre", FieldTag}
	applies := []string{ApplyBoth, ApplyPaths, ApplyTags}

	f.Fuzz(func(t *testing.T, tplText, targetField, applyTo, album, title, releaseDate string) {
		if len(tplText) > 5000 {
			tplText = tplText[:5000]
		}
		if len(album) > 4096 {
			album = album[:4096]
		}
		if len(title) > 4096 {
			title = title[:4096]
		}
		// Map arbitrary inputs onto valid target fields so we thoroughly hit parser/expander logic.
		if !containsString(fields, targetField) {
			targetField = fields[len(targetField)%len(fields)]
		}
		if !containsString(applies, applyTo) {
			applyTo = applies[len(applyTo)%len(applies)]
		}
		params := map[string]string{"field": targetField, "apply_to": applyTo}
		if targetField == FieldTag {
			params["tag_key"] = "CUSTOM"
			delete(params, "apply_to")
		}
		action := Action{Processor: ProcessorSet, Params: params}
		tpl, err := parseTemplate(tplText, action)
		if err != nil {
			return
		}
		if len(tplText) > 4096 {
			t.Fatalf("parseTemplate accepted %d bytes > 4096", len(tplText))
		}
		// Album-affecting actions must never accept track-only or tag-only fields.
		if action.AffectsAlbumFolder() {
			for _, seg := range tpl {
				for _, ref := range seg.fields {
					base := strings.TrimSuffix(ref, "_raw")
					if trackOnly(base) || strings.HasPrefix(ref, "tag:") || strings.HasPrefix(ref, "initial:") || !IsOutputField(ref) {
						t.Fatalf("album-affecting template %q accepted invalid ref %q", tplText, ref)
					}
				}
			}
		}

		raw := OutputMetadata{
			Album:       album,
			Title:       title,
			Artist:      "Artist",
			AlbumArtist: "AlbumArtist",
			Genre:       "Pop",
			ReleaseDate: releaseDate,
		}
		tagCtx := TagContext{
			Raw:              raw,
			Transformed:      raw,
			ReleaseDate:      releaseDate,
			TrackReleaseDate: releaseDate,
			Codec:            "alac",
			Quality:          "24-bit/96 kHz",
		}
		var tags *TagSet
		if targetField == FieldTag {
			ts := tagCtx.Tags(releaseDate)
			ts.Set("CREDITS", "A / B")
			tags = &ts
		}
		out := tpl.expand(valueContext{source: tagCtx, current: raw, tags: tags})
		if len(out) > maxValueBytes {
			t.Fatalf("expand returned %d bytes > maxValueBytes", len(out))
		}
		if out != strings.TrimSpace(out) {
			t.Fatalf("expand returned untrimmed output %q", out)
		}
	})
}

func FuzzBoundedExpandAndRegexReplace(f *testing.F) {
	f.Add(`(?P<x>a)|(?P<x>b)`, `b`, `${x}-$0-$$-$1-${missing}-$99-$`, "b")
	f.Add(`(\w+)\s+(\w+)`, `hello world`, `$2 $1 $0`, "hello world")
	f.Add(`(?P<名>\p{L}+)`, `日本語`, `${名}_$名`, "日本語")
	f.Add(`(.*)`, `abc`, `${unclosed $0 ${} $00 $01`, "abc")
	f.Add(`.*`, strings.Repeat("A", 512), strings.Repeat("$0", 200), strings.Repeat("A", 512))
	f.Add(`a?`, `bbbb`, `$0X`, `bbbb`)
	f.Add(`^`, `hello`, `prefix-`, `hello`)
	f.Add(`(.)`, `abcde`, ``, `abcde`)

	f.Fuzz(func(t *testing.T, pattern, src, replacement, replaceInput string) {
		if len(pattern) > maxRegexPatternBytes {
			pattern = pattern[:maxRegexPatternBytes]
		}
		if len(replacement) > 4096 {
			replacement = replacement[:4096]
		}
		if len(src) > maxValueBytes {
			src = src[:maxValueBytes]
		}
		if len(replaceInput) > maxValueBytes {
			replaceInput = replaceInput[:maxValueBytes]
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return
		}

		// 1. Differential oracle for boundedExpandString vs stdlib regexp.ExpandString
		// on small inputs where stdlib expansion is guaranteed cheap.
		smallSrc := src
		if len(smallSrc) > 256 {
			smallSrc = smallSrc[:256]
		}
		smallTpl := replacement
		if len(smallTpl) > 128 {
			smallTpl = smallTpl[:128]
		}
		if m := re.FindStringSubmatchIndex(smallSrc); m != nil {
			want := re.ExpandString(nil, smallTpl, smallSrc, m)
			got, ok := boundedExpandString(re, smallTpl, smallSrc, m, maxValueBytes)
			if len(want) <= maxValueBytes {
				if !ok {
					t.Fatalf("boundedExpandString rejected valid output of %d bytes (pattern=%q tpl=%q src=%q)", len(want), pattern, smallTpl, smallSrc)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("boundedExpandString mismatch:\npattern=%q tpl=%q src=%q\ngot =%q\nwant=%q", pattern, smallTpl, smallSrc, got, want)
				}
			} else if ok {
				t.Fatalf("boundedExpandString accepted %d bytes > maxValueBytes", len(got))
			}

			// Tight cap boundary check: maxBytes = len(want)-1 must fail cleanly.
			if len(want) > 0 {
				if got2, ok2 := boundedExpandString(re, smallTpl, smallSrc, m, len(want)-1); ok2 {
					t.Fatalf("boundedExpandString exceeded tight cap %d: got %d bytes", len(want)-1, len(got2))
				}
			}
		}

		// 2. boundedRegexReplace must always stay <= maxValueBytes and never OOM.
		if replaceInput != "" {
			next, matched := boundedRegexReplace(re, replaceInput, replacement)
			if matched && len(next) > maxValueBytes {
				t.Fatalf("boundedRegexReplace returned %d bytes > maxValueBytes", len(next))
			}
		}
	})
}

func FuzzRulePipelineAndPreview(f *testing.F) {
	f.Add("rule-1", " CUSTOM ", "val", "result=damaged; noEnd=2; frames=100; format=24/96000", "Album - Single", "Song (feat. X)", "Artist A", "1440857781")
	f.Add("r2", "TITLE", "New Title", "", "Album", "Song", "A/B", strings.Repeat("9", 260))
	f.Add("r3", "  MY_TAG  ", "hello", "result=ok; bad_frames=0; frames=50", strings.Repeat("歌", 90), "..\x00..", "...", "123")

	f.Fuzz(func(t *testing.T, id, tagKey, tagVal, alacBroken, album, title, artist, albumID string) {
		if len(tagVal) > 4096 {
			tagVal = tagVal[:4096]
		}
		if len(album) > 1024 {
			album = album[:1024]
		}
		if len(title) > 1024 {
			title = title[:1024]
		}
		if len(artist) > 1024 {
			artist = artist[:1024]
		}
		if len(albumID) > 512 {
			albumID = albumID[:512]
		}

		// ValidateID + allocateRuleID invariants.
		_ = ValidateID(id)
		alloc := allocateRuleID(id, map[string]bool{"rule": true})
		if err := ValidateID(alloc); err != nil {
			t.Fatalf("allocateRuleID(%q) produced invalid ID %q: %v", id, alloc, err)
		}

		// TagSet.Set/Get consistency on every valid tag key (including whitespace & case).
		if validateTagKey(tagKey) == nil && tagVal != "" {
			var ts TagSet
			ts.Set(tagKey, tagVal)
			if got := ts.Get(tagKey); got != tagVal {
				t.Fatalf("TagSet.Set(%q, %q) -> Get(%q) = %q", tagKey, tagVal, tagKey, got)
			}
			if got := ts.Get(strings.ToLower(strings.TrimSpace(tagKey))); got != tagVal {
				t.Fatalf("TagSet.Get(lower trimmed %q) = %q, want %q", tagKey, got, tagVal)
			}
			if got := ts.Get(" " + strings.TrimSpace(tagKey) + " "); got != tagVal {
				t.Fatalf("TagSet.Get(padded %q) = %q, want %q", tagKey, got, tagVal)
			}
			ts.Set(tagKey, "")
			if got := ts.Get(tagKey); got != "" {
				t.Fatalf("TagSet clear(%q) left %q", tagKey, got)
			}
		}

		// parsePreviewALACBroken must never panic.
		_, _, _, _ = parsePreviewALACBroken(alacBroken)

		// End-to-end Preview with album-altering preset + custom tag rule must stay safe & bounded.
		presets := Presets()
		rules := make([]Rule, 0, len(presets))
		for i, p := range presets {
			rules = append(rules, p.Document.Rule(allocateRuleID(p.ID, nil), i%2 == 0))
		}
		in := PreviewInput{
			Sample: Sample{
				Album:       album,
				Title:       title,
				Artist:      artist,
				AlbumArtist: artist,
				AlbumID:     albumID,
				Artists:     []string{artist, "Guest"},
				ALACBroken:  alacBroken,
			},
			ExactSample: utf8.ValidString(album),
		}
		res, err := Preview(rules, in)
		if err != nil {
			t.Fatalf("Preview(presets) failed: %v", err)
		}
		assertSafePreviewResult(t, res)

		// Normalization idempotence on presets.
		for _, r := range rules {
			n1, err := NormalizeRule(r)
			if err != nil {
				t.Fatalf("NormalizeRule(%q): %v", r.ID, err)
			}
			n2, err := NormalizeRule(n1)
			if err != nil {
				t.Fatalf("NormalizeRule(n1): %v", err)
			}
			if !reflect.DeepEqual(n1, n2) {
				t.Fatalf("NormalizeRule not idempotent for %q", r.ID)
			}
		}

		// Ensure ApplyOutputForPaths does not mutate caller's slice backing arrays.
		p, err := Compile(rules)
		if err != nil {
			t.Fatalf("Compile(presets): %v", err)
		}
		origArtists := []string{artist, "Second"}
		meta := OutputMetadata{
			Album:        album,
			Title:        title,
			Artist:       artist,
			AlbumArtist:  artist,
			Artists:      origArtists,
			AlbumArtists: []string{artist, "Second"},
		}
		_ = p.ApplyOutputForPaths(meta)
		_ = p.ApplyOutputForTags(meta)
		if origArtists[0] != artist || origArtists[1] != "Second" {
			t.Fatalf("ApplyOutput mutated caller's Artists slice")
		}
	})
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Regression tests for real bugs uncovered during audit and fuzzing.

func TestBoundedRegexReplaceExpansionBombAndBoundaries(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(`.*`)
	bigVal := strings.Repeat("a", maxValueBytes)
	bombTpl := strings.Repeat("$0", 2048) // 4096 bytes; naive ExpandString would allocate ~128 MiB per call.
	for range 8 {
		if got, ok := boundedRegexReplace(re, bigVal, bombTpl); ok || got != "" {
			t.Fatalf("boundedRegexReplace bomb = (%d bytes, %v), want (\"\", false)", len(got), ok)
		}
	}

	// Exact boundary: output == maxValueBytes succeeds, maxValueBytes+1 rejects.
	half := strings.Repeat("b", maxValueBytes/2)
	if got, ok := boundedRegexReplace(regexp.MustCompile(`^.*$`), half, "$0$0"); !ok || len(got) != maxValueBytes {
		t.Fatalf("exact boundary = (%d bytes, %v), want (%d, true)", len(got), ok, maxValueBytes)
	}
	if got, ok := boundedRegexReplace(regexp.MustCompile(`^.*$`), half, "$0${0}x"); ok || got != "" {
		t.Fatalf("over boundary = (%d bytes, %v), want (\"\", false)", len(got), ok)
	}
}

func TestTagSetGetTrimsCustomKeys(t *testing.T) {
	t.Parallel()
	var ts TagSet
	ts.Set(" CUSTOM ", "val")
	for _, lookup := range []string{"CUSTOM", "custom", " CUSTOM ", "  custom\t"} {
		if got := ts.Get(lookup); got != "val" {
			t.Errorf("TagSet.Get(%q) = %q, want %q", lookup, got, "val")
		}
	}
}

func TestCheckDocumentIdempotentWithEmptyCollections(t *testing.T) {
	t.Parallel()
	raw := `{"version":1,"actions":[{"processor":"text_replace","params":{"pattern":"0"}}],"tests":[]}`
	first, err := CheckText(raw)
	if err != nil {
		t.Fatalf("CheckText(first): %v", err)
	}
	again, err := CheckText(first.Document.JSON())
	if err != nil {
		t.Fatalf("CheckText(again): %v", err)
	}
	if !reflect.DeepEqual(first, again) {
		t.Fatalf("CheckText not idempotent with empty tests array:\nfirst=%+v\nagain=%+v", first, again)
	}
}
