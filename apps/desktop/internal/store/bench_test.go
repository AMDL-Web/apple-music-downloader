package store

import (
	"encoding/json"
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

type benchPlaylistEnv struct {
	store     *Store
	clock     *time.Time
	activeIDs []string
	// batches[jobIdx][phase] holds pre-decoded SSE batches ready for UI-thread delivery.
	batches [][][]decodedJobEvent
}

func seedPlaylistBenchmarkEnv(b *testing.B, totalJobs, activeJobs, tracksPerActive, batchSize int) *benchPlaylistEnv {
	b.Helper()
	clock := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	s := New(func(fn func()) { fn() }, nil)
	s.SetClock(func() time.Time { return clock })

	downloads := make([]domain.Job, 0, totalJobs)
	records := make([]Record, 0, totalJobs/2)
	activeIDs := make([]string, 0, activeJobs)
	queuedCount := 19
	if totalJobs-activeJobs < queuedCount {
		queuedCount = max(0, totalJobs-activeJobs)
	}
	for i := range totalJobs {
		created := clock.Add(-time.Duration(i+1) * time.Minute)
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
		case i < activeJobs:
			dj.Type = "playlist"
			dj.ResourceKind = domain.ResourcePlaylist
			dj.ResourceID = fmt.Sprintf("pl-%03d", i)
			dj.Title = fmt.Sprintf("Mega Playlist %03d", i)
			dj.TotalItems = tracksPerActive
			dj.Status = domain.JobRunning
			started := created.Add(5 * time.Second)
			dj.StartedAt = &started
			activeIDs = append(activeIDs, dj.ID)
		case i < activeJobs+queuedCount:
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
			Running:   activeJobs,
			Queued:    queuedCount,
			Completed: totalJobs - activeJobs - queuedCount,
			Total:     totalJobs,
		},
	})
	s.SeedQueue(records)

	batches := make([][][]decodedJobEvent, activeJobs)
	for aj, jobID := range activeIDs {
		j := s.Job(jobID)
		started := *j.StartedAt
		nCompleted := tracksPerActive * 40 / 100
		nSkipped := tracksPerActive * 5 / 100
		nFailed := tracksPerActive * 2 / 100
		activeStart := nCompleted + nSkipped + nFailed
		activeWindow := min(max(batchSize, 32), tracksPerActive-activeStart)

		items := make([]domain.JobItem, tracksPerActive)
		for idx := range tracksPerActive {
			it := domain.JobItem{
				ID:          fmt.Sprintf("%s-it-%04d", jobID, idx),
				JobID:       jobID,
				AdamID:      fmt.Sprintf("adam-%d-%d", aj, idx),
				Kind:        "song",
				Index:       idx + 1,
				Title:       fmt.Sprintf("Track Title Number %04d", idx+1),
				Artist:      fmt.Sprintf("Artist Name %02d", idx%24),
				Album:       fmt.Sprintf("Playlist Album %02d", idx%40),
				DurationMS:  215_000,
				ArtworkURL:  "https://is1-ssl.mzstatic.com/image/thumb/Music221/v4/aa/bb/cc/cover.jpg/600x600bb.jpg",
				Codec:       "alac",
				BitDepth:    24,
				SampleRate:  48000,
				CreatedAt:   started,
				UpdatedAt:   started.Add(time.Duration(idx+1) * 10 * time.Millisecond),
				MaxAttempts: 3,
				Attempt:     1,
			}
			switch {
			case idx < nCompleted:
				it.Status = domain.ItemCompleted
				it.FileSize = 42_000_000
				it.OutputPath = fmt.Sprintf("/music/playlist/%04d.m4a", idx+1)
				it.Progress = domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1, DownloadBytes: 42_000_000, Remuxed: true, Verified: true, Tagged: true, Saved: true}
			case idx < nCompleted+nSkipped:
				it.Status = domain.ItemSkipped
				it.OutputPath = fmt.Sprintf("/music/playlist/%04d.m4a", idx+1)
				it.Progress = domain.ItemProgress{Resolved: true}
			case idx < activeStart:
				it.Status = domain.ItemFailed
				it.Error = "transient network timeout"
				it.Progress = domain.ItemProgress{Resolved: true, Download: 0.35, DownloadBytes: 12_000_000}
			case idx < activeStart+activeWindow:
				if idx%4 == 0 {
					it.Status = domain.ItemDecrypting
					it.Progress = domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 0.4, DownloadBytes: 38_000_000}
				} else {
					it.Status = domain.ItemDownloading
					it.Progress = domain.ItemProgress{Resolved: true, Download: 0.25, DownloadBytes: 10_000_000}
				}
			default:
				it.Status = domain.ItemQueued
			}
			items[idx] = it
		}
		s.applyDetail(jobID, client.DownloadDetail{
			Job:         j.Job,
			Items:       items,
			EventCursor: 1,
		})

		// Pre-build 16 alternating SSE batches:
		// - 7/8 batches carry pure ItemDownloading / ItemDecrypting progress ticks.
		// - Batch 7 transitions one active track to ItemCompleted (rebuilding Album.Runs);
		//   Batch 15 resets that track back to ItemDownloading so steady-state finished
		//   count remains realistic across arbitrarily many b.Loop() iterations.
		const numPhases = 16
		jobBatches := make([][]decodedJobEvent, numPhases)
		toggleSlot := activeStart + activeWindow - 1
		for phase := range numPhases {
			batch := make([]decodedJobEvent, batchSize)
			for k := range batchSize {
				slot := activeStart + (k % max(1, activeWindow-1))
				it := items[slot]
				evType := domain.EventItemProgress
				if k == batchSize-1 && (phase == 7 || phase == 15) {
					slot = toggleSlot
					it = items[slot]
					if phase == 7 {
						it.Status = domain.ItemCompleted
						it.FileSize = 44_000_000
						it.OutputPath = fmt.Sprintf("/music/playlist/%04d.m4a", slot+1)
						it.Progress = domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1, DownloadBytes: 44_000_000, Remuxed: true, Verified: true, Tagged: true, Saved: true}
						it.UpdatedAt = clock.Add(time.Duration(phase+1) * time.Second)
						evType = domain.EventItemCompleted
					} else {
						it.Status = domain.ItemDownloading
						it.FileSize = 0
						it.OutputPath = ""
						it.Progress = domain.ItemProgress{Resolved: true, Download: 0.15, DownloadBytes: 6_000_000}
						it.UpdatedAt = clock.Add(time.Duration(phase+1) * time.Second)
					}
				} else {
					frac := 0.10 + float64((phase*7+k*3)%85)/100.0
					it.Status = domain.ItemDownloading
					it.Progress = domain.ItemProgress{
						Resolved:      true,
						Download:      frac,
						DownloadBytes: int64(frac * 40_000_000),
					}
					it.UpdatedAt = clock.Add(time.Duration(phase*batchSize+k) * time.Millisecond)
				}
				raw, err := json.Marshal(it)
				if err != nil {
					b.Fatal(err)
				}
				itCopy := it
				batch[k] = decodedJobEvent{
					ev: domain.Event{
						ID:        int64(phase*batchSize + k + 2),
						JobID:     jobID,
						ItemID:    itCopy.ID,
						Type:      evType,
						Payload:   raw,
						CreatedAt: itCopy.UpdatedAt,
					},
					item: &itCopy,
				}
			}
			jobBatches[phase] = batch
		}
		batches[aj] = jobBatches
	}

	s.OpenDetail(activeIDs[0])
	_ = s.Summary()
	_ = s.Now()
	if d := s.Detail(); d != nil {
		_ = d.Album()
	}
	_, _ = s.QueueRows(TabAll)
	_ = s.TakeDirty()

	return &benchPlaylistEnv{
		store:     s,
		clock:     &clock,
		activeIDs: activeIDs,
		batches:   batches,
	}
}

