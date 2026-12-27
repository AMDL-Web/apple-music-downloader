package db

import (
	"testing"

	"amdl/internal/domain"
)

func TestReconcileCloudUploadsDistinguishesEmptySnapshotFromNoUpdate(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	ctx := t.Context()
	// Identical keys in two accounts exercise the scope of the deletion.
	for _, acct := range []string{"alpha", "beta"} {
		job := domain.CloudJobSummary{
			ID: "job-" + acct, Kind: domain.CloudJobKindUploadFiles, AccountID: acct,
			Status: domain.CloudJobCompleted, CreatedAt: now(), UpdatedAt: now(),
		}
		if err := s.CreateCloudJob(ctx, domain.CloudJobDetail{JobSummary: job}, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveCloudItem(ctx, acct, domain.CloudJobItem{
			ID: "item-" + acct, JobID: job.ID, SourceKind: "file", DedupeKey: "K", CloudID: 17,
			Status: domain.CloudItemCompleted, Outcome: domain.CloudOutcomeUploaded, UpdatedAt: now(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(acct string, want bool) {
		t.Helper()
		item, ok, err := s.CloudUpload(ctx, acct, "K")
		if err != nil || ok != want || ok && item.CloudID != 17 {
			t.Fatalf("receipt for %s present=%v want=%v id=%v err=%v", acct, ok, want, item.CloudID, err)
		}
	}
	if err := s.ReconcileCloudUploads(ctx, "alpha", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	check("alpha", true)
	check("beta", true)
	if err := s.ReconcileCloudUploads(ctx, "alpha", nil, nil, map[uint32]bool{}); err != nil {
		t.Fatal(err)
	}
	check("beta", true)
	check("alpha", false)
}
