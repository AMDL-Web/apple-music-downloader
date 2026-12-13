package store

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// A flush (which a snapshot, detail or state change calls before posting
// itself) must not return while a timer flush still holds older items it has
// not handed over, or the older items would land after the newer post.
func TestSSEBatcherFlushWaitsForInFlightTimerDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testSSEBatcherFlushWaitsForInFlightTimerDelivery)
}

func testSSEBatcherFlushWaitsForInFlightTimerDelivery(t *testing.T) {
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
	// Blocking here advances virtual time to the real batch timer.
	<-started
	// Mutex contention is not a durable block for synctest.Wait.
	// Check the serialization point while the timer delivery is parked.
	if b.mu.TryLock() {
		b.mu.Unlock()
		close(release)
		t.Fatal("batcher unlocked before delivery completed")
	}
	done := make(chan struct{})
	go func() {
		b.flush()
		record("snapshot")
		close(done)
	}()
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
	synctest.Test(t, testSSEBatcherCoalescesRapidTransitionBurstIntoOneBatch)
}

func testSSEBatcherCoalescesRapidTransitionBurstIntoOneBatch(t *testing.T) {
	delivered := make(chan []string, 2)
	const interval = 15 * time.Millisecond
	b := newSSEBatcher[string](interval, func(batch []string) {
		delivered <- batch
	})
	defer b.stop()
	start := time.Now()
	b.push("waiting_download")
	b.push("downloading")
	batch := <-delivered
	if elapsed := time.Since(start); elapsed != interval {
		t.Fatalf("first delivery after %v, want %v", elapsed, interval)
	}
	synctest.Wait()
	if len(batch) != 2 || batch[0] != "waiting_download" || batch[1] != "downloading" || len(delivered) != 0 {
		t.Fatalf("first batch = %v, extra batches = %d, want one coalesced batch", batch, len(delivered))
	}
}