func deliverBenchJobBatch(s *Store, id string, batch []decodedJobEvent) {
	s.applyDecodedEvents(id, batch)
}

func readBenchUIFrame(s *Store, now time.Time) {
	_ = s.Summary()
	_ = s.Now()
	if d := s.Detail(); d != nil {
		_ = d.Album()
		_ = d.Phase()
		_ = d.ShownSpeed(now)
		_ = d.RemainingAt(now)
	}
	_, _ = s.QueueRows(TabAll)
	_ = s.TakeDirty()
}

func BenchmarkSSEBurstActivePlaylist1000(b *testing.B) {
	env := seedPlaylistBenchmarkEnv(b, 200, 1, 1000, 16)
	jobID := env.activeIDs[0]
	batches := env.batches[0]
	seq := int64(10)
	step := 0

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		*env.clock = env.clock.Add(sseCoalesceInterval)
		batch := batches[step%len(batches)]
		for i := range batch {
			seq++
			batch[i].ev.ID = seq
		}
		deliverBenchJobBatch(env.store, jobID, batch)
		readBenchUIFrame(env.store, *env.clock)
		step++
	}
}

func BenchmarkSSEBurstActivePlaylist5000(b *testing.B) {
	env := seedPlaylistBenchmarkEnv(b, 200, 1, 5000, 32)
	jobID := env.activeIDs[0]
	batches := env.batches[0]
	seq := int64(10)
	step := 0

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		*env.clock = env.clock.Add(sseCoalesceInterval)
		batch := batches[step%len(batches)]
		for i := range batch {
			seq++
			batch[i].ev.ID = seq
		}
		deliverBenchJobBatch(env.store, jobID, batch)
		readBenchUIFrame(env.store, *env.clock)
		step++
	}
}

