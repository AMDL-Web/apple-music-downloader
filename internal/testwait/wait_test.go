package testwait

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestUntilStopsAtTerminalFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		read := func() string {
			if time.Since(start) < time.Second {
				return "installing"
			}
			return "failed"
		}
		got := Until(t, time.Minute, "install", read, func(s string) bool { return s != "installing" })
		if got != "failed" || time.Since(start) >= time.Minute {
			t.Fatalf("got %q after %v, want immediate failure observation", got, time.Since(start))
		}
	})
}

func TestUntilChecksImmediatelyAndAtDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const limit = 3 * time.Millisecond
		for _, ready := range []time.Duration{0, limit, limit + 1} {
			start := time.Now()
			last, ok := poll(limit, func() time.Duration { return time.Since(start) },
				func(elapsed time.Duration) bool { return elapsed >= ready })
			if ok != (ready <= limit) || last != min(ready, limit) {
				t.Fatalf("ready at %v: last snapshot %v, matched=%v", ready, last, ok)
			}
		}
	})
}
