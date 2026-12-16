package outputrule

import "fmt"

// LibrarySample identifies one track even when titles repeat across albums.
type LibrarySample struct {
	Label   string `json:"label"`
	AlbumID string `json:"album_id"`
	SongID  string `json:"song_id"`
	Sample  Sample `json:"sample"`
}

func NewLibrarySample(s Sample) LibrarySample {
	return LibrarySample{
		Label:   fmt.Sprintf("%s — %s · %02d. %s", s.AlbumArtist, s.Album, s.SongNumber, s.Title),
		AlbumID: s.AlbumID, SongID: s.SongID, Sample: s,
	}
}

type LibrarySamples struct {
	Samples []LibrarySample `json:"samples"`
}

type LibraryPreviewRequest struct {
	DraftRule *Rule  `json:"draft_rule,omitempty"`
	Isolated  bool   `json:"isolated,omitempty"`
	AlbumID   string `json:"album_id,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

type LibraryPreviewItem struct {
	Label   string        `json:"label"`
	AlbumID string        `json:"album_id"`
	SongID  string        `json:"song_id"`
	Preview PreviewResult `json:"preview"`
}

type LibraryPreviewResult struct {
	Total   int                  `json:"total"`
	Matched int                  `json:"matched"`
	Changed int                  `json:"changed"`
	Items   []LibraryPreviewItem `json:"items"`
}

// PreviewLibrary compiles once, even for an empty selection, and evaluates
// the stored samples without the example metadata supplied by Preview.
func PreviewLibrary(base []Rule, in PreviewInput, samples []LibrarySample) (LibraryPreviewResult, error) {
	pipeline, err := Compile(previewRules(base, &in))
	if err != nil {
		return LibraryPreviewResult{}, err
	}
	out := LibraryPreviewResult{Total: len(samples), Items: make([]LibraryPreviewItem, 0, len(samples))}
	for _, row := range samples {
		in.Sample = row.Sample
		result := pipeline.evaluate(in)
		// Without a draft there is no condition to filter the selection.
		if result.Matched == nil || *result.Matched {
			out.Matched++
		}
		if result.PathChanged || len(result.ChangedTags) > 0 {
			out.Changed++
		}
		out.Items = append(out.Items, LibraryPreviewItem{
			Label: row.Label, AlbumID: row.AlbumID, SongID: row.SongID, Preview: result,
		})
	}
	return out, nil
}
