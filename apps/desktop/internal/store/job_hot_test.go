package store

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"
	"unsafe"

	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/progress"
)

func assertPointerFreeType(t *testing.T, typ reflect.Type, path string) {
	t.Helper()
	switch typ.Kind() {
	case reflect.Ptr, reflect.UnsafePointer, reflect.String, reflect.Slice,
		reflect.Map, reflect.Interface, reflect.Chan, reflect.Func:
		t.Errorf("%s has GC-scanned pointer kind %s (%s)", path, typ.Kind(), typ)
	case reflect.Array:
		assertPointerFreeType(t, typ.Elem(), path+"[]")
	case reflect.Struct:
		for i := range typ.NumField() {
			f := typ.Field(i)
			assertPointerFreeType(t, f.Type, path+"."+f.Name)
		}
	}
}

func TestItemHotPointerFreeLayout(t *testing.T) {
	t.Parallel()
	assertPointerFreeType(t, reflect.TypeFor[itemHot](), "itemHot")
	assertPointerFreeType(t, reflect.TypeFor[hotFinishKey](), "hotFinishKey")

	hotSize := unsafe.Sizeof(itemHot{})
	coldSize := unsafe.Sizeof(domain.JobItem{})
	keySize := unsafe.Sizeof(hotFinishKey{})
	t.Logf("sizeof(domain.JobItem)=%d B, sizeof(itemHot)=%d B (%.2fx smaller), sizeof(hotFinishKey)=%d B",
		coldSize, hotSize, float64(coldSize)/float64(hotSize), keySize)

	if hotSize > 64 {
		t.Errorf("itemHot size = %d B, want <= 64 B (single cache line)", hotSize)
	}
	if hotSize >= coldSize/4 {
		t.Errorf("itemHot (%d B) is not at least 4x smaller than domain.JobItem (%d B)", hotSize, coldSize)
	}
}

// assertJobMatchesReference verifies every externally observable field and
// getter on j against pure reference calculations over j.Job and j.Items.
func assertJobMatchesReference(t *testing.T, label string, j *Job, refRate *progress.Rate, now time.Time) {
	t.Helper()
	const eps = 1e-12

	// Reference counters when full item list is present.
	if len(j.Items) > 0 && len(j.Items) >= j.TotalItems {
		var wantComp, wantSkip, wantFail, wantCancel int
		for _, it := range j.Items {
			switch it.Status {
			case domain.ItemCompleted:
				wantComp++
			case domain.ItemSkipped, domain.ItemUnavailable:
				wantSkip++
			case domain.ItemFailed:
				wantFail++
			case domain.ItemCancelled:
				wantCancel++
			}
		}
		if j.CompletedItems != wantComp || j.SkippedItems != wantSkip ||
			j.FailedItems != wantFail || j.CancelledItems != wantCancel {
			t.Fatalf("%s: counters = (%d,%d,%d,%d), want (%d,%d,%d,%d)",
				label, j.CompletedItems, j.SkippedItems, j.FailedItems, j.CancelledItems,
				wantComp, wantSkip, wantFail, wantCancel)
		}
	}

	// Reference AlbumProgress.
	gotAlbum := j.Album()
	wantAlbum := progress.AlbumProgress(j.Status, j.Items)
	if gotAlbum.Total != wantAlbum.Total ||
		gotAlbum.Lit != wantAlbum.Lit ||
		gotAlbum.OnDisk != wantAlbum.OnDisk ||
		gotAlbum.Failed != wantAlbum.Failed ||
		gotAlbum.Percent != wantAlbum.Percent ||
		gotAlbum.Ticks != wantAlbum.Ticks ||
		math.Abs(gotAlbum.Done-wantAlbum.Done) > eps ||
		math.Abs(gotAlbum.Live-wantAlbum.Live) > eps {
		t.Fatalf("%s: Album = %+v, want %+v", label, gotAlbum, wantAlbum)
	}
	if len(gotAlbum.Runs) != len(wantAlbum.Runs) {
		t.Fatalf("%s: Album.Runs len = %d (%+v), want %d (%+v)",
			label, len(gotAlbum.Runs), gotAlbum.Runs, len(wantAlbum.Runs), wantAlbum.Runs)
	}
	for i := range wantAlbum.Runs {
		if gotAlbum.Runs[i].Status != wantAlbum.Runs[i].Status ||
			math.Abs(gotAlbum.Runs[i].Share-wantAlbum.Runs[i].Share) > eps {
			t.Fatalf("%s: Album.Runs[%d] = %+v, want %+v", label, i, gotAlbum.Runs[i], wantAlbum.Runs[i])
		}
	}

	// Reference Stages.
	wantStages := progress.JobStages(j.Job, j.Items)
	for st := range wantStages {
		if math.Abs(j.Stages[st]-wantStages[st]) > eps {
			t.Fatalf("%s: Stages[%d] = %.15f, want %.15f", label, st, j.Stages[st], wantStages[st])
		}
	}

	// Reference Overall / Progress / Percent / Done.
	var wantOverall float64
	if j.hasAllItems() {
		wantOverall = progress.Overall(j.Status, j.Items)
	} else if j.Status == domain.JobCompleted {
		wantOverall = 1
	} else if j.TotalItems > 0 {
		if j.Job.Progress != nil {
			wantOverall = min(1, max(0, *j.Job.Progress))
		} else {
			wantOverall = min(1, float64(j.CompletedItems+j.SkippedItems)/float64(j.TotalItems))
		}
		if len(j.Items) > 0 {
			sum := 0.0
			for _, it := range j.Items {
				sum += progress.ItemFraction(it)
			}
			wantOverall = max(wantOverall, min(1, sum/float64(j.TotalItems)))
		}
		if j.Status == domain.JobRunning {
			wantOverall = min(wantOverall, 0.99)
		}
	}
	if math.Abs(j.Progress-wantOverall) > eps {
		t.Fatalf("%s: j.Progress = %.15f, want %.15f", label, j.Progress, wantOverall)
	}
	if got := j.Overall(); math.Abs(got-wantOverall) > eps {
		t.Fatalf("%s: Overall() = %.15f, want %.15f", label, got, wantOverall)
	}
	wantPercent := int(math.Round(wantOverall * 100))
	if j.hasAllItems() {
		wantPercent = wantAlbum.Percent
	}
	if got := j.Percent(); got != wantPercent {
		t.Fatalf("%s: Percent() = %d, want %d", label, got, wantPercent)
	}
	wantDone := j.CompletedItems + j.SkippedItems
	if j.hasAllItems() {
		wantDone = wantAlbum.OnDisk
	}
	if got := j.Done(); got != wantDone {
		t.Fatalf("%s: Done() = %d, want %d", label, got, wantDone)
	}

	// Reference Bytes / Transferred / AvgSpeed / ActiveCounts / Phase.
	var wantBytes int64
	var wantDown, wantDec int
	for _, it := range j.Items {
		switch it.Status {
		case domain.ItemCompleted:
			wantBytes += it.FileSize
		case domain.ItemDownloading:
			wantDown++
		case domain.ItemDecrypting:
			wantDec++
		}
	}
	if got := j.Bytes(); got != wantBytes {
		t.Fatalf("%s: Bytes() = %d, want %d", label, got, wantBytes)
	}
	wantTransferred := progress.Transferred(j.Items)
	if got := j.Transferred(); got != wantTransferred {
		t.Fatalf("%s: Transferred() = %d, want %d", label, got, wantTransferred)
	}
	wantSpeed := progress.AvgSpeed(j.Job, j.Items, now)
	if got := j.AvgSpeed(now); math.Abs(got-wantSpeed) > eps {
		t.Fatalf("%s: AvgSpeed = %.15f, want %.15f", label, got, wantSpeed)
	}
	gotDown, gotDec := j.ActiveCounts()
	if gotDown != wantDown || gotDec != wantDec {
		t.Fatalf("%s: ActiveCounts = (%d,%d), want (%d,%d)", label, gotDown, gotDec, wantDown, wantDec)
	}
	if got, want := j.Phase(), j.computePhase(); got != want {
		t.Fatalf("%s: Phase = %v, want %v", label, got, want)
	}

	// Reference JobWork + Rate Remaining/RemainingAt.
	if j.hotOK() {
		gotWork := j.workFromHot()
		wantWork := progress.JobWork(j.Job, j.Items)
		if gotWork.Active != wantWork.Active ||
			gotWork.Completed != wantWork.Completed ||
			gotWork.Backlog != wantWork.Backlog ||
			gotWork.Summary != wantWork.Summary ||
			math.Abs(gotWork.DownloadDone-wantWork.DownloadDone) > eps ||
			math.Abs(gotWork.SingleProgress-wantWork.SingleProgress) > eps {
			t.Fatalf("%s: JobWork = %+v, want %+v", label, gotWork, wantWork)
		}
	}
	if refRate != nil {
		if j.Status == domain.JobRunning {
			wantRem := refRate.RemainingAt(now)
			if diff := j.Remaining - wantRem; diff < -time.Millisecond || diff > time.Millisecond {
				t.Fatalf("%s: Remaining = %v, want %v", label, j.Remaining, wantRem)
			}
			future := now.Add(5 * time.Second)
			if diff := j.RemainingAt(future) - refRate.RemainingAt(future); diff < -time.Millisecond || diff > time.Millisecond {
				t.Fatalf("%s: RemainingAt(+5s) = %v, want %v", label, j.RemainingAt(future), refRate.RemainingAt(future))
			}
		} else {
			if j.Remaining != 0 || j.RemainingAt(now) != 0 {
				t.Fatalf("%s: non-running Remaining = %v/%v, want 0", label, j.Remaining, j.RemainingAt(now))
			}
		}
	}
}

