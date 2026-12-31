package media

import (
	"log/slog"
	"net/http"
	"time"

	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const (
	defaultPerTrackSegments        = cdnhttp.DefaultPerTrackSegments
	defaultMinSegmentedBytes       = cdnhttp.DefaultMinSegmentedBytes
	defaultGlobalSegmentBudget     = cdnhttp.DefaultGlobalSegmentBudget
	defaultMaxGlobalExtraConns     = cdnhttp.DefaultMaxGlobalExtraConns
	defaultMaxGlobalHedges         = cdnhttp.DefaultMaxGlobalHedges
	constrainedGlobalSegmentBudget = int64(16 << 20)
	constrainedMaxGlobalExtraConns = 2
	constrainedMaxGlobalHedges     = 1
)

type byteBudget = cdnhttp.ByteBudget
type hedgePolicy = cdnhttp.HedgePolicy

func newByteBudget(capacity int64) *byteBudget {
	return cdnhttp.NewByteBudget(capacity)
}

// segmentPool holds process-wide backpressure limits shared across every
// segmented track transfer: extra Range connections beyond each track's primary
// connection, speculative hedge connections, and total out-of-order memory
// buffer bytes.
type segmentPool struct {
	extraConns *ampapi.Semaphore
	bandwidth  *bandwidthGate
	hedgeConns *ampapi.Semaphore
	memBudget  *cdnhttp.ByteBudget
}

func (p *segmentPool) controller() *bandwidthGate {
	// Fixtures can supply a literal pool or replace just the semaphore.
	if p == nil || p.bandwidth == nil || p.bandwidth.sem != p.extraConns {
		return nil
	}
	return p.bandwidth
}

// Size primary transfers and speculative Range work together at startup.
// On small hosts, extra connections compete for the same CPU and page cache
// as the main transfers. The user's setting remains an upper bound.
func newDownloadPools(configured, procs int, lowMemory bool) (*limits.Semaphore, *segmentPool) {
	parallel := max(1, configured)
	switch {
	case lowMemory || procs <= 1:
		parallel = min(parallel, 4)
	case procs == 2:
		parallel = min(parallel, 6)
	}
	return limits.NewSemaphore(parallel), newSegmentPoolFor(parallel, lowMemory || procs <= 2)
}

func newSegmentPoolFor(maxParallel int, constrained bool) *segmentPool {
	if maxParallel < 1 {
		maxParallel = 1
	}
	extra := min(max(maxParallel*2, defaultPerTrackSegments-1), defaultMaxGlobalExtraConns)
	hedges := defaultMaxGlobalHedges
	budget := defaultGlobalSegmentBudget
	if constrained {
		extra = min(extra, constrainedMaxGlobalExtraConns)
		hedges = constrainedMaxGlobalHedges
		budget = constrainedGlobalSegmentBudget
	}
	sem := ampapi.NewSemaphore(extra)
	return &segmentPool{
		extraConns: sem,
		bandwidth:  newBandwidthGate(sem),
		hedgeConns: ampapi.NewSemaphore(hedges),
		memBudget:  cdnhttp.NewByteBudget(budget),
	}
}

// segmentConfig controls single-track concurrent Range downloading via
// amcore-hiro-go/cdnhttp.SegmentedDownloader. A nil config or perTrack <= 1
// disables segmentation.
type segmentConfig struct {
	perTrack     int
	minBytes     int64
	chunkBytes   int64 // 0 selects chunk size adaptively by remaining bytes
	pool         *segmentPool
	hedge        cdnhttp.HedgePolicy
	logger       *slog.Logger
	retryBackoff func(attempt int, retryAfter time.Duration) time.Duration
}

func defaultSegmentConfig(pool *segmentPool) *segmentConfig {
	return &segmentConfig{
		perTrack: defaultPerTrackSegments,
		minBytes: defaultMinSegmentedBytes,
		pool:     pool,
	}
}

func (c *segmentConfig) toSegmentedOptions(client *http.Client, stall time.Duration) cdnhttp.SegmentedOptions {
	stallOpt := stall
	if stallOpt <= 0 {
		stallOpt = -1 // explicitly disable stall detection in cdnhttp
	}
	opts := cdnhttp.SegmentedOptions{
		Client:       client,
		PerTrack:     1,
		StallTimeout: stallOpt,
		SyncEvery:    checkpointSyncBytes,
	}
	if c == nil {
		return opts
	}
	if c.perTrack > 1 {
		opts.PerTrack = c.perTrack
	}
	opts.MinBytes = c.minBytes
	opts.ChunkBytes = c.chunkBytes
	opts.Hedge = c.hedge
	opts.Logger = c.logger
	opts.RetryBackoff = c.retryBackoff
	if c.pool != nil {
		opts.ExtraConns = c.pool.extraConns
		opts.HedgeConns = c.pool.hedgeConns
		opts.ByteBudget = c.pool.memBudget
	}
	return opts
}

// Only use the earlier straggler check as a healthy batch winds down.
// A standalone download has no overlapping sample to qualify it. Never
// compete with ordinary Range work already waiting on either resource.
func (p *segmentPool) allowEarlyTailHedge() bool {
	g := p.bandwidth
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || g.Primary < 1 || g.Primary >= defaultPerTrackSegments || g.backoff != 0 || g.Extra != g.sem.Limit() {
		return false
	}
	proven := g.provenPerFlow > 0 || (g.Primary == 1 && g.lastProven)
	return proven && g.sem.Load() < g.Extra && p.memBudget.Waiting() == 0
}

// Each transfer has its own clock. Measure from its first split opportunity
// so that header latency doesn't consume the deferral. cdnhttp probes on
// the primary goroutine, including while a slow first chunk is in flight.
func (p *segmentPool) rangeAdmission() func(int64, int64, int) func() {
	var first time.Time
	return func(remaining, chunkBytes int64, workers int) func() {
		now := time.Now()
		if first.IsZero() {
			first = now
		}
		return p.tryParallel(remaining, chunkBytes, workers, now.Sub(first))
	}
}

// Concentrate scarce Range permits on transfers already splitting. A denied
// track keeps its primary stream and can join at the next chunk boundary.
// Count planned groups rather than sampling free permits between two GETs.
// The SDK still enforces both hard caps and runs tail hedges independently.
func (p *segmentPool) tryParallel(remaining, chunkBytes int64, workers int, elapsed time.Duration) func() {
	g := p.bandwidth
	g.mu.Lock()
	defer g.mu.Unlock()
	// Keep normal fan-out when every primary can have a chunk in flight.
	// Spreading the workers in this case avoids delaying the slowest file.
	capacity := p.memBudget.Capacity()
	if g.Primary > 1 && (g.Primary > g.Extra || int64(g.Primary) > capacity/chunkBytes) {
		if g.Extra == 0 {
			return nil
		}
		if remaining <= 2*chunkBytes || g.assignedWorkers >= g.Extra || g.assignedBytes >= capacity {
			// Once throughput is proven, long or lagging transfers can
			// still benefit. Allow for the primary chunk, a full group
			// and one more chunk per queued round of buffer requests.
			waiting := p.memBudget.Waiting()
			minChunks := defaultPerTrackSegments + waiting/g.Extra
			// With two waves of workers already planned and real buffer
			// contention, reserve further splits for files that can use
			// two full rounds. Fall back to normal admission after two
			// seconds so a slow primary can still split under steady load.
			if elapsed < 2*time.Second && waiting > 0 && g.assignedWorkers >= 2*g.Extra {
				minChunks = max(minChunks, 2*defaultPerTrackSegments)
			}
			if g.provenPerFlow == 0 {
				return nil
			}
			if remaining < int64(minChunks)*chunkBytes {
				// A draining transfer retains its plan after its workers
				// leave. Only reconsider a previously deferred short tail
				// when the entire extra group fits without queueing.
				if elapsed <= 0 || remaining > 3*chunkBytes || g.closed || g.backoff != 0 ||
					waiting != 0 || g.sem.Load()+workers > g.Extra || p.memBudget.Available() < remaining-chunkBytes {
					return nil
				}
			}
		}
	}
	bytes := min(remaining-chunkBytes, int64(workers)*chunkBytes)
	g.assignedWorkers += workers
	g.assignedBytes += bytes
	return func() {
		g.mu.Lock()
		g.assignedWorkers -= workers
		g.assignedBytes -= bytes
		g.mu.Unlock()
	}
}
