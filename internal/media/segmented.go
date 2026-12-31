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

// Concentrate scarce Range permits on transfers already splitting. A denied
// track keeps its primary stream and can join at the next chunk boundary.
// Count planned groups rather than sampling free permits between two GETs.
// The SDK still enforces both hard caps and runs tail hedges independently.
func (p *segmentPool) tryParallel(remaining, chunkBytes int64, workers int) func() {
	g := p.bandwidth
	g.mu.Lock()
	defer g.mu.Unlock()
	// Keep normal fan-out when every primary can have a chunk in flight.
	// Spreading the workers in this case avoids delaying the slowest file.
	capacity := p.memBudget.Capacity()
	if g.Primary > 1 && (g.Primary > g.Extra || int64(g.Primary) > capacity/chunkBytes) {
		if g.Extra == 0 || remaining <= 2*chunkBytes {
			return nil
		}
		if g.assignedWorkers >= g.Extra || g.assignedBytes >= capacity {
			// Once throughput is proven, long or lagging transfers can
			// still benefit. Allow for the primary chunk, a full group
			// and one more chunk per queued round of buffer requests.
			rounds := p.memBudget.Waiting() / g.Extra
			if g.provenPerFlow == 0 || remaining < int64(defaultPerTrackSegments+rounds)*chunkBytes {
				return nil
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
