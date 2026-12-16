package outputrule

import (
	"reflect"
	"testing"
)

func TestRulePrimitivesAcrossBothDestinations(t *testing.T) {
	t.Parallel()
	report, err := CheckDocument(`{
      "version":1,
      "actions":[
        {"processor":"join","params":{"targets":"artist","separator":"; ","apply_to":"tags"}},
        {"processor":"set","params":{"field":"album","template":"{album} [{release_year}]","apply_to":"both"}},
        {"processor":"text_replace","params":{"field":"tag","tag_key":"ALBUM","pattern":" [2026]"}},
        {"processor":"set","params":{"field":"tag","tag_key":"COPY","template":"{album} / {codec}"}},
        {"processor":"join","params":{"field":"tag","source":"artist","tag_key":"CREDITS","separator":" / "}},
        {"processor":"text_replace","params":{"field":"tag","tag_key":"CREDITS","pattern":"Duo","replacement":"Duet"}},
        {"processor":"remove_tag","params":{"tag_key":"GENRE"}}
      ],"tests":[
        {"input":{"album":"Sky","album_artist":"A","artists":["Simon & Garfunkel","Duo"],"codec":"alac","release_date":"2026-04-12","genre":"Pop"},
         "expect":{"album_folder":"A/Sky [2026]","tags":{"ALBUM":"Sky","ALBUMSORT":"Sky [2026]","ARTIST":"Simon & Garfunkel; Duo","ARTISTSORT":"Simon & Garfunkel & Duo","COPY":"Sky / alac","CREDITS":"Simon & Garfunkel / Duet","GENRE":null}}},
        {"input":{"album":"Sky","artists":["Simon & Garfunkel"]},
         "expect":{"path_changed":false,"tags":{"ALBUM":"Sky","ARTIST":"Simon & Garfunkel","CREDITS":"Simon & Garfunkel","COPY":null}}}
      ]}`)
	if err != nil || !report.Verified {
		t.Fatalf("unexpected result: %v %s", err, report.ErrorText())
	}
	again, err := CheckDocument(report.Document.JSON())
	if err != nil || !reflect.DeepEqual(report, again) {
		t.Fatalf("changed on recheck: %v %s", err, again.ErrorText())
	}
}

func TestPrimitiveTargetsRejectAmbiguousOrUnavailableInputs(t *testing.T) {
	t.Parallel()
	for _, doc := range []string{
		`{"processor":"set","params":{"field":"tag","template":"x"}}`,
		`{"processor":"set","params":{"field":"tag","tag_key":"X","template":"x","apply_to":"both"}}`,
		`{"processor":"set","params":{"field":"album","tag_key":"X","template":"x"}}`,
		`{"processor":"set","params":{"field":"album","template":"{codec}"}}`,
		`{"processor":"set","params":{"field":"album","template":"{artist}"}}`,
		`{"processor":"text_replace","params":{"field":"tag","tag_key":"ALACBROKEN","pattern":"x"}}`,
		`{"processor":"text_replace","params":{"field":"artist","pattern":"x","on_empty":"original"}}`,
		`{"processor":"join","params":{"field":"tag","tag_key":"ARTISTS","source":"artist"}}`,
		`{"processor":"join","params":{"field":"tag","tag_key":"X","targets":"artist"}}`,
		`{"processor":"join","params":{"field":"source","source":"artist"}}`,
		`{"processor":"join","params":{"separator":" / "}}`,
		`{"processor":"write_tag","params":{"field":"album"}}`,
		`{"processor":"format_date_tag","params":{"format":"YY"}}`,
	} {
		if _, err := CheckDocument(`{"version":1,"actions":[` + doc + `]}`); err == nil {
			t.Errorf("accepted ambiguous or invalid step %s", doc)
		}
	}
}

func TestTagReplacementNeedsAnExplicitRemoval(t *testing.T) {
	t.Parallel()
	report, err := CheckDocument(`{"version":1,"actions":[
        {"processor":"set","params":{"field":"tag","tag_key":"LABEL","template":"{isrc}"}},
        {"processor":"text_replace","params":{"field":"tag","tag_key":"ALBUM","pattern":"Live"}},
        {"processor":"remove_tag","params":{"tag_key":"GENRE"}},
        {"processor":"text_replace","params":{"field":"tag","tag_key":"GENRE","pattern":"Pop","replacement":"Rock"}},
        {"processor":"text_replace","params":{"field":"tag","tag_key":"DATE","match_mode":"regex","pattern":"^([0-9]{4}).*$","replacement":"$1"}}
    ],"tests":[{"input":{"record_label":"Custom","album":"Live","genre":"Pop","release_date":"unknown"},
       "expect":{"tags":{"ALBUM":"Live","GENRE":null,"LABEL":"Custom","DATE":"unknown"}}}]}`)
	if err != nil || !report.Verified {
		t.Fatalf("unintended change: %v %s", err, report.ErrorText())
	}
}

func TestTagReadsAndOrderedFallbacks(t *testing.T) {
	t.Parallel()
	report, err := CheckDocument(`{
		"version":1,
		"actions":[
			{"processor":"join","params":{"field":"tag","source":"artist","tag_key":"CREDITS","separator":" / "}},
			{"processor":"set","params":{"field":"tag","tag_key":"DISPLAY","template":"{tag:credits|album_artist} [{release_year}]"}},
			{"processor":"remove_tag","params":{"tag_key":"CREDITS"}},
			{"processor":"set","params":{"field":"tag","tag_key":"AFTER","template":"{tag:CREDITS}!"}}
		],"tests":[
			{"input":{"artists":["A","B"],"album_artist":"Group","release_date":"2020"},"expect":{"tags":{"DISPLAY":"A / B [2020]","CREDITS":null,"AFTER":null}}},
			{"input":{"album_artist":"Group","release_date":"2021"},"expect":{"tags":{"DISPLAY":"Group [2021]","AFTER":null}}},
			{"input":{"release_date":"2022"},"expect":{"tags":{"DISPLAY":null,"AFTER":null}}}
		]}`)
	if err != nil || !report.Verified {
		t.Fatalf("unexpected fallback: %v %s", err, report.ErrorText())
	}
	for _, tc := range []struct{ field, template string }{
		{"album", "{album|title}"}, {"album", "{album|tag:X}"}, {"title", "{initial:ALBUM}"},
		{"tag", "{tag:ALACBROKEN}"}, {"tag", "{initial:ARTISTS}"}, {"tag", "{tag:}"}, {"tag", "{album||title}"}, {"tag", "{album|unknown}"},
	} {
		params := map[string]string{"field": tc.field, "template": tc.template}
		if tc.field == "tag" {
			params["tag_key"] = "DISPLAY"
		}
		if _, err := Check(Document{Version: 1, Actions: []Action{{Processor: "set", Params: params}}}); err == nil {
			t.Errorf("accepted %q in %s", tc.template, tc.field)
		}
	}
}
