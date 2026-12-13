package tui

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// A flush (which a snapshot, detail or state change calls before posting
// itself) must not return while a timer flush still holds older items it has
// not handed over, or the older items would land after the newer post.
func TestTUIBatcherFlushWaitsForInFlightTimerDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testTUIBatcherFlushWaitsForInFlightTimerDelivery)
}

func testTUIBatcherFlushWaitsForInFlightTimerDelivery(t *testing.T) {
	var (
		mu      sync.Mutex
		order   []string
		calls   int
		started = make(chan struct{})
		release = make(chan struct{})
	)
	record := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	b := newTUIBatcher[string](time.Hour, func(batch []string) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 2 { // the timer flush of "b"
			close(started)
			<-release
		}
		for _, s := range batch {
			record(s)
		}
	})
	b.push("a") // leading edge: delivered at once
	b.push("b") // within the interval: left to the timer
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
