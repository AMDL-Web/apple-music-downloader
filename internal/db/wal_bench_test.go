package db

import (
	"database/sql"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"amdl/internal/domain"
)

const progressTracks = 20

func progressFixture(b *testing.B) (*Store, []domain.JobItem) {
	b.Helper()
	s := openTemplateStoreWith(b, Options{})
	stamp := now()
	job := domain.Job{ID: "run", Type: "album", Status: domain.JobRunning, CreatedAt: stamp, UpdatedAt: stamp}
	if err := s.CreateJob(b.Context(), job); err != nil {
		b.Fatal(err)
	}
	items := make([]domain.JobItem, progressTracks)
	for i := range items {
		items[i] = domain.JobItem{ID: strconv.Itoa(i), JobID: job.ID, Index: i, Status: domain.ItemDownloading, CreatedAt: stamp, UpdatedAt: stamp}
	}
	if err := s.CreateItems(b.Context(), items); err != nil {
		b.Fatal(err)
	}
	return s, items
}

func progressSample(item *domain.JobItem) domain.Event {
	item.Progress.DownloadBytes += 4096
	item.UpdatedAt = now()
	payload, err := json.Marshal(item)
	if err != nil {
		panic(err)
	}
	return domain.Event{JobID: item.JobID, ItemID: item.ID, Type: domain.EventItemProgress, Phase: string(item.Status), Payload: payload}
}

// BenchmarkWALDownloads times the cursor and page reads of GET /downloads
// under sustained write contention. Use a disk-backed TMPDIR and a fixed
// sample count, e.g. -bench WALDownloads -benchtime=1000x -cpu=4 -count=3.
func BenchmarkWALDownloads(b *testing.B) {
	for _, workload := range []string{"Progress20", "Library100"} {
		b.Run(workload, func(b *testing.B) {
			s, items := progressFixture(b)
			ctx := b.Context()
			page := make([]domain.AppleLibraryItem, 100)
			for i := range page {
				page[i].ID = strconv.Itoa(i)
			}
			write := func(i, n int) error {
				if workload == "Progress20" {
					ev := progressSample(&items[i])
					_, err := s.UpdateItemAndAddEvent(ctx, items[i], ev)
					return err
				}
				for j := range page {
					page[j].Name = strconv.Itoa(n)
				}
				_, err := s.UpsertAppleLibraryItems(ctx, "account", "songs", page, "sync", true)
				return err
			}

			stop := make(chan struct{})
			var writers, ready sync.WaitGroup
			nwriters := 1
			if workload == "Progress20" {
				nwriters = len(items)
			}
			ready.Add(nwriters)
			for i := range nwriters {
				writers.Go(func() {
					err := write(i, 0)
					ready.Done()
					if err != nil {
						b.Error(err)
						return
					}
					for n := 1; ; n++ {
						select {
						case <-stop:
							return
						default:
						}
						if err := write(i, n); err != nil {
							b.Error(err)
							return
						}
					}
				})
			}
			ready.Wait()
			samples := make([]time.Duration, b.N)
			var readers sync.WaitGroup
			b.ResetTimer()
			const parallel = 4
			for i := range parallel {
				readers.Go(func() {
					for j := i; j < b.N; j += parallel {
						start := time.Now()
						if _, err := s.LatestGlobalEventID(ctx); err != nil {
							b.Error(err)
							return
						}
						if _, _, _, err := s.ListJobsWithCounts(ctx, JobListFilter{}); err != nil {
							b.Error(err)
							return
						}
						samples[j] = time.Since(start)
					}
				})
			}
			readers.Wait()
			b.StopTimer()
			close(stop)
			writers.Wait()
			slices.Sort(samples)
			b.ReportMetric(float64(samples[(b.N-1)/2])/1e3, "us/p50")
			b.ReportMetric(float64(samples[(b.N*99-1)/100])/1e3, "us/p99")
		})
	}
}

// BenchmarkProgressCommits compares the same twenty updates and event
// inserts, assuming all tracks are ready together. Grouping is an optimistic
// bound: no queue, timer, cross-caller cancellation or publish coordination.
func BenchmarkProgressCommits(b *testing.B) {
	for _, size := range []int{1, progressTracks} {
		b.Run("Batch"+strconv.Itoa(size), func(b *testing.B) {
			s, items := progressFixture(b)
			ctx := b.Context()
			events := make([]domain.Event, len(items))
			b.ResetTimer()
			for range b.N {
				for i := range items {
					events[i] = progressSample(&items[i])
				}
				if size == 1 {
					for i, item := range items {
						if _, err := s.UpdateItemAndAddEvent(ctx, item, events[i]); err != nil {
							b.Fatal(err)
						}
					}
					continue
				}
				_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
					for i := range items {
						if _, err := tx.ExecContext(ctx, updateItemSQL, itemUpdateArgs(items[i])...); err != nil {
							return struct{}{}, err
						}
						if _, err := addEvent(ctx, tx, events[i]); err != nil {
							return struct{}{}, err
						}
					}
					return struct{}{}, nil
				})
				if err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			rate := float64(b.N*len(items)) / b.Elapsed().Seconds()
			b.ReportMetric(rate, "events/s")
			b.ReportMetric(rate/float64(size), "tx/s")
		})
	}
}

// BenchmarkProgressCadence measures how often individual writes actually
// queue at the default 500 ms meter interval. Use -benchtime=10x. Independent
// starts use fixed random phases. Aligned starts model a simultaneous burst.
func BenchmarkProgressCadence(b *testing.B) {
	for _, mode := range []string{"Independent", "Aligned"} {
		b.Run(mode, func(b *testing.B) {
			s, items := progressFixture(b)
			const interval = 500 * time.Millisecond
			rng := rand.New(rand.NewPCG(1, 2))
			samples := make([]time.Duration, b.N*len(items))
			var tracks sync.WaitGroup
			before := s.db.Stats()
			b.ResetTimer()
			start := time.Now()
			for i := range items {
				var phase time.Duration
				if mode == "Independent" {
					phase = time.Duration(rng.Int64N(int64(interval)))
				}
				tracks.Go(func() {
					for n := range b.N {
						time.Sleep(time.Until(start.Add(time.Duration(n)*interval + phase)))
						ev := progressSample(&items[i])
						t := time.Now()
						if _, err := s.UpdateItemAndAddEvent(b.Context(), items[i], ev); err != nil {
							b.Error(err)
							return
						}
						samples[n*len(items)+i] = time.Since(t)
					}
				})
			}
			tracks.Wait()
			b.StopTimer()
			slices.Sort(samples)
			waits := s.db.Stats().WaitCount - before.WaitCount
			b.ReportMetric(100*float64(waits)/float64(len(samples)), "queued-%")
			b.ReportMetric(float64(samples[(len(samples)*99-1)/100])/1e3, "us/p99")
		})
	}
}