func randomItemState(rng *rand.Rand, id string, index int, baseTime time.Time) domain.JobItem {
	allStatuses := []domain.ItemStatus{
		"", // exercise unknown/empty status path too
		domain.ItemQueued,
		domain.ItemResolving,
		domain.ItemWaitingDownload,
		domain.ItemDownloading,
		domain.ItemWaitingDecrypt,
		domain.ItemDecrypting,
		domain.ItemRemuxing,
		domain.ItemTagging,
		domain.ItemSaving,
		domain.ItemCompleted,
		domain.ItemFailed,
		domain.ItemSkipped,
		domain.ItemUnavailable,
		domain.ItemCancelled,
	}
	st := allStatuses[rng.IntN(len(allStatuses))]
	var p domain.ItemProgress
	p.Resolved = rng.IntN(3) != 0
	switch rng.IntN(5) {
	case 0:
		p.Download = 0
	case 1:
		p.Download = 1
	case 2:
		p.Download = -0.1 // test clamping
	case 3:
		p.Download = 1.2 // test clamping
	default:
		p.Download = rng.Float64()
	}
	switch rng.IntN(4) {
	case 0:
		p.Decrypt = 0
	case 1:
		p.Decrypt = 1
	default:
		p.Decrypt = rng.Float64()
	}
	p.DownloadBytes = rng.Int64N(60 << 20)
	p.Remuxed = rng.IntN(4) == 0
	p.Verified = rng.IntN(4) == 0
	p.Tagged = rng.IntN(4) == 0
	p.Saved = rng.IntN(12) == 0

	var updated time.Time
	switch rng.IntN(5) {
	case 0:
		updated = time.Time{} // unknown finish time (must sort last)
	case 1:
		updated = baseTime // intentionally tied timestamp across items
	default:
		updated = baseTime.Add(time.Duration(rng.IntN(10)) * time.Second)
	}
	return domain.JobItem{
		ID:        id,
		Index:     index,
		Status:    st,
		Progress:  p,
		FileSize:  rng.Int64N(80 << 20),
		UpdatedAt: updated,
	}
}

