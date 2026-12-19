// Package testwait is for integration tests that can read state but have no
// completion event. Use a channel or testing/synctest when one is available.
package testwait

import (
	"testing"
	"time"
)

// Until returns the first matching snapshot. Both callbacks run on the test
// goroutine and must not block. Include terminal errors in done so the caller
// can assert the outcome immediately, without waiting for the timeout.
func Until[T any](t testing.TB, limit time.Duration, what string, read func() T, done func(T) bool) T {
	t.Helper()
	last, ok := poll(limit, read, done)
	if !ok {
		t.Fatalf("waiting %v for %s: last snapshot = %+v", limit, what, last)
	}
	return last
}

func poll[T any](limit time.Duration, read func() T, done func(T) bool) (T, bool) {
	deadline := time.Now().Add(limit)
	for {
		snapshot := read()
		if done(snapshot) {
			return snapshot, true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return snapshot, false
		}
		time.Sleep(min(10*time.Millisecond, remaining))
	}
}
