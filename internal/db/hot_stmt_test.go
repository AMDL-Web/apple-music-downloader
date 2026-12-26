package db

import (
	"context"
	"strconv"
	"sync"
	"testing"

	"amdl/internal/domain"
)

func TestHotPreparedStatementsConcurrentAccessAndClose(t *testing.T) {
	t.Parallel()
	s := openTemplateStoreWith(t, Options{})
	ctx := context.Background()
	stamp := now()

	const numJobs = 4
	items := make([]domain.JobItem, numJobs)
	for i := range numJobs {
		id := "hot-" + strconv.Itoa(i)
		if err := s.CreateJob(ctx, domain.Job{ID: id, Type: "album", Status: domain.JobRunning, CreatedAt: stamp, UpdatedAt: stamp}); err != nil {
			t.Fatal(err)
		}
		items[i] = domain.JobItem{ID: id + "-it", JobID: id, Index: 1, Status: domain.ItemDownloading, CreatedAt: stamp, UpdatedAt: stamp}
		if err := s.CreateItem(ctx, items[i]); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	for i := range numJobs {
		it := items[i]
		wg.Go(func() {
			for step := range 25 {
				it.Progress.Download = float64(step+1) / 25.0
				it.UpdatedAt = now()
				stored, err := s.UpdateItemAndAddEvent(ctx, it, domain.Event{
					JobID:  it.JobID,
					ItemID: it.ID,
					Type:   domain.EventItemProgress,
					Phase:  "downloading",
				})
				if err != nil {
					t.Errorf("UpdateItemAndAddEvent(%s): %v", it.JobID, err)
					return
				}
				if stored.ID <= 0 {
					t.Errorf("stored event ID = %d, want > 0", stored.ID)
					return
				}
			}
		})
		wg.Go(func() {
			for range 40 {
				if st, err := s.GetJobStatus(ctx, it.JobID); err != nil || st != domain.JobRunning {
					t.Errorf("GetJobStatus(%s) = (%q, %v), want running", it.JobID, st, err)
					return
				}
				if _, err := s.ListEventsAfterLimit(ctx, it.JobID, 0, 50); err != nil {
					t.Errorf("ListEventsAfterLimit(%s): %v", it.JobID, err)
					return
				}
				if _, err := s.ListMilestoneEventsAfterLimit(ctx, 0, 50); err != nil {
					t.Errorf("ListMilestoneEventsAfterLimit: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()

	for i := range numJobs {
		id := "hot-" + strconv.Itoa(i)
		evs, err := s.ListEventsAfterLimit(ctx, id, 0, 100)
		if err != nil {
			t.Fatalf("ListEventsAfterLimit(%s): %v", id, err)
		}
		if len(evs) != 25 {
			t.Fatalf("job %s events = %d, want 25", id, len(evs))
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Store.Close() with prepared statements failed: %v", err)
	}
}

func BenchmarkHotSSEQueries(b *testing.B) {
	s, items := progressFixture(b)
	ctx := b.Context()
	// Seed 200 progress events for job "run".
	var lastID int64
	for i := range 200 {
		it := items[i%len(items)]
		ev := progressSample(&it)
		stored, err := s.UpdateItemAndAddEvent(ctx, it, ev)
		if err != nil {
			b.Fatal(err)
		}
		lastID = stored.ID
	}

	b.Run("ListEventsAfterLimit_Empty", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			evs, err := s.ListEventsAfterLimit(ctx, "run", lastID, 512)
			if err != nil || len(evs) != 0 {
				b.Fatalf("ListEventsAfterLimit = %d, %v", len(evs), err)
			}
		}
	})

	b.Run("ListEventsAfterLimit_4Events", func(b *testing.B) {
		afterID := lastID - 4
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			evs, err := s.ListEventsAfterLimit(ctx, "run", afterID, 512)
			if err != nil || len(evs) != 4 {
				b.Fatalf("ListEventsAfterLimit = %d, %v", len(evs), err)
			}
		}
	})

	b.Run("GetJobStatus", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			st, err := s.GetJobStatus(ctx, "run")
			if err != nil || st != domain.JobRunning {
				b.Fatalf("GetJobStatus = %q, %v", st, err)
			}
		}
	})

	b.Run("UpdateItemAndAddEvent_Single", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			it := items[i%len(items)]
			ev := progressSample(&it)
			if _, err := s.UpdateItemAndAddEvent(ctx, it, ev); err != nil {
				b.Fatal(err)
			}
		}
	})

	_ = strconv.Itoa(0)
}