func TestHotIncrementalParityProperty(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		totalItems   int
		initialItems int
		steps        int
		batchMax     int
		seed         uint64
	}{
		{name: "SingleTrack", totalItems: 1, initialItems: 1, steps: 80, batchMax: 1, seed: 101},
		{name: "SmallAlbumPartialToFull", totalItems: 12, initialItems: 4, steps: 120, batchMax: 3, seed: 202},
		{name: "Playlist500Mixed", totalItems: 500, initialItems: 300, steps: 250, batchMax: 8, seed: 303},
		{name: "Playlist2000Batches", totalItems: 2000, initialItems: 2000, steps: 200, batchMax: 16, seed: 404},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(tc.seed, tc.seed^0x9e3779b97f4a7c15))
			base := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
			started := base.Add(-15 * time.Second)
			clock := base

			s, _ := newTestStore(t)
			s.SetClock(func() time.Time { return clock })

			initProg := 0.12
			dj := domain.Job{
				ID:             "job-prop",
				Type:           "playlist",
				Status:         domain.JobRunning,
				TotalItems:     tc.totalItems,
				CompletedItems: 1,
				Progress:       &initProg,
				StartedAt:      &started,
				CreatedAt:      started,
			}
			s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{dj}})
			var refRate progress.Rate
			refRate.AddWork(clock, progress.JobWork(dj, nil))

			// Seed initial items with deliberate duplicate Indices & tied UpdatedAt.
			items := make([]domain.JobItem, tc.initialItems)
			for i := range items {
				idx := i + 1
				if i > 0 && rng.IntN(10) == 0 {
					idx = i // duplicate index
				}
				items[i] = randomItemState(rng, fmt.Sprintf("it-%04d", i), idx, base)
			}
			s.applyDetail(dj.ID, client.DownloadDetail{
				Job:         dj,
				Items:       items,
				EventCursor: 1,
			})

			j := s.Job(dj.ID)
			refItems := append([]domain.JobItem(nil), j.Items...)
			refRate.AddWork(clock, progress.JobWork(j.Job, refItems))
			assertJobMatchesReference(t, "after applyDetail", j, &refRate, clock)

			applyRefItem := func(it domain.JobItem) {
				for i := range refItems {
					if refItems[i].ID == it.ID {
						refItems[i] = it
						return
					}
				}
				refItems = append(refItems, it)
			}

			seq := int64(1)
			nextItemID := tc.initialItems
			for step := range tc.steps {
				clock = clock.Add(time.Duration(100+rng.IntN(1500)) * time.Millisecond)

				// Occasionally test job-level status transitions (running/completed/failed/cancelled).
				if step == tc.steps-15 {
					fin := clock
					jobCopy := j.Job
					jobCopy.Status = domain.JobCompleted
					jobCopy.FinishedAt = &fin
					seq++
					s.applyDecodedEvent(dj.ID, decodedJobEvent{
						ev:  domain.Event{ID: seq, Type: domain.EventJobFinished, Payload: json.RawMessage(`{}`)},
						job: &jobCopy,
					})
					refRate = progress.Rate{}
					assertJobMatchesReference(t, fmt.Sprintf("step %d job completed", step), j, &refRate, clock)
					continue
				}
				if step == tc.steps-10 {
					// Retry back to running.
					jobCopy := j.Job
					jobCopy.Status = domain.JobRunning
					jobCopy.FinishedAt = nil
					seq++
					s.applyDecodedEvent(dj.ID, decodedJobEvent{
						ev:  domain.Event{ID: seq, Type: domain.EventJobStarted, Payload: json.RawMessage(`{}`)},
						job: &jobCopy,
					})
					refRate.AddWork(clock, progress.JobWork(jobCopy, refItems))
					assertJobMatchesReference(t, fmt.Sprintf("step %d job restarted", step), j, &refRate, clock)
					continue
				}

				bSize := 1 + rng.IntN(tc.batchMax)
				batch := make([]decodedJobEvent, 0, bSize)
				for range bSize {
					var it domain.JobItem
					if nextItemID < tc.totalItems && rng.IntN(4) == 0 {
						// Insert a brand-new item, half the time out-of-order.
						idx := nextItemID + 1
						if rng.IntN(2) == 0 {
							idx = 1 + rng.IntN(max(1, nextItemID))
						}
						it = randomItemState(rng, fmt.Sprintf("it-%04d", nextItemID), idx, base)
						nextItemID++
					} else {
						existing := refItems[rng.IntN(len(refItems))]
						idx := existing.Index
						if rng.IntN(20) == 0 {
							idx = 1 + rng.IntN(max(1, tc.totalItems))
						}
						it = randomItemState(rng, existing.ID, idx, base)
					}
					applyRefItem(it)
					if j.Status == domain.JobRunning {
						refRate.AddWork(clock, progress.JobWork(j.Job, refItems))
					}
					seq++
					itCopy := it
					batch = append(batch, decodedJobEvent{
						ev: domain.Event{
							ID:        seq,
							ItemID:    itCopy.ID,
							Type:      domain.EventItemProgress,
							Payload:   json.RawMessage(`{}`),
							CreatedAt: clock,
						},
						item: &itCopy,
					})
				}
				if len(batch) == 1 {
					s.applyDecodedEvent(dj.ID, batch[0])
				} else {
					s.applyDecodedEvents(dj.ID, batch)
				}
				assertJobMatchesReference(t, fmt.Sprintf("step %d (batch=%d)", step, len(batch)), j, &refRate, clock)
			}
		})
	}
}

