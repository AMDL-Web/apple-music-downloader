package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSSEStreamYieldsOnBudgetAndStopsWhenCanceled(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 1; i <= 5; i++ {
			_, _ = fmt.Fprintf(w, "id: %d\ndata: ev-%d\n\n", i, i)
		}
	}))
	defer srv.Close()

	c, err := NewWith(srv.URL, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}

	// Native path (yield == nil) delivers all events without yielding.
	var got int
	res, err := c.streamWithYield(t.Context(), "/events", "", nil, func(Event) { got++ }, 0, nil)
	if err != nil || got != 5 || res.Events != 5 || res.LastID != "5" {
		t.Fatalf("native stream: got=%d res=%+v err=%v", got, res, err)
	}

	// Budgeted yield fires when event delivery exceeds budget and stops once ctx cancels.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var (
		delivered int
		yields    int
	)
	res, err = c.streamWithYield(ctx, "/events", "", nil, func(ev Event) {
		delivered++
		if delivered == 2 {
			time.Sleep(8 * time.Millisecond)
		}
	}, 4*time.Millisecond, func(context.Context) {
		yields++
		cancel()
	})
	if yields != 1 || delivered != 2 || res.Events != 2 || err != context.Canceled {
		t.Fatalf("yielded stream: yields=%d delivered=%d res=%+v err=%v", yields, delivered, res, err)
	}
}
