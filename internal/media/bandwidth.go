package media

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/limits"
)

// bandwidthGate only adjusts the shared pool of optional Range connections.
// Primary downloads never wait on it. Payload callbacks drive sampling, so
// there is no idle timer or per-transfer monitoring goroutine.
type bandwidthGate struct {
	mu     sync.Mutex
	sem    *limits.Semaphore
	parked []func()
	held   atomic.Int32
	closed bool

	// Planned parallel work, independent of the actual per-chunk permits.
	assignedWorkers int
	assignedBytes   int64

	bandwidthStats
	origin, start time.Time
	next, bytes   atomic.Int64
	probe         bandwidthSample
	provenPerFlow float64
	lastProven    bool // carry a clean bandwidth sample only into the last active transfer
	probeAfter    time.Time
	backoff       time.Duration
}

type bandwidthStats struct {
	Primary        int     `json:"primary"`
	Extra          int     `json:"extra"`
	Borrowed       int     `json:"borrowed"`
	Suppressions   int     `json:"suppressions"`
	Retries        int     `json:"retries"`
	Stalls         int     `json:"stalls"`
	BytesPerSecond float64 `json:"bytes_per_second"`
	ProbeInMS      int64   `json:"probe_in_ms"`
}

type bandwidthSample struct {
	streams, borrowed int
	rate              float64
}

func newBandwidthGate(sem *limits.Semaphore) *bandwidthGate {
	return &bandwidthGate{sem: sem, origin: time.Now(), bandwidthStats: bandwidthStats{Extra: sem.Limit()}}
}

// Load includes waiters. Count only issued permits and subtract reservations
// actually held, not the target: a Range already in flight gets to finish.
func (g *bandwidthGate) borrowed() int {
	return max(0, min(g.sem.Load(), g.sem.Limit())-int(g.held.Load()))
}

func (g *bandwidthGate) snapshot() bandwidthStats {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.bandwidthStats
	s.Borrowed = g.borrowed()
	s.ProbeInMS = max(0, time.Until(g.probeAfter).Milliseconds())
	return s
}

// cdnhttp owns the release callbacks and queues for each chunk. TryAcquire
// alone would starve under saturation. Queue at most one cancellable waiter
// per busy permit, owned by the pool (not a particular job). Expansion joins
// each waiter, including an Acquire racing with cancellation.
func (g *bandwidthGate) reserve() func() {
	release, ok := g.sem.TryAcquire()
	if ok {
		g.held.Add(1)
		return func() { g.held.Add(-1); release() }
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() {
		permit, err := g.sem.Acquire(ctx)
		if err == nil {
			g.held.Add(1)
			release = permit
		}
	})
	return func() {
		cancel()
		wg.Wait()
		if release != nil {
			g.held.Add(-1)
			release()
		}
	}
}

func (g *bandwidthGate) resize(target int) {
	target = min(target, g.sem.Limit())
	for g.Extra > target {
		g.parked = append(g.parked, g.reserve())
		g.Extra--
	}
	for g.Extra < target {
		i := len(g.parked) - 1
		g.parked[i]()
		g.parked[i] = nil
		g.parked = g.parked[:i]
		g.Extra++
	}
}

func (g *bandwidthGate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	g.resize(g.sem.Limit())
}

const bandwidthWindow = 500 * time.Millisecond

func (g *bandwidthGate) resetSample(now time.Time) {
	g.start = now
	g.next.Store(int64(now.Sub(g.origin) + bandwidthWindow))
	g.bytes.Store(0)
	g.probe = bandwidthSample{}
}

func (g *bandwidthGate) begin() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Primary++
	if g.Primary == 2 && !g.closed {
		// Leave a single track unrestricted. On first overlap allow a
		// useful cold start without admitting the entire burst.
		g.resize(max(1, g.sem.Limit()/2))
	}
	if g.Primary <= 2 {
		g.resetSample(time.Now())
	}
}

func (g *bandwidthGate) suppress(now time.Time) {
	g.Suppressions++
	g.resize(0)
	g.backoff = min(30*time.Second, g.backoff+10*time.Second)
	g.probeAfter = now.Add(g.backoff)
	g.provenPerFlow = 0
	g.resetSample(now)
}

func (g *bandwidthGate) end(retries int, stalled bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Retries += retries
	if stalled {
		g.Stalls++
	}
	g.Primary--
	g.lastProven = g.Primary == 1 && g.provenPerFlow > 0 && retries == 0 && !stalled
	now := time.Now()
	switch {
	case g.Primary <= 1:
		g.resize(g.sem.Limit())
		g.probeAfter = time.Time{}
		g.backoff, g.provenPerFlow = 0, 0
		g.resetSample(now)
		if g.Primary == 0 {
			g.BytesPerSecond = 0
		}
	case g.closed:
	case stalled || retries > 0:
		g.suppress(now)
	case g.Primary < defaultPerTrackSegments && g.Extra == 0:
		// The album tail may finish before another cooldown expires.
		g.probeAfter = time.Time{}
		g.resize(2)
		g.resetSample(now)
	}
}

// cdnhttp serializes cumulative progress within each transfer. The first
// callback reports the resume prefix, not bytes delivered over the network.
func (g *bandwidthGate) progress(report transferProgress) transferProgress {
	var previous int64 = -1
	return func(done, total int64) {
		if previous >= 0 && done > previous {
			g.add(done - previous)
		}
		previous = done
		if report != nil {
			report(done, total)
		}
	}
}

func (g *bandwidthGate) add(n int64) {
	g.bytes.Add(n)
	now := time.Now()
	if int64(now.Sub(g.origin)) < g.next.Load() {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	elapsed := now.Sub(g.start)
	if elapsed < bandwidthWindow {
		return
	}
	g.BytesPerSecond = float64(g.bytes.Swap(0)) / elapsed.Seconds()
	g.start = now
	g.next.Store(int64(now.Sub(g.origin) + bandwidthWindow))
	if g.closed || g.Primary < 2 || now.Before(g.probeAfter) {
		return
	}

	borrowed := g.borrowed()
	streams := g.Primary + borrowed
	perFlow := g.BytesPerSecond / float64(streams)
	// A fast link needn't spend several windows ramping up. For slower
	// flows require actual extra loans AND more total streams. A departing
	// primary replaced by a loan isn't a failed probe.
	const ample = 160 << 10 // bytes/s per stream
	base := g.probe
	switch {
	case base.streams > 0 && borrowed > base.borrowed && streams > base.streams:
		if g.BytesPerSecond <= base.rate*1.04 {
			g.suppress(now)
		} else {
			g.open(perFlow)
		}
	case perFlow >= ample && g.backoff == 0:
		g.open(perFlow)
	case g.provenPerFlow > 0:
		// Re-test a capacity drop, not the natural decline in aggregate
		// throughput as primary transfers leave a short album.
		if perFlow < 0.7*g.provenPerFlow && borrowed > 0 {
			g.provenPerFlow = 0
			g.resize(borrowed / 2)
		}
	case borrowed == g.Extra && g.Extra < g.sem.Limit():
		g.probe = bandwidthSample{streams: streams, borrowed: borrowed, rate: g.BytesPerSecond}
		g.resize(g.Extra + 2)
	}
}

func (g *bandwidthGate) open(perFlow float64) {
	g.probe = bandwidthSample{}
	g.provenPerFlow = perFlow
	g.probeAfter = time.Time{}
	g.backoff = 0
	g.resize(g.sem.Limit())
}
