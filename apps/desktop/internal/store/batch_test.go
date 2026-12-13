package store

import (
	"testing"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestBatchFollowsRunsNotHistoryOrFeedOrder(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	first := domain.Job{ID: "a", Status: domain.JobRunning, Type: "playlist", TotalItems: 4, CompletedItems: 2}
	second := domain.Job{ID: "b", Status: domain.JobRunning, Type: "album", TotalItems: 12, CompletedItems: 6}
	next := domain.Job{ID: "c", Status: domain.JobQueued, Type: "album"}
	s.ApplySnapshot(client.DownloadList{
		Downloads:    []domain.Job{{ID: "old", Status: domain.JobCompleted}, next, second, first},
		StatusCounts: domain.JobStatusCounts{Total: 4, Running: 2, Queued: 1, Completed: 1},
	})
	if b := s.Batch(); !b.Mixed || b.Total() != 3 || b.Covers[0].Status != domain.JobRunning || s.BatchProgress() != 1.0/3 {
		t.Fatalf("initial batch: %+v progress %v", b, s.BatchProgress())
	}
	// Detail can finish ahead of the list feed. Do not count the run
	// twice while the global status counts are catching up.
	first.Status = domain.JobCompleted
	s.applyDetail(first.ID, client.DownloadDetail{Job: first})
	if b := s.Batch(); b.Running != 1 || b.Completed != 1 || b.Total() != 3 || s.BatchProgress() != .5 {
		t.Fatalf("after detail: %+v progress %v", b, s.BatchProgress())
	}
	s.ApplyMessage(domain.DownloadFeedMessage{Type: "download_upserted", Job: &first,
		StatusCounts: domain.JobStatusCounts{Total: 4, Completed: 2, Running: 1, Queued: 1}})
	s.remove(next.ID)
	if b := s.Batch(); !b.Mixed || b.Completed != 1 || b.Total() != 2 || s.BatchProgress() != .75 {
		t.Fatalf("after duplicate finish and removal: %+v progress %v", b, s.BatchProgress())
	}
	second.Status = domain.JobFailed
	s.upsert(second)
	s.upsert(next)
	if b := s.Batch(); b.Mixed || b.Total() != 1 || b.Completed != 0 || s.BatchProgress() != 0 {
		t.Fatalf("previous batch leaked into a new queue: %+v", b)
	}
}

func TestBatchIncludesUnseenQueueTail(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.ApplySnapshot(client.DownloadList{
		Downloads:    []domain.Job{{ID: "a", Type: "album", Status: domain.JobRunning, TotalItems: 2, CompletedItems: 1}},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 249, Total: 250},
	})
	if b := s.Batch(); b.Total() != 250 || !b.Mixed || s.BatchProgress() != .5/250 {
		t.Fatalf("truncated batch: %+v progress %v", b, s.BatchProgress())
	}
}