func BenchmarkMultiJobSSEBurst5000(b *testing.B) {
	// 4 concurrent active playlists x 1,250 tracks = 5,000 total tracks.
	env := seedPlaylistBenchmarkEnv(b, 200, 4, 1250, 16)
	seq := int64(10)
	step := 0

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		*env.clock = env.clock.Add(sseCoalesceInterval)
		aj := step % len(env.activeIDs)
		phase := (step / len(env.activeIDs)) % len(env.batches[aj])
		batch := env.batches[aj][phase]
		for i := range batch {
			seq++
			batch[i].ev.ID = seq
		}
		deliverBenchJobBatch(env.store, env.activeIDs[aj], batch)
		readBenchUIFrame(env.store, *env.clock)
		step++
	}
}

func BenchmarkSSESingleEventActivePlaylist5000(b *testing.B) {
	// Single-event applyDecodedEvent path (measures pure DOD + O(1) incremental
	// speedup independent of batch-level coalescing).
	env := seedPlaylistBenchmarkEnv(b, 200, 1, 5000, 32)
	jobID := env.activeIDs[0]
	batches := env.batches[0]
	seq := int64(10)
	step := 0

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		*env.clock = env.clock.Add(time.Millisecond)
		batch := batches[(step/32)%len(batches)]
		de := batch[step%len(batch)]
		seq++
		de.ev.ID = seq
		env.store.applyDecodedEvent(jobID, de)
		readBenchUIFrame(env.store, *env.clock)
		step++
	}
}

