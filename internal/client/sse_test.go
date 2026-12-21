package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
	res, err := c.streamWithYield(t.Context(), "/events", "", nil, func(Event) { got++ }, 0, nil, nil)
	if err != nil || got != 5 || res.Events != 5 || res.LastID != "5" {
		t.Fatalf("native stream: got=%d res=%+v err=%v", got, res, err)
	}

	// Budgeted yield fires deterministically from an injected clock, resets the
	// budget after yielding, and stops once ctx cancels inside yield.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clock := time.Unix(1_700_000_000, 0)
	steps := []time.Duration{
		1 * time.Millisecond, // ev 1: elapsed 1ms < 4ms
		3 * time.Millisecond, // ev 2: elapsed 4ms >= 4ms -> yield #1 (resets budget)
		2 * time.Millisecond, // ev 3: elapsed 2ms < 4ms
		2 * time.Millisecond, // ev 4: elapsed 4ms >= 4ms -> yield #2 (cancels stream)
		5 * time.Millisecond, // ev 5: must not be delivered
	}
	var (
		delivered int
		yieldAt   []int
	)
	res, err = c.streamWithYield(ctx, "/events", "", nil, func(ev Event) {
		if delivered < len(steps) {
			clock = clock.Add(steps[delivered])
		}
		delivered++
	}, 4*time.Millisecond, func(context.Context) {
		yieldAt = append(yieldAt, delivered)
		if len(yieldAt) == 2 {
			cancel()
		}
	}, func() time.Time { return clock })
	if !slices.Equal(yieldAt, []int{2, 4}) || delivered != 4 || res.Status != http.StatusOK || res.Events != 4 || res.LastID != "4" || err != context.Canceled {
		t.Fatalf("yielded stream: yieldAt=%v delivered=%d res=%+v err=%v", yieldAt, delivered, res, err)
	}
}
