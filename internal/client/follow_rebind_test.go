package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestFollowFeedInitialCursorDetectsFirstSnapshotRollback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		initialCursor int64
		serverCursor  int64
		wantReset     bool
	}{
		{name: "db_replaced_lower_cursor", initialCursor: 50, serverCursor: 3, wantReset: true},
		{name: "same_db_equal_cursor", initialCursor: 50, serverCursor: 50, wantReset: false},
		{name: "same_db_higher_cursor", initialCursor: 50, serverCursor: 80, wantReset: false},
		{name: "fresh_zero_initial_cursor", initialCursor: 0, serverCursor: 3, wantReset: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/downloads":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(DownloadList{EventCursor: tc.serverCursor})
				case "/api/v1/downloads/events":
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					<-r.Context().Done()
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			c, err := NewWith(srv.URL, srv.Client().Transport)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			var resetCalls atomic.Int32
			snapDone := make(chan struct{}, 1)
			go c.FollowFeed(ctx, FeedHandlers{
				InitialCursor: tc.initialCursor,
				CursorReset: func() {
					resetCalls.Add(1)
				},
				Snapshot: func(DownloadList) {
					select {
					case snapDone <- struct{}{}:
					default:
					}
					cancel()
				},
			})

			select {
			case <-snapDone:
			case <-ctx.Done():
				t.Fatal("timed out waiting for initial snapshot")
			}
			gotReset := resetCalls.Load() > 0
			if gotReset != tc.wantReset {
				t.Fatalf("CursorReset fired = %v, want %v (initial=%d server=%d)", gotReset, tc.wantReset, tc.initialCursor, tc.serverCursor)
			}
		})
	}
}