func seedMassOSTBenchmarkEnv(b *testing.B, completedToday, queuedCount, activeJobs, tracksPerAlbum, batchSize int) *benchPlaylistEnv {
	b.Helper()
	totalJobs := completedToday + queuedCount + activeJobs
	clock := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	s := New(func(fn func()) { fn() }, nil)
	s.SetClock(func() time.Time { return clock })

	downloads := make([]domain.Job, 0, totalJobs)
	records := make([]Record, 0, totalJobs)
	activeIDs := make([]string, 0, activeJobs)

	for i := range totalJobs {
		// Keep all timestamps within today [05:30, 18:00] so every completed OST
		// counts toward Summary().CompletedToday / TracksToday.
		created := clock.Add(-time.Duration(i+1) * 15 * time.Second)
		dj := domain.Job{
			ID:           fmt.Sprintf("ost-%04d", i),
			Type:         "album",
			Title:        fmt.Sprintf("Original Soundtrack Vol. %04d (2-Disc Edition)", i+1),
			ArtistName:   fmt.Sprintf("Composer %03d", i%64),
			ResourceKind: domain.ResourceAlbum,
			ResourceID:   fmt.Sprintf("ost-alb-%04d", i),
			TotalItems:   tracksPerAlbum,
			CreatedAt:    created,
			UpdatedAt:    created.Add(5 * time.Second),
		}
		switch {
		case i < activeJobs:
			dj.Status = domain.JobRunning
			started := created.Add(2 * time.Second)
			dj.StartedAt = &started
			activeIDs = append(activeIDs, dj.ID)
			records = append(records, Record{
				Ref:         domain.ResourceRef{Kind: domain.ResourceAlbum, ID: dj.ResourceID},
				State:       domain.RecordPartial,
				ActiveJobID: dj.ID,
				ActivityAt:  started,
			})
		case i < activeJobs+queuedCount:
			dj.Status = domain.JobQueued
			ord := int64((i - activeJobs + 1) * 100)
			dj.QueueOrder = &ord
			records = append(records, Record{
				Ref:         domain.ResourceRef{Kind: domain.ResourceAlbum, ID: dj.ResourceID},
				State:       domain.RecordNone,
				ActiveJobID: dj.ID,
				ActivityAt:  created,
			})
		default:
			dj.Status = domain.JobCompleted
			done := created.Add(10 * time.Second)
			dj.FinishedAt = &done
			dj.CompletedItems = tracksPerAlbum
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
			Running:   activeJobs,
			Queued:    queuedCount,
			Completed: completedToday,
			Total:     totalJobs,
		},
	})
	s.SeedQueue(records)

	batches := make([][][]decodedJobEvent, activeJobs)
	for aj, jobID := range activeIDs {
		j := s.Job(jobID)
		started := *j.StartedAt
		nCompleted := tracksPerAlbum * 40 / 100
		nSkipped := tracksPerAlbum * 5 / 100
		nFailed := 1
		activeStart := nCompleted + nSkipped + nFailed
		activeWindow := min(max(batchSize, 12), tracksPerAlbum-activeStart)

		items := make([]domain.JobItem, tracksPerAlbum)
		for idx := range tracksPerAlbum {
			it := domain.JobItem{
				ID:          fmt.Sprintf("%s-tr-%02d", jobID, idx),
				JobID:       jobID,
				AdamID:      fmt.Sprintf("ost-adam-%d-%d", aj, idx),
				Kind:        "song",
				Index:       idx + 1,
				Title:       fmt.Sprintf("Disc %d - Track %02d", idx/(tracksPerAlbum/2)+1, idx%(tracksPerAlbum/2)+1),
				Artist:      j.ArtistName,
				Album:       j.Title,
				DurationMS:  205_000,
				ArtworkURL:  "https://is1-ssl.mzstatic.com/image/thumb/Music221/v4/aa/bb/cc/cover.jpg/600x600bb.jpg",
				Codec:       "alac",
				BitDepth:    24,
				SampleRate:  48000,
				CreatedAt:   started,
				UpdatedAt:   started.Add(time.Duration(idx+1) * 10 * time.Millisecond),
				MaxAttempts: 3,
				Attempt:     1,
			}
			switch {
			case idx < nCompleted:
				it.Status = domain.ItemCompleted
				it.FileSize = 38_000_000
				it.OutputPath = fmt.Sprintf("/music/ost/%s/%02d.m4a", jobID, idx+1)
				it.Progress = domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1, DownloadBytes: 38_000_000, Remuxed: true, Verified: true, Tagged: true, Saved: true}
			case idx < nCompleted+nSkipped:
				it.Status = domain.ItemSkipped
				it.OutputPath = fmt.Sprintf("/music/ost/%s/%02d.m4a", jobID, idx+1)
				it.Progress = domain.ItemProgress{Resolved: true}
			case idx < activeStart:
				it.Status = domain.ItemFailed
				it.Error = "transient network timeout"
				it.Progress = domain.ItemProgress{Resolved: true, Download: 0.35, DownloadBytes: 12_000_000}
			case idx < activeStart+activeWindow:
				if idx%4 == 0 {
					it.Status = domain.ItemDecrypting
					it.Progress = domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 0.4, DownloadBytes: 34_000_000}
				} else {
					it.Status = domain.ItemDownloading
					it.Progress = domain.ItemProgress{Resolved: true, Download: 0.25, DownloadBytes: 10_000_000}
				}
			default:
				it.Status = domain.ItemQueued
			}
			items[idx] = it
		}
		s.applyDetail(jobID, client.DownloadDetail{
			Job:         j.Job,
			Items:       items,
			EventCursor: 1,
		})

		const numPhases = 16
		jobBatches := make([][]decodedJobEvent, numPhases)
		toggleSlot := activeStart + activeWindow - 1
		for phase := range numPhases {
			batch := make([]decodedJobEvent, batchSize)
			for k := range batchSize {
				slot := activeStart + (k % max(1, activeWindow-1))
				it := items[slot]
				evType := domain.EventItemProgress
				if k == batchSize-1 && (phase == 7 || phase == 15) {
					slot = toggleSlot
					it = items[slot]
					if phase == 7 {
						it.Status = domain.ItemCompleted
						it.FileSize = 40_000_000
						it.OutputPath = fmt.Sprintf("/music/ost/%s/%02d.m4a", jobID, slot+1)
						it.Progress = domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1, DownloadBytes: 40_000_000, Remuxed: true, Verified: true, Tagged: true, Saved: true}
						it.UpdatedAt = clock.Add(time.Duration(phase+1) * time.Second)
						evType = domain.EventItemCompleted
					} else {
						it.Status = domain.ItemDownloading
						it.FileSize = 0
						it.OutputPath = ""
						it.Progress = domain.ItemProgress{Resolved: true, Download: 0.15, DownloadBytes: 6_000_000}
						it.UpdatedAt = clock.Add(time.Duration(phase+1) * time.Second)
					}
				} else {
					frac := 0.10 + float64((phase*7+k*3)%85)/100.0
					it.Status = domain.ItemDownloading
					it.Progress = domain.ItemProgress{
						Resolved:      true,
						Download:      frac,
						DownloadBytes: int64(frac * 38_000_000),
					}
					it.UpdatedAt = clock.Add(time.Duration(phase*batchSize+k) * time.Millisecond)
				}
				raw, err := json.Marshal(it)
				if err != nil {
					b.Fatal(err)
				}
				itCopy := it
				batch[k] = decodedJobEvent{
					ev: domain.Event{
						ID:        int64(phase*batchSize + k + 2),
						JobID:     jobID,
						ItemID:    itCopy.ID,
						Type:      evType,
						Payload:   raw,
						CreatedAt: itCopy.UpdatedAt,
					},
					item: &itCopy,
				}
			}
			jobBatches[phase] = batch
		}
		batches[aj] = jobBatches
	}

	s.OpenDetail(activeIDs[0])
	sum := s.Summary()
	if sum.Running != activeJobs || sum.Queued != queuedCount || sum.CompletedToday != completedToday {
		b.Fatalf("unexpected mass OST summary seed: %+v", sum)
	}
	if len(s.Finished()) != completedToday || len(s.Queued()) != queuedCount {
		b.Fatalf("unexpected Finished/Queued counts: fin=%d q=%d", len(s.Finished()), len(s.Queued()))
	}
	if rows, _ := s.QueueRows(TabAll); len(rows) != completedToday {
		b.Fatalf("unexpected QueueRows(TabAll) len=%d, want %d", len(rows), completedToday)
	}
	_ = s.TakeDirty()

	return &benchPlaylistEnv{
		store:     s,
		clock:     &clock,
		activeIDs: activeIDs,
		batches:   batches,
	}
}