func TestHotIncrementalFloatDriftRecalibration(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	started := base.Add(-10 * time.Second)
	clock := base

	s, _ := newTestStore(t)
	s.SetClock(func() time.Time { return clock })

	const n = 1000
	dj := domain.Job{ID: "drift", Status: domain.JobRunning, TotalItems: n, StartedAt: &started}
	items := make([]domain.JobItem, n)
	for i := range items {
		items[i] = domain.JobItem{
			ID:       fmt.Sprintf("it-%d", i),
			Index:    i + 1,
			Status:   domain.ItemDownloading,
			Progress: domain.ItemProgress{Resolved: true, Download: 0.1, DownloadBytes: 1 << 20},
		}
	}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{dj}})
	s.applyDetail(dj.ID, client.DownloadDetail{Job: dj, Items: items, EventCursor: 1})

	rng := rand.New(rand.NewPCG(777, 888))
	j := s.Job(dj.ID)
	seq := int64(1)
	// Exceed recalibrateEvery multiple times with chaotic fractional deltas.
	const totalUpdates = recalibrateEvery*4 + 137
	for k := range totalUpdates {
		clock = clock.Add(10 * time.Millisecond)
		slot := rng.IntN(n)
		it := j.Items[slot]
		it.Progress.Download = rng.Float64()
		it.Progress.Decrypt = rng.Float64()
		it.Progress.DownloadBytes = int64(it.Progress.Download * 50_000_000)
		if k%17 == 0 {
			it.Status = domain.ItemDecrypting
			it.Progress.Download = 1
		} else {
			it.Status = domain.ItemDownloading
		}
		seq++
		itCopy := it
		s.applyDecodedEvent(dj.ID, decodedJobEvent{
			ev:   domain.Event{ID: seq, ItemID: itCopy.ID, Type: domain.EventItemProgress, Payload: json.RawMessage(`{}`)},
			item: &itCopy,
		})
	}
	assertJobMatchesReference(t, "after 4x recalibrateEvery updates", j, nil, clock)
}

func TestHotWhiteBoxMutationCompatibility(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	started := now.Add(-10 * time.Second)

	// Case 1: bare &Job{Items: ...} never touched by Store.
	bare := &Job{
		Job: domain.Job{ID: "bare", Status: domain.JobRunning, TotalItems: 2, StartedAt: &started},
		Items: []domain.JobItem{
			{ID: "a", Index: 1, Status: domain.ItemCompleted, FileSize: 20 << 20},
			{ID: "b", Index: 2, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.5, DownloadBytes: 10 << 20}},
		},
	}
	if bare.Bytes() != 20<<20 || bare.Transferred() != 30<<20 || bare.Done() != 1 {
		t.Fatalf("bare job aggregates wrong: bytes=%d transferred=%d done=%d", bare.Bytes(), bare.Transferred(), bare.Done())
	}
	bare.Items[1].Status = domain.ItemCompleted
	bare.Items[1].FileSize = 25 << 20
	if bare.Bytes() != 45<<20 || bare.Transferred() != 45<<20 || bare.Done() != 2 || bare.Album().OnDisk != 2 {
		t.Fatalf("bare job after in-place mutation wrong: bytes=%d transferred=%d done=%d", bare.Bytes(), bare.Transferred(), bare.Done())
	}

	// Case 2: Store job with direct j.Items slice replacement (both different
	// length and same length with a new backing array), followed by ApplyEvent.
	s, _ := newTestStore(t)
	s.SetClock(func() time.Time { return now })
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{
		{ID: "wb", Status: domain.JobRunning, TotalItems: 2, StartedAt: &started},
	}})
	j := s.Job("wb")
	j.Items = []domain.JobItem{
		{ID: "a", Index: 1, Status: domain.ItemCompleted, FileSize: 10 << 20},
		{ID: "b", Index: 2, Status: domain.ItemQueued},
	}
	if j.Bytes() != 10<<20 || j.Done() != 1 {
		t.Fatalf("after j.Items replacement (diff len): bytes=%d done=%d", j.Bytes(), j.Done())
	}
	// ApplyEvent must detect unsynced hot table, rebuild from j.Items, then apply event.
	itB := domain.JobItem{ID: "b", Index: 2, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.5, DownloadBytes: 5 << 20}}
	s.ApplyEvent("wb", domain.Event{ID: 10, ItemID: "b", Type: domain.EventItemProgress, Payload: mustJSON(itB)})
	if j.Bytes() != 10<<20 || j.Transferred() != 15<<20 || j.Done() != 1 {
		t.Fatalf("after ApplyEvent on test-replaced j.Items: bytes=%d transferred=%d done=%d", j.Bytes(), j.Transferred(), j.Done())
	}
	if dl, dec := j.ActiveCounts(); dl != 1 || dec != 0 {
		t.Fatalf("ActiveCounts = (%d,%d), want (1,0)", dl, dec)
	}

	// Replace j.Items with a NEW slice of the EXACT SAME length (2).
	j.Items = []domain.JobItem{
		{ID: "a", Index: 1, Status: domain.ItemCompleted, FileSize: 30 << 20},
		{ID: "b", Index: 2, Status: domain.ItemCompleted, FileSize: 40 << 20},
	}
	if j.Bytes() != 70<<20 || j.Done() != 2 || j.Album().OnDisk != 2 {
		t.Fatalf("same-length slice replacement saw stale hot cache: bytes=%d done=%d onDisk=%d", j.Bytes(), j.Done(), j.Album().OnDisk)
	}

	// Case 3: applyDetail followed by in-place element mutation + InvalidateJobs().
	s.applyDetail("wb", client.DownloadDetail{
		Job: j.Job,
		Items: []domain.JobItem{
			{ID: "a", Index: 1, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.2, DownloadBytes: 2 << 20}},
			{ID: "b", Index: 2, Status: domain.ItemQueued},
		},
		EventCursor: 20,
	})
	if j.Transferred() != 2<<20 {
		t.Fatalf("transferred after applyDetail = %d, want %d", j.Transferred(), 2<<20)
	}
	j.Items[0].Status = domain.ItemCompleted
	j.Items[0].FileSize = 55 << 20
	s.InvalidateJobs()
	if j.Bytes() != 55<<20 || j.Transferred() != 55<<20 || j.Album().OnDisk != 1 {
		t.Fatalf("InvalidateJobs did not clear hot cache: bytes=%d transferred=%d onDisk=%d", j.Bytes(), j.Transferred(), j.Album().OnDisk)
	}
}

