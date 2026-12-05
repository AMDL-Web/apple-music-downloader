package tui

import (
	"sync"
	"testing"
	"time"
)

// A flush (which a snapshot, detail or state change calls before posting
// itself) must not return while a timer flush still holds older items it has
// not handed over, or the older items would land after the newer post.
func TestTUIBatcherFlushWaitsForInFlightTimerDelivery(t *testing.T) {
	t.Parallel()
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
		if n == 2 { // the stand-in timer flush of "b"
			close(started)
			<-release
		}
		for _, s := range batch {
			record(s)
		}
	})
	b.push("a") // leading edge: delivered at once
	b.push("b") // within the interval: left to the timer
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
