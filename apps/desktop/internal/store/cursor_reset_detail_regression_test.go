package store

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestCursorResetSameIDOpenDetailDiscardsOldItemsAndResubscribesNewDB(t *testing.T) {
	t.Parallel()

	oldTime := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	rolledBackTime := oldTime.Add(-10 * time.Minute)

	var (
		phase              atomic.Int32 // 0 = old DB (cursor 100), 1 = rolled-back DB (cursor 10)
		feedStreamNum      atomic.Int32
		oldFeedClose       = make(chan struct{})
		oldLiveOpen        = make(chan struct{})
		oldJobSSEOpen      = make(chan struct{})
		oldJobSSECanceled  = make(chan struct{})
		newDetailEntered   = make(chan struct{}, 4)
		allowNewDetail     = make(chan struct{})
		newJobSSEOpen      = make(chan struct{}, 4)
		closeOldFeedOnce   sync.Once
		closeOldLiveOnce   sync.Once
		closeOldJobOnce    sync.Once
		closeOldCancelOnce sync.Once
		closeAllowNewOnce  sync.Once
	)
	t.Cleanup(func() {
		closeOldFeedOnce.Do(func() { close(oldFeedClose) })
		closeAllowNewOnce.Do(func() { close(allowNewDetail) })
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		if phase.Load() == 0 {
			testkit.Reply(w, http.StatusOK, client.DownloadList{
				EventCursor:  100,
				Total:        1,
				StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
				Downloads: []domain.Job{{
					ID:             "job-1",
					Type:           "album",
					Status:         domain.JobRunning,
					Title:          "Test Album",
					TotalItems:     2,
					CompletedItems: 1,
					CreatedAt:      rolledBackTime,
					UpdatedAt:      oldTime,
				}},
			})
			return
		}
		testkit.Reply(w, http.StatusOK, client.DownloadList{
			EventCursor:  10,
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
			Downloads: []domain.Job{{
				ID:             "job-1",
				Type:           "album",
				Status:         domain.JobQueued,
				Title:          "Test Album",
				TotalItems:     2,
				CompletedItems: 0,
				CreatedAt:      rolledBackTime,
				UpdatedAt:      rolledBackTime,
			}},
		})
	})
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if feedStreamNum.Add(1) == 1 {
			select {
			case <-oldFeedClose:
			case <-r.Context().Done():
			}
			return
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads/job-1", func(w http.ResponseWriter, r *http.Request) {
		if phase.Load() == 0 {
			testkit.Reply(w, http.StatusOK, client.DownloadDetail{
				EventCursor: 100,
				Job: domain.Job{
					ID:             "job-1",
					Type:           "album",
					Status:         domain.JobRunning,
					Title:          "Test Album",
					TotalItems:     2,
					CompletedItems: 1,
					CreatedAt:      rolledBackTime,
					UpdatedAt:      oldTime,
				},
				Items: []domain.JobItem{
					{
						ID:         "item-1",
						JobID:      "job-1",
						Index:      1,
						Title:      "Track 1",
						Status:     domain.ItemCompleted,
						OutputPath: "/old-db/Track 1.flac",
					},
					{
						ID:     "item-2",
						JobID:  "job-1",
						Index:  2,
						Title:  "Track 2",
						Status: domain.ItemDownloading,
						Progress: domain.ItemProgress{
							Resolved: true,
							Download: 0.5,
						},
					},
				},
				Hooks: []domain.HookState{{Name: "old-hook", Status: "succeeded"}},
			})
			return
		}
		select {
		case newDetailEntered <- struct{}{}:
		default:
		}
		select {
		case <-allowNewDetail:
		case <-r.Context().Done():
			return
		}
		testkit.Reply(w, http.StatusOK, client.DownloadDetail{
			EventCursor: 10,
			Job: domain.Job{
				ID:             "job-1",
				Type:           "album",
				Status:         domain.JobQueued,
				Title:          "Test Album",
				TotalItems:     2,
				CompletedItems: 0,
				CreatedAt:      rolledBackTime,
				UpdatedAt:      rolledBackTime,
			},
			Items: []domain.JobItem{
				{ID: "item-1", JobID: "job-1", Index: 1, Title: "Track 1", Status: domain.ItemQueued, OutputPath: ""},
				{ID: "item-2", JobID: "job-1", Index: 2, Title: "Track 2", Status: domain.ItemQueued, OutputPath: ""},
			},
			Hooks: []domain.HookState{},
		})
	})
	mux.HandleFunc("GET /api/v1/downloads/job-1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if phase.Load() == 0 {
			_, _ = fmt.Fprint(w, "id: 100\nevent: item_completed\ndata: {\"id\":100,\"job_id\":\"job-1\",\"item_id\":\"item-1\",\"type\":\"item_completed\",\"message\":\"old db done\"}\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			isHistory := r.URL.Query().Get("cursor") == "0"
			if isHistory {
				closeOldJobOnce.Do(func() { close(oldJobSSEOpen) })
			} else {
				closeOldLiveOnce.Do(func() { close(oldLiveOpen) })
			}
			<-r.Context().Done()
			if isHistory {
				closeOldCancelOnce.Do(func() { close(oldJobSSECanceled) })
			}
			return
		}
		_, _ = fmt.Fprint(w, "id: 11\nevent: item_completed\ndata: {\"id\":11,\"job_id\":\"job-1\",\"item_id\":\"item-1\",\"type\":\"item_completed\",\"payload\":{\"id\":\"item-1\",\"job_id\":\"job-1\",\"index\":1,\"title\":\"Track 1\",\"status\":\"completed\",\"output_path\":\"/new-db/Track 1.flac\"}}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case newJobSSEOpen <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded && s.Job("job-1") != nil })
	// Let the running job's initial detail GET finish before OpenDetail
	// replaces the live follower with a history replay.
	testkit.Await(t, oldLiveOpen)

	// Open job-1 detail on old DB (cursor 100): running, 1/2 done, /old-db/Track 1.flac.
	s.OpenDetail("job-1")
	testkit.Await(t, oldJobSSEOpen)
	settle(func() bool {
		j := s.Detail()
		return j != nil && len(j.Items) == 2 && j.Done() == 1 && j.Items[0].OutputPath == "/old-db/Track 1.flac" && len(j.Activity) > 0
	})
	oldEpoch := s.DBEpoch()

	// Switch backend to rolled-back DB (cursor 10) where job-1 is back to queued (0/2)
	// and close the old overview SSE stream so FollowFeed detects cursor 10 < 100.
	phase.Store(1)
	closeOldFeedOnce.Do(func() { close(oldFeedClose) })

	// Old-DB job SSE subscription must be cancelled and new-DB detail fetch must start.
	settle(func() bool { return s.DBEpoch() > oldEpoch })
	testkit.Await(t, oldJobSSECanceled)

	// Even before new-DB GET /downloads/job-1 returns, old-DB items/progress/paths/activity
	// must already be discarded: 0/2, queued, no /old-db/Track 1.flac.
	j := s.Detail()
	if s.DetailID != "job-1" || j == nil {
		t.Fatalf("after CursorReset: DetailID=%q Detail=%v, want job-1 open", s.DetailID, j)
	}
	if j.Status != domain.JobQueued || j.Done() != 0 || j.CompletedItems != 0 || j.TotalItems != 2 {
		t.Fatalf("after CursorReset before detail GET: status=%v done=%d completed=%d total=%d, want queued 0/2",
			j.Status, j.Done(), j.CompletedItems, j.TotalItems)
	}
	if len(j.Items) != 0 || len(j.Hooks) != 0 || len(j.Activity) != 0 {
		t.Fatalf("old-DB detail leaked after CursorReset: items=%+v hooks=%+v activity=%+v", j.Items, j.Hooks, j.Activity)
	}

	// New-DB FollowJob must have been restarted for the open queued job.
	testkit.Await(t, newDetailEntered)
	closeAllowNewOnce.Do(func() { close(allowNewDetail) })
	testkit.Await(t, newJobSSEOpen)

	// New-DB detail + live event 11 must land with /new-db/Track 1.flac (never old-DB path).
	settle(func() bool {
		cur := s.Detail()
		return cur != nil && len(cur.Items) == 2 && cur.Items[0].OutputPath == "/new-db/Track 1.flac"
	})
}

func TestCursorResetAbsentOpenDetailClosesEvenWhenTruncated(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	var (
		phase              atomic.Int32
		feedStreamNum      atomic.Int32
		oldFeedClose       = make(chan struct{})
		oldLiveOpen        = make(chan struct{})
		oldJobSSEOpen      = make(chan struct{})
		oldJobSSECanceled  = make(chan struct{})
		closeOldFeedOnce   sync.Once
		closeOldLiveOnce   sync.Once
		closeOldJobOnce    sync.Once
		closeOldCancelOnce sync.Once
		newDBDetailLookups atomic.Int32
	)
	t.Cleanup(func() {
		closeOldFeedOnce.Do(func() { close(oldFeedClose) })
	})

	newDBJobs := make([]domain.Job, 0, client.SnapshotLimit)
	for i := 1; i <= client.SnapshotLimit; i++ {
		newDBJobs = append(newDBJobs, domain.Job{
			ID:        fmt.Sprintf("new-job-%03d", i),
			Type:      "album",
			Status:    domain.JobCompleted,
			CreatedAt: now,
			UpdatedAt: now,
		})
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		if phase.Load() == 0 {
			testkit.Reply(w, http.StatusOK, client.DownloadList{
				EventCursor:  100,
				Total:        1,
				StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
				Downloads: []domain.Job{{
					ID: "job-only-old", Type: "album", Status: domain.JobRunning,
					TotalItems: 2, CompletedItems: 1, CreatedAt: now, UpdatedAt: now,
				}},
			})
			return
		}
		testkit.Reply(w, http.StatusOK, client.DownloadList{
			EventCursor:  10,
			Total:        client.SnapshotLimit + 5, // truncated new DB
			StatusCounts: domain.JobStatusCounts{Completed: client.SnapshotLimit + 5, Total: client.SnapshotLimit + 5},
			Downloads:    newDBJobs,
		})
	})
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if feedStreamNum.Add(1) == 1 {
			select {
			case <-oldFeedClose:
			case <-r.Context().Done():
			}
			return
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads/job-only-old", func(w http.ResponseWriter, r *http.Request) {
		if phase.Load() != 0 {
			newDBDetailLookups.Add(1)
			http.NotFound(w, r)
			return
		}
		testkit.Reply(w, http.StatusOK, client.DownloadDetail{
			EventCursor: 100,
			Job: domain.Job{
				ID: "job-only-old", Type: "album", Status: domain.JobRunning,
				TotalItems: 2, CompletedItems: 1, CreatedAt: now, UpdatedAt: now,
			},
			Items: []domain.JobItem{
				{ID: "i1", JobID: "job-only-old", Index: 1, Status: domain.ItemCompleted, OutputPath: "/old-db/1.flac"},
				{ID: "i2", JobID: "job-only-old", Index: 2, Status: domain.ItemDownloading},
			},
		})
	})
	mux.HandleFunc("GET /api/v1/downloads/job-only-old/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		isHistory := r.URL.Query().Get("cursor") == "0"
		if isHistory {
			closeOldJobOnce.Do(func() { close(oldJobSSEOpen) })
		} else {
			closeOldLiveOnce.Do(func() { close(oldLiveOpen) })
		}
		<-r.Context().Done()
		if isHistory {
			closeOldCancelOnce.Do(func() { close(oldJobSSECanceled) })
		}
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded && s.Job("job-only-old") != nil })
	// Otherwise a cancelled live GET can reach the handler after phase
	// changes and be counted as a lookup against the new database.
	testkit.Await(t, oldLiveOpen)
	s.OpenDetail("job-only-old")
	testkit.Await(t, oldJobSSEOpen)
	settle(func() bool {
		j := s.Detail()
		return j != nil && len(j.Items) == 2 && j.Items[0].OutputPath == "/old-db/1.flac"
	})
	oldEpoch := s.DBEpoch()

	phase.Store(1)
	closeOldFeedOnce.Do(func() { close(oldFeedClose) })

	settle(func() bool { return s.DBEpoch() > oldEpoch })
	testkit.Await(t, oldJobSSECanceled)

	if s.DetailID != "" || s.Detail() != nil || s.Job("job-only-old") != nil || s.Following("job-only-old") {
		t.Fatalf("absent old-DB detail survived truncated CursorReset: DetailID=%q Detail=%+v Following=%v",
			s.DetailID, s.Detail(), s.Following("job-only-old"))
	}
	if got := newDBDetailLookups.Load(); got != 0 {
		t.Fatalf("unexpected verifyOpenDetailAfterRecovery lookup across CursorReset: %d", got)
	}
}

