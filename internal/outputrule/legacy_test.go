package outputrule

import (
	"reflect"
	"testing"
)

// These JSON rows are the old SQLite format, including a separate first
// action. Check observable results after export, not just successful decoding.
func TestLegacyRowsRoundTripThroughPortableRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, row string
		sample    Sample
		want      map[string]string
		folder    string
	}{
		{"single", `"processor":"strip_album_suffix","params":{"suffixes":"single","apply_to":"paths"}`,
			Sample{Album: "Blue - EP - Single", AlbumArtist: "A"}, map[string]string{"ALBUM": "Blue - EP - Single"}, "A/Blue - EP"},
		{"repeat", `"processor":"strip_album_suffix","params":{"suffixes":"single,ep"}`,
			Sample{Album: "Blue - EP - Single - EP", AlbumArtist: "A"}, map[string]string{"ALBUM": "Blue", "ALBUMSORT": "Blue"}, "A/Blue"},
		{"keep", `"processor":"strip_album_suffix","params":{"suffixes":"ep"}`,
			Sample{Album: "Blue - EP (Live)"}, map[string]string{"ALBUM": "Blue - EP (Live)"}, ""},
		{"spaces", `"processor":"artist_separator","params":{"targets":"artist","separator":"; "},"actions":[{"processor":"artist_separator","params":{"targets":"album_artist","separator":" "}}]`,
			Sample{Artists: []string{"A", "B"}, AlbumArtists: []string{"M", "N"}, Album: "D"}, map[string]string{"ARTIST": "A; B", "ALBUMARTIST": "M N"}, "M N/D"},
		{"if-empty", `"processor":"map_tag","params":{"source":"static","static_value":"{artist}","target_key":"LABEL","overwrite":"if_empty"}`,
			Sample{RecordLabel: "Original"}, map[string]string{"LABEL": "Original"}, ""},
		{"static", `"processor":"map_tag","params":{"source":"static","static_value":"  {artist}  ","target_key":"LABEL","overwrite":"always"}`,
			Sample{Artist: "You", RecordLabel: "Original"}, map[string]string{"LABEL": "{artist}"}, ""},
		{"dates", `"processor":"format_date_tag","params":{"format":"YYYY"},"actions":[{"processor":"map_tag","params":{"source":"release_time"}},{"processor":"map_tag","params":{"source":"date","target_key":"YEAR"}}]`,
			Sample{ReleaseDate: "2020-12-14", TrackReleaseDate: "2019-04-05"}, map[string]string{"DATE": "2020", "ORIGINALDATE": "2019-04-05", "YEAR": "2020"}, ""},
		{"damage", `"processor":"tag_on_alac_damage","params":{"value":"{status} {frames} {bad_frames} {format} {literal}"}`,
			Sample{ALACBroken: "result=damaged; frames=4; noEnd=2; format=16/44100"}, map[string]string{"ROONTRACKTAG": "damaged 4 2 16/44100 {literal}"}, ""},
		{"siblings", `"match":"any","conditions":[{"field":"title","op":"eq","value":"A"},{"field":"title","op":"eq","value":"B"}],"processor":"tag_on_alac_damage","actions":[{"processor":"map_tag","params":{"source":"title","target_key":"MYTITLE"}}]`,
			Sample{Title: "B"}, map[string]string{"ROONTRACKTAG": "", "MYTITLE": "B"}, ""},
		{"edited", `"processor":"text_replace","params":{"pattern":"!","field":"artist"},"actions":[{"processor":"artist_separator"},{"processor":"template","params":{"template":"{album} [{release_year}]"}},{"processor":"write_tag","params":{"tag_key":"COPY","template":"{album}"}},{"processor":"remove_tag","params":{"tag_key":"GENRE"}}]`,
			Sample{Album: "Live", AlbumArtist: "Group", Artist: "A & B!", Artists: []string{"A", "B"}, ReleaseDate: "2026", Genre: "Pop"}, map[string]string{"COPY": "Live [2026]", "ARTIST": "A & B", "GENRE": ""}, "Group/Live [2026]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row, err := DecodeRule([]byte(`{"id":"legacy","enabled":true,` + tc.row + "}"))
			if err != nil {
				t.Fatal(err)
			}
			normalized, err := NormalizeRule(row)
			if err != nil {
				t.Fatal(err)
			}
			exported := normalized.Document()
			exported.Tests = []TestCase{{Input: &TestInput{Sample: tc.sample}, Expect: Expectation{Tags: map[string]*string{}}}}
			for k, v := range tc.want {
				if v == "" {
					exported.Tests[0].Expect.Tags[k] = nil
				} else {
					exported.Tests[0].Expect.Tags[k] = new(v)
				}
			}
			if tc.folder != "" {
				exported.Tests[0].Expect.AlbumFolder = &tc.folder
			}
			report, err := CheckDocument(exported.JSON())
			if err != nil || !report.Verified || !reflect.DeepEqual(exported, report.Document) {
				t.Fatalf("export changed: %v %s\n%s", err, report.ErrorText(), exported.JSON())
			}
		})
	}
}
