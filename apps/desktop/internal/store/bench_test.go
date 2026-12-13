package store

import (
	"fmt"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func seedBenchmarkStore(b *testing.B, n int) *Store {
	b.Helper()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	s := New(func(fn func()) { fn() }, nil)
	s.SetClock(func() time.Time { return now })
	downloads := make([]domain.Job, 0, n)
	records := make([]Record, 0, n/2)
	for i := range n {
		created := now.Add(-time.Duration(i+1) * time.Minute)
		dj := domain.Job{
			ID:           fmt.Sprintf("job-%03d", i),
			Type:         "album",
			Title:        fmt.Sprintf("Album %03d", i),
			ArtistName:   fmt.Sprintf("Artist %03d", i%32),
			ResourceKind: domain.ResourceAlbum,
			ResourceID:   fmt.Sprintf("alb-%03d", i),
			TotalItems:   12,
			CreatedAt:    created,
			UpdatedAt:    created.Add(30 * time.Second),
		}
		switch {
		case i == 0:
			dj.Status = domain.JobRunning
			started := created.Add(5 * time.Second)
			dj.StartedAt = &started
			dj.CompletedItems = 5
		case i < 20:
			dj.Status = domain.JobQueued
			ord := int64(i * 100)
			dj.QueueOrder = &ord
		default:
			dj.Status = domain.JobCompleted
			done := created.Add(45 * time.Second)
			dj.FinishedAt = &done
			dj.CompletedItems = 12
			records = append(records, Record{
				Ref:        domain.ResourceRef{Kind: domain.ResourceAlbum, ID: dj.ResourceID},
				State:      domain.RecordComplete,
				ActivityAt: done,
			})
		}
		downloads = append(downloads, dj)
	}
	s.ApplySnapshot(client.DownloadList{
		Downloads: downloads,
		StatusCounts: domain.JobStatusCounts{
			Running:   1,
			Queued:    19,
			Completed: n - 20,
			Total:     n,
		},
	})
	s.SeedQueue(records)
	// Warm caches once before timing steady-state per-frame hits.
	_ = s.Finished()
	_ = s.Queued()
	_, _ = s.QueueRows(TabAll)
	_ = s.Now()
	_ = s.Summary()
	return s
}

func BenchmarkStoreDerivedCaches200Jobs(b *testing.B) {
	s := seedBenchmarkStore(b, 200)

	b.Run("Finished", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if len(s.Finished()) == 0 {
				b.Fatal("empty finished")
			}
		}
	})
	b.Run("Queued", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if len(s.Queued()) == 0 {
				b.Fatal("empty queued")
			}
		}
	})
	b.Run("QueueRows", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rows, _ := s.QueueRows(TabAll)
			if len(rows) == 0 {
				b.Fatal("empty rows")
			}
		}
	})
	b.Run("Now", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if s.Now() == nil {
				b.Fatal("nil now")
			}
		}
	})
	b.Run("Summary", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if s.Summary().Running != 1 {
				b.Fatal("bad summary")
			}
		}
	})
	b.Run("QueueFrameBurst", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			// Mirrors one Queue screen frame's steady-state store reads.
			_ = s.Finished()
			_ = s.Queued()
			_, _ = s.QueueRows(TabAll)
			_ = s.Now()
			_ = s.Finished()
			_ = s.Finished()
			_ = s.Finished()
			_ = s.Now()
			_ = s.Finished()
			_ = s.Now()
			_ = s.Finished()
			_, _ = s.QueueRows(TabAll)
			_ = s.Queued()
			_ = s.Summary()
		}
	})
}