func TestSameDBSnapshotPreservesCachedDetailItemsAndProgress(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	s.ApplySnapshot(client.DownloadList{
		EventCursor:  10,
		Total:        1,
		StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
		Downloads: []domain.Job{{
			ID: "job-same", Type: "album", Status: domain.JobRunning,
			TotalItems: 2, CompletedItems: 0, CreatedAt: now, UpdatedAt: now,
		}},
	})
	s.applyDetail("job-same", client.DownloadDetail{
		EventCursor: 12,
		Job: domain.Job{
			ID: "job-same", Type: "album", Status: domain.JobRunning,
			TotalItems: 2, CompletedItems: 1, CreatedAt: now, UpdatedAt: now.Add(time.Second),
		},
		Items: []domain.JobItem{
			{ID: "i1", JobID: "job-same", Index: 1, Status: domain.ItemCompleted, OutputPath: "/same-db/1.flac"},
			{ID: "i2", JobID: "job-same", Index: 2, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.6}},
		},
	})

	// Newer same-DB snapshot (cursor 11 < job stateCursor 12) must preserve cached detail items and progress.
	s.ApplyRecoverySnapshot(client.DownloadList{
		EventCursor:  11,
		Total:        1,
		StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
		Downloads: []domain.Job{{
			ID: "job-same", Type: "album", Status: domain.JobRunning,
			TotalItems: 2, CompletedItems: 0, CreatedAt: now, UpdatedAt: now,
		}},
	})
	j := s.Job("job-same")
	if j == nil || j.Done() != 1 || len(j.Items) != 2 || j.Items[0].OutputPath != "/same-db/1.flac" {
		t.Fatalf("same-DB snapshot dropped cached detail/progress: %+v", j)
	}
}
