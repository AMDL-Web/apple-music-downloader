package db_test

import (
	"context"
	"testing"
	"time"

	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
)

func TestPruneDetachedHookEventsLeavesRecordChangedAndJobEventsIntact(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	ctx := context.Background()

	oldTime := time.Now().UTC().AddDate(0, 0, -100)
	recentTime := time.Now().UTC().AddDate(0, 0, -5)
	cutoff := time.Now().UTC().AddDate(0, 0, -90)

	// 1. Old detached hook event (should be pruned).
	if _, err := store.AddEvent(ctx, domain.Event{
		JobID: "", Type: domain.EventHookSucceeded, Phase: "plex", CreatedAt: oldTime,
	}); err != nil {
		t.Fatal(err)
	}
	// 2. Recent detached hook event (should stay).
	if _, err := store.AddEvent(ctx, domain.Event{
		JobID: "", Type: domain.EventHookFailed, Phase: "plex", CreatedAt: recentTime,
	}); err != nil {
		t.Fatal(err)
	}
	// 3. Old record_changed with empty job_id (MUST NOT be pruned).
	if _, err := store.AddEvent(ctx, domain.Event{
		JobID: "", Type: domain.EventRecordChanged, CreatedAt: oldTime,
	}); err != nil {
		t.Fatal(err)
	}
	// 4. Old job-scoped hook event (MUST NOT be pruned).
	if _, err := store.AddEvent(ctx, domain.Event{
		JobID: "job-1", Type: domain.EventHookSucceeded, Phase: "tg", CreatedAt: oldTime,
	}); err != nil {
		t.Fatal(err)
	}

	deleted, err := store.PruneDetachedHookEvents(ctx, cutoff)
	if err != nil {
		t.Fatalf("PruneDetachedHookEvents: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}

	detached, err := store.ListHookEvents(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(detached) != 1 || detached[0].Type != domain.EventHookFailed {
		t.Fatalf("remaining detached hook events = %+v, want only recent hook_failed", detached)
	}
	jobHooks, err := store.ListHookEvents(ctx, "job-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobHooks) != 1 {
		t.Fatalf("job-scoped hook events = %d, want 1", len(jobHooks))
	}
	milestones, err := store.ListMilestoneEventsAfterLimit(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(milestones) != 1 || milestones[0].Type != domain.EventRecordChanged {
		t.Fatalf("record_changed unexpectedly pruned: %+v", milestones)
	}
}
