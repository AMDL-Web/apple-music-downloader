package store

import (
	"sync"
	"testing"
	"time"
)

// A flush (which a snapshot, detail or state change calls before posting
// itself) must not return while a timer flush still holds older items it has
// not handed over, or the older items would land after the newer post.
func TestSSEBatcherFlushWaitsForInFlightTimerDelivery(t *testing.T) {
	t.Parallel()
	var (
		mu      sync.Mutex
		order   []string
		started = make(chan struct{})
		release = make(chan struct{})
	)
	record := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	b := newSSEBatcher[string](time.Hour, func(batch []string) {
		close(started)
		<-release
		for _, s := range batch {
			record(s)
		}
	})
	defer b.stop()
	b.push("a")
	b.push("b")
	// Stand in for the timer firing (it is an hour away) so the test does
	// not depend on scheduling.
	go b.flush()
	<-started
	done := make(chan struct{})
	go func() {
		b.flush()
		record("snapshot")
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	close(release)
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 3 || order[0] != "a" || order[1] != "b" || order[2] != "snapshot" {
		t.Fatalf("delivery order = %v, want [a b snapshot]", order)
	}
}

// Rapid back-to-back stage transitions (such as a brief waiting_download
// followed immediately by downloading) must collapse into a single delivered
// batch rather than delivering the transient state on a leading edge and
// holding the replacement for one full coalesce interval.
func TestSSEBatcherCoalescesRapidTransitionBurstIntoOneBatch(t *testing.T) {
	t.Parallel()
	var (
		mu      sync.Mutex
		batches [][]string
		done    = make(chan struct{}, 1)
	)
	b := newSSEBatcher[string](15*time.Millisecond, func(batch []string) {
		mu.Lock()
		batches = append(batches, append([]string(nil), batch...))
		mu.Unlock()
		select {
		case done <- struct{}{}:
		default:
		}
	})
	defer b.stop()
	b.push("waiting_download")
	b.push("downloading")

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("coalesced batch was not delivered")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(batches) != 1 {
		t.Fatalf("deliveries = %d (%v), want 1 coalesced batch", len(batches), batches)
	}
	if len(batches[0]) != 2 || batches[0][0] != "waiting_download" || batches[0][1] != "downloading" {
		t.Fatalf("batch = %v, want [waiting_download downloading]", batches[0])
	}
}