func readMassOSTUIFrame(s *Store, now time.Time) {
	_ = s.Summary()
	_ = s.Now()
	_ = s.Finished()
	_ = s.Queued()
	_, _ = s.QueueRows(TabAll)
	if d := s.Detail(); d != nil {
		_ = d.Album()
		_ = d.Phase()
		_ = d.ShownSpeed(now)
		_ = d.RemainingAt(now)
	}
	_ = s.TakeDirty()
}

// BenchmarkMassOSTQueue3000Albums models 3,000 multi-disc OST albums (40 tracks
// each = 120,000 tracks total: 1,500 completed today, 1,496 queued, 4 running)
// receiving 33ms SSE progress batches while the Queue screen, detail view, and
// top-bar/tray read every derived Store projection each frame.
func BenchmarkMassOSTQueue3000Albums(b *testing.B) {
	env := seedMassOSTBenchmarkEnv(b, 1500, 1496, 4, 40, 16)
	seq := int64(10)
	step := 0

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		*env.clock = env.clock.Add(sseCoalesceInterval)
		aj := step % len(env.activeIDs)
		phase := (step / len(env.activeIDs)) % len(env.batches[aj])
		batch := env.batches[aj][phase]
		for i := range batch {
			seq++
			batch[i].ev.ID = seq
		}
		deliverBenchJobBatch(env.store, env.activeIDs[aj], batch)
		readMassOSTUIFrame(env.store, *env.clock)
		step++
	}
}

