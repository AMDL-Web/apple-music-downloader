package store

import (
	"testing"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestStartingAlbumPreservesSelectionUntilRecordFeed(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "12"}
	hit := client.SearchHit{Type: "album", ID: ref.ID, TrackCount: 12}
	s.SeedQueue([]Record{{Ref: ref, WantedAll: true, ReleaseTrackCount: 12, Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 12, TracksWanted: 12}}})
	// The run answer may beat the first resource_updated. A sparse mark
	// must not hide a whole-album run behind the partial-album page.
	s.noteSubmitted(domain.BatchSubmitResponse{Results: []domain.SubmitResult{{Status: domain.SubmitDuplicateActive, Resource: &ref, ExistingJobID: "again"}}})
	if state, id := s.HitMark(hit); state != MarkActive || id != "again" {
		t.Fatalf("whole album marked %v, run %q", state, id)
	}
}
