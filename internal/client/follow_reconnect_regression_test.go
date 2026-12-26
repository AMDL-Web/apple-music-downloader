package client

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"amdl/internal/domain"
)

func TestFollowFeedMessageOnlyPreservesReplayAndCursorReset(t *testing.T) {
	t.Parallel()

	t.Run("message_only_replays_after_multiple_empty_streams", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var cursors []string
		c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path == "/api/v1/downloads" {
				var head int64 = 10
				if len(cursors) >= 2 {
					head = 11
				}
				encodeJSON(w, DownloadList{
					Downloads:   []domain.Job{},
					EventCursor: head,
				})
				return
			}
			cur := r.URL.Query().Get("cursor")
			cursors = append(cursors, cur)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if len(cursors) <= 2 {
				return
			}
			if cur == "10" {
				fmt.Fprint(w, "id: 11\ndata: {\"event_id\":11,\"type\":\"download_deleted\",\"job_id\":\"job-x\"}\n\n")
			}
			fmt.Fprint(w, "id: 12\ndata: {\"event_id\":12,\"type\":\"download_deleted\",\"job_id\":\"job-y\"}\n\n")
		}))

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var ids []int64
		c.FollowFeed(ctx, FeedHandlers{
			Message: func(m domain.DownloadFeedMessage) {
				ids = append(ids, m.EventID)
				if m.EventID == 12 {
					cancel()
				}
			},
		})
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(ids, []int64{11, 12}) {
			t.Fatalf("stream cursors %v got event ids %v, want [11 12]", cursors, ids)
		}
		if !slices.Equal(cursors, []string{"10", "10", "10"}) {
			t.Fatalf("stream cursors = %v, want [10 10 10]", cursors)
		}
	})

	t.Run("message_only_still_honors_cursor_reset_on_db_rollback", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var cursors []string
		rolledBack := false
		c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path == "/api/v1/downloads" {
				head := int64(10)
				if rolledBack {
					head = 2
				}
				encodeJSON(w, DownloadList{
					Downloads:   []domain.Job{},
					EventCursor: head,
				})
				return
			}
			cur := r.URL.Query().Get("cursor")
			cursors = append(cursors, cur)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if len(cursors) == 1 {
				rolledBack = true
				return
			}
			if cur == "2" {
				fmt.Fprint(w, "id: 3\ndata: {\"event_id\":3,\"type\":\"download_deleted\",\"job_id\":\"job-new\"}\n\n")
			}
		}))

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		resets := 0
		var ids []int64
		c.FollowFeed(ctx, FeedHandlers{
			CursorReset: func() { resets++ },
			Message: func(m domain.DownloadFeedMessage) {
				ids = append(ids, m.EventID)
				if m.EventID == 3 {
					cancel()
				}
			},
		})
		mu.Lock()
		defer mu.Unlock()
		if resets != 1 {
			t.Fatalf("CursorReset calls = %d, want 1", resets)
		}
		if !slices.Equal(cursors, []string{"10", "2"}) || !slices.Equal(ids, []int64{3}) {
			t.Fatalf("cursors=%v ids=%v, want [10 2] and [3]", cursors, ids)
		}
	})

	t.Run("snapshot_capable_caller_degrades_after_two_empty_streams", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var cursors []string
		fullSnapshots := 0
		c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path == "/api/v1/downloads" {
				if r.URL.Query().Get("limit") == "1" {
					head := int64(10)
					if len(cursors) >= 2 {
						head = 15
					}
					encodeJSON(w, DownloadList{Downloads: []domain.Job{}, EventCursor: head})
					return
				}
				fullSnapshots++
				if fullSnapshots == 1 {
					encodeJSON(w, DownloadList{
						EventCursor:  10,
						StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
						Downloads:    []domain.Job{{ID: "j1", Type: "song", Status: domain.JobQueued}},
					})
					return
				}
				encodeJSON(w, DownloadList{
					EventCursor:  15,
					StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
					Downloads:    []domain.Job{{ID: "j1", Type: "song", Status: domain.JobCompleted}},
				})
				return
			}
			cursors = append(cursors, r.URL.Query().Get("cursor"))
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
		}))

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var statuses []domain.JobStatus
		c.FollowFeed(ctx, FeedHandlers{
			Snapshot: func(l DownloadList) {
				if len(l.Downloads) > 0 {
					statuses = append(statuses, l.Downloads[0].Status)
					if l.Downloads[0].Status == domain.JobCompleted {
						cancel()
					}
				}
			},
			Message: func(domain.DownloadFeedMessage) {},
		})
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(statuses, []domain.JobStatus{domain.JobQueued, domain.JobCompleted}) {
			t.Fatalf("snapshot statuses = %v, want [queued completed]", statuses)
		}
		if len(cursors) < 2 || cursors[0] != "10" || cursors[1] != "10" {
			t.Fatalf("cursors = %v, want at least two attempts from 10 before snapshot fallback", cursors)
		}
	})
}