// BenchmarkStoreJobItemLookup compares linear scanning Store.JobItems(jobID)
// against indexed O(1) Store.JobItem(jobID, itemID) at N = 100, 1,000, and 2,000.
func BenchmarkStoreJobItemLookup(b *testing.B) {
	for _, n := range []int{100, 1000, 2000} {
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			s := New(func(fn func()) { fn() }, nil)
			s.SetClock(func() time.Time { return now })
			dj := domain.Job{
				ID:         "job-bench",
				Type:       "playlist",
				Status:     domain.JobRunning,
				TotalItems: n,
				CreatedAt:  now,
			}
			s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{dj}})
			items := make([]domain.JobItem, n)
			ids := make([]string, n)
			for i := range n {
				id := fmt.Sprintf("it-%04d", i)
				ids[i] = id
				items[i] = domain.JobItem{
					ID:     id,
					JobID:  dj.ID,
					Index:  i + 1,
					Title:  fmt.Sprintf("Track %04d", i+1),
					Status: domain.ItemQueued,
				}
			}
			s.applyDetail(dj.ID, client.DownloadDetail{
				Job:         dj,
				Items:       items,
				EventCursor: 1,
			})

			b.Run("LinearScan", func(b *testing.B) {
				b.ReportAllocs()
				i := 0
				for b.Loop() {
					want := ids[i%n]
					i++
					var found bool
					for _, it := range s.JobItems(dj.ID) {
						if it.ID == want {
							found = true
							break
						}
					}
					if !found {
						b.Fatalf("missing item %q", want)
					}
				}
			})

			b.Run("Indexed", func(b *testing.B) {
				b.ReportAllocs()
				i := 0
				for b.Loop() {
					want := ids[i%n]
					i++
					if _, _, ok := s.JobItem(dj.ID, want); !ok {
						b.Fatalf("missing item %q", want)
					}
				}
			})
		})
	}
}

