package jobs

import (
	"context"
	"testing"

	"amdl/internal/domain"
)

func TestSubmitLibraryPlaylistCreatesPlaylistRecord(t *testing.T) {
	t.Parallel()
	manager := newTestManager(t)
	ctx := context.Background()

	const playlistURL = "playlist|cn|p.mix1"
	resp := manager.SubmitBatch(ctx, []string{playlistURL}, nil)
	if resp.Accepted != 1 || len(resp.Results) != 1 {
		t.Fatalf("SubmitBatch = %+v, want 1 accepted", resp)
	}
	res := resp.Results[0]
	if res.Status != domain.SubmitAccepted || res.Resource == nil || res.Resource.Kind != domain.ResourcePlaylist || res.Resource.ID != "p.mix1" {
		t.Fatalf("result = %+v, want accepted ResourcePlaylist p.mix1", res)
	}
	if res.Job == nil || res.Job.ResourceKind != domain.ResourcePlaylist || res.Job.ResourceID != "p.mix1" {
		t.Fatalf("job = %+v, want playlist record run for p.mix1", res.Job)
	}
}