func TestApplyDecodedEventsBatchSemantics(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	started := now.Add(-20 * time.Second)
	s, rec := newTestStore(t)
	s.SetClock(func() time.Time { return now })

	dj := domain.Job{ID: "bat", Status: domain.JobRunning, TotalItems: 2, StartedAt: &started}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{dj}})
	s.applyDetail("bat", client.DownloadDetail{
		Job: dj,
		Items: []domain.JobItem{
			{ID: "i1", Index: 1, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.2}},
			{ID: "i2", Index: 2, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.2}},
		},
		EventCursor: 10,
	})
	_ = s.TakeDirty()

	// 1. Pure progress batch: must NOT leak DirtyJobStatus, must mark both items dirty.
	it1 := domain.JobItem{ID: "i1", Index: 1, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.5, DownloadBytes: 5 << 20}}
	it2 := domain.JobItem{ID: "i2", Index: 2, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.6, DownloadBytes: 6 << 20}}
	stale := domain.JobItem{ID: "i1", Index: 1, Status: domain.ItemQueued}
	s.applyDecodedEvents("bat", []decodedJobEvent{
		{ev: domain.Event{ID: 5, ItemID: "i1", Type: domain.EventItemProgress, Payload: mustJSON(stale)}, item: &stale},
		{ev: domain.Event{ID: 11, ItemID: "i1", Type: domain.EventItemProgress, Payload: mustJSON(it1)}, item: &it1},
		{ev: domain.Event{ID: 12, ItemID: "i2", Type: domain.EventItemProgress, Payload: mustJSON(it2)}, item: &it2},
	})
	delta := s.TakeDirty()
	if delta.Domains&(DirtyJobs|DirtySummary) != (DirtyJobs | DirtySummary) {
		t.Fatalf("pure batch missing DirtyJobs|DirtySummary: %#x", uint32(delta.Domains))
	}
	if delta.Domains&DirtyJobStatus != 0 {
		t.Fatalf("pure progress batch leaked DirtyJobStatus: %#x", uint32(delta.Domains))
	}
	if _, ok := delta.Items[ItemKey{JobID: "bat", ItemID: "i1"}]; !ok {
		t.Error("missing i1 in delta.Items")
	}
	if _, ok := delta.Items[ItemKey{JobID: "bat", ItemID: "i2"}]; !ok {
		t.Error("missing i2 in delta.Items")
	}
	j := s.Job("bat")
	if j.Transferred() != 11<<20 {
		t.Fatalf("transferred = %d, want %d", j.Transferred(), 11<<20)
	}

	// 2. Mixed batch ending with item completions + EventJobFinished: notifier must fire once
	// with finalized CompletedItems and Activity lines recorded in order.
	done1 := domain.JobItem{ID: "i1", Index: 1, Status: domain.ItemCompleted, FileSize: 10 << 20, UpdatedAt: now}
	done2 := domain.JobItem{ID: "i2", Index: 2, Status: domain.ItemCompleted, FileSize: 12 << 20, UpdatedAt: now.Add(time.Second)}
	finJob := dj
	finJob.Status = domain.JobCompleted
	finAt := now.Add(2 * time.Second)
	finJob.FinishedAt = &finAt
	s.applyDecodedEvents("bat", []decodedJobEvent{
		{ev: domain.Event{ID: 13, ItemID: "i1", Type: domain.EventItemCompleted, CreatedAt: now, Payload: mustJSON(done1)}, item: &done1},
		{ev: domain.Event{ID: 14, ItemID: "i2", Type: domain.EventItemCompleted, CreatedAt: now.Add(time.Second), Payload: mustJSON(done2)}, item: &done2},
		{ev: domain.Event{ID: 15, Type: domain.EventJobFinished, CreatedAt: finAt, Payload: mustJSON(finJob)}, job: &finJob},
	})
	delta2 := s.TakeDirty()
	if delta2.Domains&(DirtyJobStatus|DirtyActivity) != (DirtyJobStatus | DirtyActivity) {
		t.Fatalf("finish batch missing DirtyJobStatus|DirtyActivity: %#x", uint32(delta2.Domains))
	}
	if len(rec.finished) != 1 || rec.finished[0] != "bat:completed" {
		t.Fatalf("notifier recorded %v, want [bat:completed]", rec.finished)
	}
	if j.CompletedItems != 2 || j.Bytes() != 22<<20 || j.Percent() != 100 || len(j.Activity) != 3 {
		t.Fatalf("final job state wrong: completed=%d bytes=%d pct=%d act=%d", j.CompletedItems, j.Bytes(), j.Percent(), len(j.Activity))
	}
	assertJobMatchesReference(t, "after finish batch", j, nil, finAt)
}

func TestHotHalfIntegerPercentRoundingParity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	items := []domain.JobItem{
		{ID: "i1", Index: 1, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.05}},
		{ID: "i2", Index: 2, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.10}},
		{ID: "i3", Index: 3, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.50}},
	}
	for _, total := range []int{3, 6} {
		s, _ := newTestStore(t)
		s.SetClock(func() time.Time { return now })
		dj := domain.Job{ID: "half", Status: domain.JobRunning, TotalItems: total}
		s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{dj}})
		s.applyDetail("half", client.DownloadDetail{Job: dj, Items: items, EventCursor: 1})
		assertJobMatchesReference(t, fmt.Sprintf("total=%d", total), s.Job("half"), nil, now)
	}
}