func seedDeepQueueBenchmarkStore(b *testing.B, perStream int) (*Store, time.Time, Record, *Job) {
	b.Helper()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	s := New(func(fn func()) { fn() }, nil)
	s.SetClock(func() time.Time { return now })

	records := make([]Record, 0, perStream*3)
	downloads := make([]domain.Job, 0, perStream)
	for i := range perStream {
		base := now.Add(-time.Duration(i*4+1) * time.Second)
		albState := domain.RecordComplete
		if i%5 == 0 {
			albState = domain.RecordPartial
		}
		alb := Record{
			Ref:        domain.ResourceRef{Kind: domain.ResourceAlbum, ID: fmt.Sprintf("alb-%04d", i)},
			Name:       fmt.Sprintf("Album %04d", i),
			ActivityAt: base,
			Rollup:     domain.Rollup{State: albState, TracksDone: 10, TracksWanted: 10},
		}
		if i%7 == 0 {
			alb.TracksFailed = 1
		}
		records = append(records, alb)

		pl := Record{
			Ref:        domain.ResourceRef{Kind: domain.ResourcePlaylist, ID: fmt.Sprintf("pl-%04d", i)},
			Name:       fmt.Sprintf("Playlist %04d", i),
			ActivityAt: base.Add(-time.Second),
			Rollup:     domain.Rollup{State: domain.RecordComplete, TracksDone: 20, TracksWanted: 20},
		}
		records = append(records, pl)

		mv := Record{
			Ref:        domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: fmt.Sprintf("mv-%04d", i)},
			Name:       fmt.Sprintf("Music Video %04d", i),
			ActivityAt: base.Add(-2 * time.Second),
			Rollup:     domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
		}
		records = append(records, mv)

		stStatus := domain.JobCompleted
		if i == 0 {
			stStatus = domain.JobRunning
		} else if i%9 == 0 {
			stStatus = domain.JobFailed
		}
		downloads = append(downloads, domain.Job{
			ID:             fmt.Sprintf("st-%04d", i),
			Type:           "station",
			Title:          fmt.Sprintf("Station %04d", i),
			Status:         stStatus,
			TotalItems:     20,
			CompletedItems: 10,
			CreatedAt:      base.Add(-3 * time.Second),
			UpdatedAt:      base.Add(-3 * time.Second),
		})
	}
	s.ApplySnapshot(client.DownloadList{
		Downloads: downloads,
		StatusCounts: domain.JobStatusCounts{
			Running:   1,
			Completed: perStream - 1,
			Total:     perStream,
		},
	})
	s.SeedQueue(records)
	// Warm caches across all tabs.
	_, _ = s.QueueRows(TabAll)
	_, _ = s.QueueRows(TabDone)
	_, _ = s.QueueRows(TabFailed)
	_ = s.Queue.Find(records[0].Ref)

	targetRec := records[perStream/2*3] // mid-stream album record
	targetRun := s.Job("st-0000")
	return s, now, targetRec, targetRun
}

func BenchmarkQueueRecordFeedProgressOnly1200(b *testing.B) {
	s, _, rec, _ := seedDeepQueueBenchmarkStore(b, 300)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		rec.TracksDone = i % 10
		s.Queue.recordFeed(s, rec)
		_, _ = s.QueueRows(TabAll)
	}
}

func BenchmarkQueueRecordFeedActivityMove1200(b *testing.B) {
	s, now, rec, _ := seedDeepQueueBenchmarkStore(b, 300)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		rec.ActivityAt = now.Add(time.Duration(i+1) * time.Millisecond)
		s.Queue.recordFeed(s, rec)
	}
}

func BenchmarkQueueRunFeedProgressOnly1200(b *testing.B) {
	s, _, _, run := seedDeepQueueBenchmarkStore(b, 300)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		run.CompletedItems = i % 20
		s.Queue.runFeed(s, run, false)
		_, _ = s.QueueRows(TabAll)
	}
}

func BenchmarkQueueRunFeedInsert1200(b *testing.B) {
	s, now, _, _ := seedDeepQueueBenchmarkStore(b, 300)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		j := &Job{Job: domain.Job{
			ID:        fmt.Sprintf("st-new-%d", i),
			Type:      "station",
			Status:    domain.JobCompleted,
			UpdatedAt: now.Add(-time.Duration(i%1000) * time.Second),
		}}
		s.Queue.runFeed(s, j, false)
		s.Queue.runFeed(s, j, true)
	}
}

func BenchmarkQueueRowsMerge1200(b *testing.B) {
	s, _, _, _ := seedDeepQueueBenchmarkStore(b, 300)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		s.queueRowsCache[TabAll].valid = false
		rows, _ := s.QueueRows(TabAll)
		if len(rows) < 1000 {
			b.Fatalf("rows = %d, want >= 1000", len(rows))
		}
	}
}
