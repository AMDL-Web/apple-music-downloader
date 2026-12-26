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

// A snapshot taken for recovery can move past an undelivered event. A client
// consuming only events cannot observe that snapshot.
func TestFollowFeedMessageOnlyReplaysAfterEmptyStreams(t *testing.T) {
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
			encodeJSON(w, DownloadList{Downloads: []domain.Job{}, EventCursor: head})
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
	c.FollowFeed(ctx, FeedHandlers{Message: func(m domain.DownloadFeedMessage) {
		ids = append(ids, m.EventID)
		if m.EventID == 12 {
			cancel()
		}
	}})
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(ids, []int64{11, 12}) {
		t.Errorf("stream cursors %v got event ids %v, want [11 12]", cursors, ids)
	}
	if !slices.Equal(cursors, []string{"10", "10", "10"}) {
		t.Errorf("stream cursors %v, want [10 10 10]", cursors)
	}
}