func TestHotBatchPreservesIntermediateETACompletionsAndRollbacks(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	started := base.Add(-10 * time.Second)

	newSeeded := func() (*Store, *time.Time) {
		clock := base
		s, _ := newTestStore(t)
		s.SetClock(func() time.Time { return clock })
		dj := domain.Job{ID: "eta", Status: domain.JobRunning, TotalItems: 3, StartedAt: &started}
		s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{dj}})
		s.applyDetail("eta", client.DownloadDetail{
			Job: dj,
			Items: []domain.JobItem{
				{ID: "a", Index: 1, Status: domain.ItemDecrypting, Progress: domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 0.5}},
				{ID: "b", Index: 2, Status: domain.ItemDecrypting, Progress: domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 0.5}},
				{ID: "c", Index: 3, Status: domain.ItemDecrypting, Progress: domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 0.2}},
			},
			EventCursor: 1,
		})
		return s, &clock
	}

	sBatch, clockBatch := newSeeded()
	sSeq, clockSeq := newSeeded()

	doneProg := domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1, Remuxed: true, Verified: true, Tagged: true, Saved: true}
	doneA := domain.JobItem{ID: "a", Index: 1, Status: domain.ItemCompleted, Progress: doneProg, UpdatedAt: base}
	doneB := domain.JobItem{ID: "b", Index: 2, Status: domain.ItemCompleted, Progress: doneProg, UpdatedAt: base}
	batch := []decodedJobEvent{
		{ev: domain.Event{ID: 2, ItemID: "a", Type: domain.EventItemCompleted, Payload: mustJSON(doneA), CreatedAt: base}, item: &doneA},
		{ev: domain.Event{ID: 3, ItemID: "b", Type: domain.EventItemCompleted, Payload: mustJSON(doneB), CreatedAt: base}, item: &doneB},
	}
	sBatch.applyDecodedEvents("eta", batch)
	for _, de := range batch {
		sSeq.applyDecodedEvent("eta", de)
	}

	*clockBatch = base.Add(4 * time.Second)
	*clockSeq = base.Add(4 * time.Second)
	progC := domain.JobItem{ID: "c", Index: 3, Status: domain.ItemDecrypting, Progress: domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 0.6}, UpdatedAt: *clockBatch}
	evC := decodedJobEvent{ev: domain.Event{ID: 4, ItemID: "c", Type: domain.EventItemProgress, Payload: mustJSON(progC), CreatedAt: *clockBatch}, item: &progC}
	sBatch.applyDecodedEvent("eta", evC)
	sSeq.applyDecodedEvent("eta", evC)

	gotRem := sBatch.Job("eta").RemainingAt(*clockBatch)
	wantRem := sSeq.Job("eta").RemainingAt(*clockSeq)
	if gotRem <= 0 || gotRem != wantRem {
		t.Fatalf("batched completions RemainingAt(+4s) = %v, want %v (> 0)", gotRem, wantRem)
	}
}

func TestHotInPlaceIndexChangePreservesAppendSortOrder(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	s, _ := newTestStore(t)
	s.SetClock(func() time.Time { return now })
	dj := domain.Job{ID: "idx", Status: domain.JobRunning, TotalItems: 3}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{dj}})
	s.applyDetail("idx", client.DownloadDetail{
		Job: dj,
		Items: []domain.JobItem{
			{ID: "A", Index: 1, Status: domain.ItemQueued},
			{ID: "B", Index: 2, Status: domain.ItemQueued},
		},
		EventCursor: 1,
	})
	upA := domain.JobItem{ID: "A", Index: 3, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.2}}
	addC := domain.JobItem{ID: "C", Index: 4, Status: domain.ItemQueued}
	s.applyDecodedEvents("idx", []decodedJobEvent{
		{ev: domain.Event{ID: 2, ItemID: "A", Type: domain.EventItemProgress, Payload: mustJSON(upA)}, item: &upA},
		{ev: domain.Event{ID: 3, ItemID: "C", Type: domain.EventItemProgress, Payload: mustJSON(addC)}, item: &addC},
	})
	j := s.Job("idx")
	if len(j.Items) != 3 || j.Items[0].ID != "B" || j.Items[1].ID != "A" || j.Items[2].ID != "C" {
		t.Fatalf("items order = [%s:%d, %s:%d, %s:%d], want [B:2, A:3, C:4]",
			j.Items[0].ID, j.Items[0].Index, j.Items[1].ID, j.Items[1].Index, j.Items[2].ID, j.Items[2].Index)
	}
	assertJobMatchesReference(t, "after index move + append", j, nil, now)
}

