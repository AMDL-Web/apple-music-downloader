package outputrule

import (
	"maps"
	"testing"
)

func presetDocument(t *testing.T, id string) Document {
	t.Helper()
	for _, p := range Presets() {
		if p.ID == id {
			return p.Document
		}
	}
	t.Fatalf("unknown preset %q", id)
	return Document{}
}

func TestFeaturedCreditOnlyInFilename(t *testing.T) {
	t.Parallel()
	doc := presetDocument(t, "hide_featured_artist")
	for _, tc := range []struct{ title, filename string }{
		{"Midnight (feat. Luna)", "Midnight"},
		{"夜 (FT. 星 & 空)", "夜"},
		{"Sky (Live) (Feat. A)", "Sky (Live)"},
		{"Sky (feat. A) (Live)", "Sky (feat. A) (Live)"},
		{"Sky (Live)", "Sky (Live)"},
		{"Sky feat. A", "Sky feat. A"},
		{"Sky (feat.   )", "Sky (feat.   )"},
		{"(feat. A)", "(feat. A)"},
	} {
		doc.Tests = append(doc.Tests, TestCase{
			Name:  tc.title,
			Input: &TestInput{Sample: Sample{Title: tc.title, Artist: "A & B", Album: "Sky (feat. Guest)", AlbumArtist: "A"}},
			Expect: Expectation{
				Tags:        map[string]*string{"TITLE": &tc.title, "TITLESORT": &tc.title, "ARTIST": new("A & B")},
				AlbumFolder: new("A/Sky (feat. Guest)"), TrackFile: new("01. " + tc.filename + ".m4a"),
				PathChanged: new(tc.title != tc.filename),
			},
		})
	}
	result, err := CheckDocument(doc.JSON())
	if err != nil || !result.Verified {
		t.Fatalf("filename preset: %v\n%s", err, result.ErrorText())
	}
	for _, r := range result.Results {
		if r.Actual.AffectsAlbumPath || !maps.Equal(r.Actual.BeforeTags, r.Actual.AfterTags) {
			t.Errorf("filename cleanup changed album routing or tags: %+v", r.Actual)
		}
	}
}

func TestPresetPreviewsShowTheirEffect(t *testing.T) {
	t.Parallel()
	for _, p := range Presets() {
		draft := p.Document.Rule("", true)
		res, err := Preview(nil, PreviewInput{DraftRule: &draft})
		if err != nil || (!res.PathChanged && len(res.ChangedTags) == 0) {
			t.Errorf("%s has no visible effect on the built-in example: %+v, %v", p.ID, res, err)
		}
	}
}
