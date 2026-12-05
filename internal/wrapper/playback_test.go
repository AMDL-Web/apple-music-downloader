package wrapper

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"amdl/internal/limits"

	amwrapper "github.com/AMDL-Web/amcore-go/wrapper"
)

func TestForwardPriorityCopiesLimitsTags(t *testing.T) {
	t.Parallel()
	t.Run("untagged stays untagged", func(t *testing.T) {
		ctx := forwardPriority(context.Background())
		if _, ok := amwrapper.PriorityFromContext(ctx); ok {
			t.Fatal("untagged context gained a priority")
		}
		if _, ok := amwrapper.SubpriorityFromContext(ctx); ok {
			t.Fatal("untagged context gained a subpriority")
		}
	})

	t.Run("priority and subpriority forwarded", func(t *testing.T) {
		ctx := limits.WithSubpriority(limits.WithPriority(context.Background(), 42), 7)
		got := forwardPriority(ctx)
		if p, ok := amwrapper.PriorityFromContext(got); !ok || p != 42 {
			t.Fatalf("PriorityFromContext = (%d, %v), want (42, true)", p, ok)
		}
		if sub, ok := amwrapper.SubpriorityFromContext(got); !ok || sub != 7 {
			t.Fatalf("SubpriorityFromContext = (%d, %v), want (7, true)", sub, ok)
		}
	})

	t.Run("priority only leaves subpriority unset", func(t *testing.T) {
		ctx := limits.WithPriority(context.Background(), 9)
		got := forwardPriority(ctx)
		if p, ok := amwrapper.PriorityFromContext(got); !ok || p != 9 {
			t.Fatalf("PriorityFromContext = (%d, %v), want (9, true)", p, ok)
		}
		if _, ok := amwrapper.SubpriorityFromContext(got); ok {
			t.Fatal("subpriority unexpectedly set")
		}
	})
}

// Verifies that limits.WithPriority / limits.WithSubpriority are actually
// forwarded into amcore-go/wrapper's manifest semaphore on M3U8 calls: while
// the single manifest permit is held, queued callers must be admitted by
// (priority, subpriority) rather than arrival order.
func TestM3U8ForwardsLimitsPriorityToWrapper(t *testing.T) {
	t.Parallel()
	firstArrived := make(chan struct{})
	releaseFirst := make(chan struct{})
	var (
		mu    sync.Mutex
		order []string
	)
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("adamId")
		mu.Lock()
		order = append(order, id)
		isFirst := len(order) == 1
		mu.Unlock()
		if isFirst {
			close(firstArrived)
			<-releaseFirst
		}
		writeReply(w, 0, "SUCCESS", map[string]any{"m3u8": "#EXTM3U"})
	}))

	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := c.M3U8(trackCtx(0), "holder"); err != nil {
			t.Error(err)
		}
	})
	<-firstArrived

	// Queue low-priority, higher-subpriority, then lower-subpriority, then
	// interactive (untagged) callers while the single manifest permit is held.
	queued := []struct {
		id  string
		ctx context.Context
	}{
		{"job2-track0", limits.WithSubpriority(limits.WithPriority(context.Background(), 20), 0)},
		{"job1-track5", limits.WithSubpriority(limits.WithPriority(context.Background(), 10), 5)},
		{"job1-track1", limits.WithSubpriority(limits.WithPriority(context.Background(), 10), 1)},
		{"interactive", context.Background()},
	}
	for _, q := range queued {
		q := q
		wg.Go(func() {
			if _, err := c.M3U8(q.ctx, q.id); err != nil {
				t.Error(err)
			}
		})
	}
	// Give the goroutines a brief moment to enqueue on the single manifest permit.
	time.Sleep(40 * time.Millisecond)
	close(releaseFirst)
	wg.Wait()

	want := []string{"holder", "interactive", "job1-track1", "job1-track5", "job2-track0"}
	mu.Lock()
	got := slices.Clone(order)
	mu.Unlock()
	if !slices.Equal(got, want) {
		t.Fatalf("M3U8 admission order = %v, want %v", got, want)
	}
}