func TestProgressVersionIsolatesStructuralCachesAndUpdatesSummary(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	started := now.Add(-10 * time.Second)
	finished := now.Add(-5 * time.Minute)
	ord := int64(100)

	s, _ := newTestStore(t)
	s.SetClock(func() time.Time { return now })
	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "run1", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "alb-run", Status: domain.JobRunning, TotalItems: 2, StartedAt: &started, CreatedAt: started},
			{ID: "q1", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "alb-q", Status: domain.JobQueued, TotalItems: 10, QueueOrder: &ord, CreatedAt: finished},
			{ID: "done1", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "alb-done", Status: domain.JobCompleted, TotalItems: 8, CompletedItems: 8, FinishedAt: &finished, CreatedAt: finished},
		},
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 1, Completed: 1, Total: 3},
	})
	s.SeedQueue([]Record{
		{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-run"}, State: domain.RecordPartial, ActiveJobID: "run1", ActivityAt: started},
		{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-q"}, State: domain.RecordNone, ActiveJobID: "q1", ActivityAt: finished},
		{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-done"}, State: domain.RecordComplete, ActivityAt: finished},
	})
	s.applyDetail("run1", client.DownloadDetail{
		Job: s.Job("run1").Job,
		Items: []domain.JobItem{
			{ID: "t1", Index: 1, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.2}},
			{ID: "t2", Index: 2, Status: domain.ItemQueued},
		},
		EventCursor: 1,
	})

	// Warm all structural and summary caches.
	fin1 := s.Finished()
	q1 := s.Queued()
	rows1, _ := s.QueueRows(TabAll)
	now1 := s.Now()
	sum1 := s.Summary()
	jobsVerBefore := s.jobsVer
	progressVerBefore := s.progressVer

	// 1. Running-job item progress advances progressVer ONLY; structural caches stay untouched.
	it1 := domain.JobItem{ID: "t1", Index: 1, Status: domain.ItemCompleted, FileSize: 30 << 20, UpdatedAt: now, Progress: domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1, Remuxed: true, Verified: true, Tagged: true, Saved: true}}
	s.applyDecodedEvents("run1", []decodedJobEvent{
		{ev: domain.Event{ID: 2, ItemID: "t1", Type: domain.EventItemCompleted, Payload: mustJSON(it1), CreatedAt: now}, item: &it1},
	})
	if s.jobsVer != jobsVerBefore {
		t.Fatalf("running item event bumped jobsVer from %d to %d", jobsVerBefore, s.jobsVer)
	}
	if s.progressVer != progressVerBefore+1 {
		t.Fatalf("progressVer = %d, want %d", s.progressVer, progressVerBefore+1)
	}
	fin2 := s.Finished()
	q2 := s.Queued()
	rows2, _ := s.QueueRows(TabAll)
	now2 := s.Now()
	if &fin1[0] != &fin2[0] || &q1[0] != &q2[0] || &rows1[0] != &rows2[0] || now1 != now2 {
		t.Fatalf("structural caches rebuilt unexpectedly on running item progress")
	}
	sum2 := s.Summary()
	if sum2.TracksDone != 1 || sum2.TracksTotal != 2 || sum2.Progress <= sum1.Progress || sum2.CompletedToday != 1 || sum2.TracksToday != 8 || sum2.Queued != 1 {
		t.Fatalf("two-level Summary mismatch after running item progress: %+v (was %+v)", sum2, sum1)
	}
	assertDerivedCachesFresh(t, "after running progress", s)

	// 2. Late item event on a completed (non-running) job MUST still advance jobsVer so TracksToday stays fresh.
	doneJob := s.Job("done1")
	dj := doneJob.Job
	dj.TotalItems = 2
	s.applyDetail("done1", client.DownloadDetail{
		Job: dj,
		Items: []domain.JobItem{
			{ID: "d1", Index: 1, Status: domain.ItemCompleted},
			{ID: "d2", Index: 2, Status: domain.ItemFailed},
		},
		EventCursor: 10,
	})
	if got := s.Summary().TracksToday; got != 1 {
		t.Fatalf("TracksToday before late completion = %d, want 1", got)
	}
	verBeforeLate := s.jobsVer
	lateItem := domain.JobItem{ID: "d2", Index: 2, Status: domain.ItemCompleted}
	s.applyDecodedEvents("done1", []decodedJobEvent{
		{ev: domain.Event{ID: 11, ItemID: "d2", Type: domain.EventItemCompleted, Payload: mustJSON(lateItem), CreatedAt: now}, item: &lateItem},
	})
	if s.jobsVer == verBeforeLate {
		t.Fatalf("late item event on non-running job failed to advance jobsVer")
	}
	if got := s.Summary().TracksToday; got != 2 {
		t.Fatalf("TracksToday after late completion = %d, want 2", got)
	}
	assertDerivedCachesFresh(t, "after late non-running item", s)

	// 3. Midnight rollover invalidates both summaryBase and summaryCache even when versions are unchanged.
	s.SetClock(func() time.Time { return now.Add(24 * time.Hour) })
	sumNextDay := s.Summary()
	if sumNextDay.CompletedToday != 0 || sumNextDay.TracksToday != 0 || sumNextDay.Running != 1 || sumNextDay.TracksDone != 1 {
		t.Fatalf("Summary midnight rollover wrong: %+v", sumNextDay)
	}
	assertDerivedCachesFresh(t, "after midnight rollover", s)
}

func TestTerminalUpsertDropsStaleMidRunItems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	started := now.Add(-10 * time.Second)
	s, _ := newTestStore(t)
	s.SetClock(func() time.Time { return now })

	dj := domain.Job{
		ID: "ost-race", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "alb-race",
		Status: domain.JobRunning, TotalItems: 4, StartedAt: &started, CreatedAt: started,
	}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{dj}})
	s.applyDetail(dj.ID, client.DownloadDetail{
		Job: dj,
		Items: []domain.JobItem{
			{ID: "t1", Index: 1, Status: domain.ItemCompleted},
			{ID: "t2", Index: 2, Status: domain.ItemCompleted},
			{ID: "t3", Index: 3, Status: domain.ItemDownloading},
			{ID: "t4", Index: 4, Status: domain.ItemQueued},
		},
		EventCursor: 5,
	})
	s.tracksRead[dj.ID] = true

	// Overview feed announces JobCompleted (4/4) before FollowJob delivers t3/t4 completions.
	fin := dj
	fin.Status = domain.JobCompleted
	fin.CompletedItems = 4
	fin.FinishedAt = &now
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &fin,
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
	})

	j := s.Job(dj.ID)
	if j.CompletedItems != 4 || j.Done() != 4 || len(j.Items) != 0 {
		t.Fatalf("stale mid-run items corrupted terminal job: completed=%d done=%d items=%d",
			j.CompletedItems, j.Done(), len(j.Items))
	}
	if s.tracksRead[dj.ID] {
		t.Fatalf("tracksRead was not cleared for pruned stale terminal job")
	}
	if sum := s.Summary(); sum.CompletedToday != 1 || sum.TracksToday != 4 {
		t.Fatalf("Summary after terminal upsert = %+v, want CompletedToday=1 TracksToday=4", sum)
	}
	assertDerivedCachesFresh(t, "after terminal upsert pruning stale items", s)

	// Subcase 2: job is currently open in Detail with an active follower when
	// terminal upsert arrives, and Detail closes before FollowJob delivers the
	// remaining item events.
	dj2 := domain.Job{
		ID: "ost-detail-race", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "alb-detail-race",
		Status: domain.JobRunning, TotalItems: 4, StartedAt: &started, CreatedAt: started,
	}
	s.upsert(dj2)
	s.applyDetail(dj2.ID, client.DownloadDetail{
		Job: dj2,
		Items: []domain.JobItem{
			{ID: "d1", Index: 1, Status: domain.ItemCompleted},
			{ID: "d2", Index: 2, Status: domain.ItemDownloading},
			{ID: "d3", Index: 3, Status: domain.ItemQueued},
			{ID: "d4", Index: 4, Status: domain.ItemQueued},
		},
		EventCursor: 5,
	})
	s.DetailID = dj2.ID
	s.followers[dj2.ID] = func() {}
	s.tracksRead[dj2.ID] = true

	fin2 := dj2
	fin2.Status = domain.JobCompleted
	fin2.CompletedItems = 4
	fin2.FinishedAt = &now
	s.upsert(fin2)
	// While Detail is open and follower active, items stay attached for smooth drain.
	if len(s.Job(dj2.ID).Items) != 4 {
		t.Fatalf("detail items dropped while follower still active: len=%d", len(s.Job(dj2.ID).Items))
	}
	// Navigating away cancels the follower before d2..d4 arrive: must restore 4/4.
	s.CloseDetail()
	j2 := s.Job(dj2.ID)
	if j2.CompletedItems != 4 || j2.Done() != 4 || len(j2.Items) != 0 {
		t.Fatalf("CloseDetail after terminal upsert left stale count: completed=%d done=%d items=%d",
			j2.CompletedItems, j2.Done(), len(j2.Items))
	}
	if sum := s.Summary(); sum.CompletedToday != 2 || sum.TracksToday != 8 {
		t.Fatalf("Summary after CloseDetail = %+v, want CompletedToday=2 TracksToday=8", sum)
	}
	assertDerivedCachesFresh(t, "after CloseDetail terminal reconciliation", s)
}

func TestStoreJobItem(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	dj := domain.Job{
		ID:         "job-lookup",
		Type:       "playlist",
		Status:     domain.JobRunning,
		TotalItems: 3,
		CreatedAt:  now,
	}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{dj}})
	s.applyDetail(dj.ID, client.DownloadDetail{
		Job: dj,
		Items: []domain.JobItem{
			{ID: "it-1", JobID: dj.ID, Index: 1, Title: "First", Status: domain.ItemCompleted},
			{ID: "it-2", JobID: dj.ID, Index: 2, Title: "Second", Status: domain.ItemDownloading},
			{ID: "it-3", JobID: dj.ID, Index: 3, Title: "Third", Status: domain.ItemQueued},
		},
		EventCursor: 1,
	})

	// Empty and missing lookups.
	if _, idx, ok := s.JobItem("", "it-1"); ok || idx != -1 {
		t.Fatalf("JobItem empty jobID = (%d, %v), want (-1, false)", idx, ok)
	}
	if _, idx, ok := s.JobItem(dj.ID, ""); ok || idx != -1 {
		t.Fatalf("JobItem empty itemID = (%d, %v), want (-1, false)", idx, ok)
	}
	if _, idx, ok := s.JobItem("missing-job", "it-1"); ok || idx != -1 {
		t.Fatalf("JobItem missing job = (%d, %v), want (-1, false)", idx, ok)
	}
	if _, idx, ok := s.JobItem(dj.ID, "missing-item"); ok || idx != -1 {
		t.Fatalf("JobItem missing item = (%d, %v), want (-1, false)", idx, ok)
	}

	// Indexed O(1) lookup on live job.
	for wantIdx, wantID := range []string{"it-1", "it-2", "it-3"} {
		got, idx, ok := s.JobItem(dj.ID, wantID)
		if !ok || idx != wantIdx || got.ID != wantID {
			t.Fatalf("JobItem(%q, %q) = (%+v, %d, %v), want index %d", dj.ID, wantID, got, idx, ok, wantIdx)
		}
	}

	// Direct in-place field mutation on j.Items.
	j := s.Job(dj.ID)
	j.Items[1].Status = domain.ItemCompleted
	j.Items[1].Title = "Second Updated"
	got, idx, ok := s.JobItem(dj.ID, "it-2")
	if !ok || idx != 1 || got.Status != domain.ItemCompleted || got.Title != "Second Updated" {
		t.Fatalf("after in-place mutation: JobItem = (%+v, %d, %v)", got, idx, ok)
	}

	// Direct slice replacement on j.Items (ensureHotSynced must rebuild itemIdx).
	j.Items = []domain.JobItem{
		{ID: "it-3", JobID: dj.ID, Index: 1, Title: "Third Moved"},
		{ID: "it-4", JobID: dj.ID, Index: 2, Title: "Fourth Added"},
	}
	if _, idx, ok := s.JobItem(dj.ID, "it-1"); ok || idx != -1 {
		t.Fatalf("stale it-1 found after slice replacement: (%d, %v)", idx, ok)
	}
	got, idx, ok = s.JobItem(dj.ID, "it-3")
	if !ok || idx != 0 || got.Title != "Third Moved" {
		t.Fatalf("after slice replacement it-3 = (%+v, %d, %v), want idx 0", got, idx, ok)
	}
	got, idx, ok = s.JobItem(dj.ID, "it-4")
	if !ok || idx != 1 || got.Title != "Fourth Added" {
		t.Fatalf("after slice replacement it-4 = (%+v, %d, %v), want idx 1", got, idx, ok)
	}
	if alb := j.Album(); alb.Total != 2 {
		t.Fatalf("after JobItem rebuildHot, j.Album().Total = %d, want 2 (stale album cache exposed)", alb.Total)
	}

	// Direct in-place ID swap (same len & backing array).
	j.Items[0].ID, j.Items[1].ID = j.Items[1].ID, j.Items[0].ID
	got, idx, ok = s.JobItem(dj.ID, "it-3")
	if !ok || idx != 1 || got.ID != "it-3" {
		t.Fatalf("after in-place ID swap it-3 = (%+v, %d, %v), want idx 1", got, idx, ok)
	}

	// Cached album-screen items when job is not in s.byID.
	s.Search.Album.items["cached-job"] = []domain.JobItem{
		{ID: "c-1", Index: 1, Title: "Cached One"},
		{ID: "c-2", Index: 2, Title: "Cached Two"},
	}
	got, idx, ok = s.JobItem("cached-job", "c-2")
	if !ok || idx != 1 || got.Title != "Cached Two" {
		t.Fatalf("cached album job item = (%+v, %d, %v), want idx 1", got, idx, ok)
	}
	if _, idx, ok := s.JobItem("cached-job", "c-missing"); ok || idx != -1 {
		t.Fatalf("cached album missing item = (%d, %v), want (-1, false)", idx, ok)
	}
}
