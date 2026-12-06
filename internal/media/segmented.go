package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/limits"
)

const (
	// defaultPerTrackSegments caps concurrent Range streams for one track.
	// Measured on Apple's media CDN (HTTP/1.1 keep-alive): 4 streams with 8 MiB
	// chunks saturate bandwidth across edge IPs while staying gentle on the CDN.
	defaultPerTrackSegments = 4

	// defaultMinSegmentedBytes skips segmented Range transfers for small tracks
	// (AAC, short lossless) so they complete on the initial GET with zero extra
	// requests or buffering.
	defaultMinSegmentedBytes int64 = 16 << 20
	// mediumSegmentedBytes switches from 4 MiB chunks (16–32 MiB tracks) to
	// 8 MiB chunks (>= 32 MiB Hi-Res tracks) to amortize per-request RTTs.
	mediumSegmentedBytes     int64 = 32 << 20
	smallSegmentChunkBytes   int64 = 4 << 20
	defaultSegmentChunkBytes int64 = 8 << 20

	// defaultGlobalSegmentBudget bounds total out-of-order buffered segment
	// bytes across all concurrent tracks. Head-of-line chunks (idx == nextWrite)
	// bypass this budget so no track can deadlock behind buffered ahead chunks.
	defaultGlobalSegmentBudget int64 = 64 << 20

	// defaultMaxGlobalExtraConns caps total extra Range connections shared
	// across tracks on top of each track's primary download slot.
	defaultMaxGlobalExtraConns = 12

	// segmentMaxRetries bounds per-chunk retries on transient CDN errors or
	// truncated range bodies before failing the track transfer.
	segmentMaxRetries = 3

	// maxSegmentStallTimeout caps a single chunk's stall watchdog so a stalled
	// CDN edge is rotated promptly rather than waiting a full whole-track stall.
	maxSegmentStallTimeout = 30 * time.Second

	// defaultMaxGlobalHedges caps process-wide concurrent speculative tail-hedge
	// requests so slow links running many parallel tracks never cause a
	// connection storm.
	defaultMaxGlobalHedges = 4

	// Adaptive non-destructive tail-hedging defaults:
	// Channel 1 (relative straggler): compares a chunk's recent throughput
	// against completed sibling chunks on the same track, avoiding false
	// triggers on uniformly slow networks.
	defaultHedgeMinAge        = 4 * time.Second
	defaultHedgeRateWindow    = 3 * time.Second
	defaultHedgeMinRemaining  = 256 << 10 // 256 KiB
	defaultHedgeSlowRatio     = 0.15
	defaultHedgeMinETA        = 4 * time.Second
	defaultHedgeETAMultiplier = 3.0
	defaultHedgePollInterval  = 500 * time.Millisecond

	// Channel 2 (tail / head-of-line safety net): covers tracks with no
	// completed sibling baseline yet (e.g. Chunk 0 or a simultaneous batch pause)
	// once the chunk is either at the track tail or blocking ready chunks in
	// memory.
	defaultHedgeSilentGap      = 5 * time.Second
	defaultHedgeTrickleWindow  = 6 * time.Second
	defaultHedgeTrickleMinRate = 16 << 10 // 16 KiB/s
)

var (
	// errHedgeSuperseded cancels the original stream once a speculative hedge
	// finishes the remaining bytes first. It intentionally does not wrap
	// errTransferStalled so mediaTransport treats it as a caller cancel rather
	// than deprioritizing a potentially healthy edge IP on a single transient
	// slowdown.
	errHedgeSuperseded = errors.New("segment superseded by hedged request")
	// errHedgeCanceled cancels a speculative hedge when the original stream
	// finishes first or the transfer stops.
	errHedgeCanceled = errors.New("hedged request canceled")
)

// segmentPool holds process-wide backpressure limits shared across every
// segmented track transfer: extra Range connections beyond each track's primary
// connection, speculative hedge connections, and total out-of-order memory
// buffer bytes.
type segmentPool struct {
	extraConns *limits.Semaphore
	hedgeConns *limits.Semaphore
	memBudget  *byteBudget
}

func newSegmentPool(maxParallel int) *segmentPool {
	if maxParallel < 1 {
		maxParallel = 1
	}
	extra := min(max(maxParallel*2, defaultPerTrackSegments-1), defaultMaxGlobalExtraConns)
	return &segmentPool{
		extraConns: limits.NewSemaphore(extra),
		hedgeConns: limits.NewSemaphore(defaultMaxGlobalHedges),
		memBudget:  newByteBudget(defaultGlobalSegmentBudget),
	}
}

// hedgePolicy configures non-destructive tail hedging. Zero fields fall back
// to the production defaults unless disabled is true.
type hedgePolicy struct {
	disabled       bool
	minAge         time.Duration
	rateWindow     time.Duration
	minRemaining   int64
	slowRatio      float64
	minETA         time.Duration
	etaMultiplier  float64
	pollInterval   time.Duration
	silentGap      time.Duration
	trickleWindow  time.Duration
	trickleMinRate float64
}

func (p hedgePolicy) withDefaults() hedgePolicy {
	if p.disabled {
		return p
	}
	if p.minAge <= 0 {
		p.minAge = defaultHedgeMinAge
	}
	if p.rateWindow <= 0 {
		p.rateWindow = defaultHedgeRateWindow
	}
	if p.minRemaining <= 0 {
		p.minRemaining = defaultHedgeMinRemaining
	}
	if p.slowRatio <= 0 {
		p.slowRatio = defaultHedgeSlowRatio
	}
	if p.minETA <= 0 {
		p.minETA = defaultHedgeMinETA
	}
	if p.etaMultiplier <= 0 {
		p.etaMultiplier = defaultHedgeETAMultiplier
	}
	if p.pollInterval <= 0 {
		p.pollInterval = defaultHedgePollInterval
	}
	if p.silentGap <= 0 {
		p.silentGap = defaultHedgeSilentGap
	}
	if p.trickleWindow <= 0 {
		p.trickleWindow = defaultHedgeTrickleWindow
	}
	if p.trickleMinRate <= 0 {
		p.trickleMinRate = defaultHedgeTrickleMinRate
	}
	return p
}

// segmentConfig controls single-track concurrent Range downloading. A nil
// config or PerTrack <= 1 disables segmentation.
type segmentConfig struct {
	perTrack     int
	minBytes     int64
	chunkBytes   int64 // 0 selects chunk size adaptively by remaining bytes
	pool         *segmentPool
	hedge        hedgePolicy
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

func (c *segmentConfig) minSize() int64 {
	if c == nil || c.minBytes <= 0 {
		return defaultMinSegmentedBytes
	}
	return c.minBytes
}

func (c *segmentConfig) chunkSizeFor(remaining int64) int64 {
	if c != nil && c.chunkBytes > 0 {
		return c.chunkBytes
	}
	if remaining < mediumSegmentedBytes {
		return smallSegmentChunkBytes
	}
	return defaultSegmentChunkBytes
}

// byteBudget is a context-aware weighted byte semaphore used to bound
// out-of-order segment buffers across concurrent tracks.
type byteBudget struct {
	mu           sync.Mutex
	avail        int64
	maxCap       int64
	waiters      []*budgetWaiter
	waiterGrants int64
}

type budgetWaiter struct {
	need  int64
	ready chan struct{}
}

func newByteBudget(capacity int64) *byteBudget {
	if capacity <= 0 {
		capacity = defaultGlobalSegmentBudget
	}
	return &byteBudget{avail: capacity, maxCap: capacity}
}

func (b *byteBudget) TryAcquire(n int64) (int64, bool) {
	if b == nil || n <= 0 {
		return 0, true
	}
	if n > b.maxCap {
		n = b.maxCap
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.waiters) == 0 && b.avail >= n {
		b.avail -= n
		return n, true
	}
	return 0, false
}

func (b *byteBudget) Acquire(ctx context.Context, n int64) (int64, error) {
	if b == nil || n <= 0 {
		return 0, nil
	}
	// Never ask for more than maxCap so a single oversized chunk cannot wait
	// forever when the pool is otherwise idle.
	if n > b.maxCap {
		n = b.maxCap
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	b.mu.Lock()
	if len(b.waiters) == 0 && b.avail >= n {
		b.avail -= n
		b.mu.Unlock()
		return n, nil
	}
	w := &budgetWaiter{need: n, ready: make(chan struct{})}
	b.waiters = append(b.waiters, w)
	b.mu.Unlock()

	select {
	case <-w.ready:
		if err := ctx.Err(); err != nil {
			b.Release(n)
			return 0, err
		}
		return n, nil
	case <-ctx.Done():
		b.mu.Lock()
		removed := false
		for i, cur := range b.waiters {
			if cur == w {
				copy(b.waiters[i:], b.waiters[i+1:])
				b.waiters[len(b.waiters)-1] = nil
				b.waiters = b.waiters[:len(b.waiters)-1]
				removed = true
				break
			}
		}
		if removed {
			b.notifyLocked()
			b.mu.Unlock()
			return 0, ctx.Err()
		}
		// Another goroutine already granted our reservation while ctx expired;
		// hand the bytes back immediately so nothing leaks.
		b.avail = min(b.avail+n, b.maxCap)
		b.notifyLocked()
		b.mu.Unlock()
		return 0, ctx.Err()
	}
}

func (b *byteBudget) Release(n int64) {
	if b == nil || n <= 0 {
		return
	}
	b.mu.Lock()
	b.avail = min(b.avail+n, b.maxCap)
	b.notifyLocked()
	b.mu.Unlock()
}

func (b *byteBudget) notifyLocked() {
	for len(b.waiters) > 0 {
		head := b.waiters[0]
		if b.avail < head.need {
			break
		}
		b.avail -= head.need
		b.waiters[0] = nil
		b.waiters = b.waiters[1:]
		b.waiterGrants++
		close(head.ready)
	}
	if len(b.waiters) == 0 {
		b.waiters = nil
	}
}

// acceptsByteRanges reports whether the response header declares byte Range
// support ("Accept-Ranges: bytes").
func acceptsByteRanges(h http.Header) bool {
	for _, v := range h.Values("Accept-Ranges") {
		for _, token := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "bytes") {
				return true
			}
		}
	}
	return false
}

// shouldSegment reports whether an accepted transfer response can safely fan
// out concurrent Range requests for the remaining tail.
func (t *rangeTransfer) shouldSegment(resp *http.Response, offset, total, rangeEnd int64) bool {
	if t.segments == nil || t.segments.perTrack <= 1 {
		return false
	}
	if total <= 0 || offset < 0 || offset >= total {
		return false
	}
	if rangeEnd >= 0 && rangeEnd != total-1 {
		return false
	}
	remaining := total - offset
	if remaining < t.segments.minSize() {
		return false
	}
	if resp.StatusCode != http.StatusPartialContent && !acceptsByteRanges(resp.Header) {
		return false
	}
	// Require a strong validator so every Range worker can enforce If-Range and
	// detect representation changes before splicing bytes.
	if resumeValidator(t.meta) == "" {
		return false
	}
	return true
}

// segmentProgressTracker aggregates monotonic download progress across
// concurrent chunk readers without regressing on per-chunk retries.
// reportMu serializes invocations of report (trackRun.stageSetter / progressGate
// are single-writer by design) while keeping mu free during callback I/O.
type segmentProgressTracker struct {
	mu       sync.Mutex
	reportMu sync.Mutex
	done     int64
	total    int64
	perChunk []int64
	report   transferProgress
}

func newSegmentProgressTracker(offset, total int64, numChunks int, report transferProgress) *segmentProgressTracker {
	return &segmentProgressTracker{
		done:     offset,
		total:    total,
		perChunk: make([]int64, numChunks),
		report:   report,
	}
}

func (p *segmentProgressTracker) advance(idx int, chunkBytes int64) {
	if p == nil || p.report == nil || p.total <= 0 {
		return
	}
	p.mu.Lock()
	if chunkBytes <= p.perChunk[idx] {
		p.mu.Unlock()
		return
	}
	delta := chunkBytes - p.perChunk[idx]
	p.perChunk[idx] = chunkBytes
	p.done = min(p.done+delta, p.total)
	p.mu.Unlock()

	p.reportMu.Lock()
	p.mu.Lock()
	done := p.done
	p.mu.Unlock()
	p.report(done, p.total)
	p.reportMu.Unlock()
}

type segmentTransferStats struct {
	mu              sync.Mutex
	chunkRates      []float64
	chunkDurations  []time.Duration
	slowestChunkIdx int
	slowestChunkDur time.Duration
	chunkRetries    int
	hedgesStarted   int
	hedgesWon       int
	hedgesFailed    int
	peerIPs         []string
	peerIPSeen      map[string]struct{}
}

func newSegmentTransferStats() *segmentTransferStats {
	return &segmentTransferStats{
		slowestChunkIdx: -1,
		peerIPSeen:      make(map[string]struct{}),
	}
}

func (s *segmentTransferStats) recordChunkDone(idx int, size int64, dur time.Duration, hedged bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if dur > s.slowestChunkDur || s.slowestChunkIdx < 0 {
		s.slowestChunkDur = dur
		s.slowestChunkIdx = idx
	}
	if !hedged && size > 0 && dur > 0 {
		s.chunkRates = append(s.chunkRates, float64(size)/dur.Seconds())
		s.chunkDurations = append(s.chunkDurations, dur)
	}
	s.mu.Unlock()
}

func (s *segmentTransferStats) baseline() (medianRate float64, medianDur time.Duration, ok bool) {
	if s == nil {
		return 0, 0, false
	}
	s.mu.Lock()
	n := len(s.chunkRates)
	if n == 0 {
		s.mu.Unlock()
		return 0, 0, false
	}
	rates := append([]float64(nil), s.chunkRates...)
	durs := append([]time.Duration(nil), s.chunkDurations...)
	s.mu.Unlock()

	slices.Sort(rates)
	slices.Sort(durs)
	return rates[n/2], durs[n/2], true
}

func (s *segmentTransferStats) recordRetry() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.chunkRetries++
	s.mu.Unlock()
}

func (s *segmentTransferStats) recordHedgeStarted() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.hedgesStarted++
	s.mu.Unlock()
}

func (s *segmentTransferStats) recordHedgeWon() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.hedgesWon++
	s.mu.Unlock()
}

func (s *segmentTransferStats) recordHedgeFailed() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.hedgesFailed++
	s.mu.Unlock()
}

func (s *segmentTransferStats) recordPeerIP(ip string) {
	if s == nil {
		return
	}
	ip = normalizeIPString(ip)
	if ip == "" {
		return
	}
	s.mu.Lock()
	if _, exists := s.peerIPSeen[ip]; !exists && len(s.peerIPs) < 16 {
		s.peerIPSeen[ip] = struct{}{}
		s.peerIPs = append(s.peerIPs, ip)
	}
	s.mu.Unlock()
}

type rateSample struct {
	at    time.Time
	bytes int64
}

func rateOverWindow(samples []rateSample, now time.Time, window time.Duration, curBytes int64) (float64, bool) {
	for i := len(samples) - 1; i >= 0; i-- {
		dt := now.Sub(samples[i].at)
		if dt >= window {
			delta := curBytes - samples[i].bytes
			if delta < 0 {
				delta = 0
			}
			return float64(delta) / dt.Seconds(), true
		}
	}
	return 0, false
}

func shouldTriggerHedge(
	policy hedgePolicy,
	stats *segmentTransferStats,
	samples []rateSample,
	now, startedAt, lastData time.Time,
	got, want int64,
	isTailOrHead func() bool,
) bool {
	if policy.disabled || want <= 0 || got >= want {
		return false
	}
	rem := want - got
	age := now.Sub(startedAt)

	// Channel 1: relative straggler compared to completed sibling chunks on
	// this track. Never fires when every stream is running at a similar speed
	// on a genuinely slow network.
	if age >= policy.minAge && rem >= policy.minRemaining {
		if refRate, refDur, ok := stats.baseline(); ok && refRate > 0 {
			if winRate, haveWin := rateOverWindow(samples, now, policy.rateWindow, got); haveWin {
				if winRate < refRate*policy.slowRatio {
					minETA := max(policy.minETA, time.Duration(float64(refDur)*policy.etaMultiplier))
					if winRate <= 0 || float64(rem) > winRate*minETA.Seconds() {
						return true
					}
				}
			}
		}
	}

	// Channel 2: conservative tail / head-of-line safety net when a chunk has
	// gone silent or collapsed to extreme trickle while blocking completion or
	// pinning out-of-order chunks in memory.
	if isTailOrHead != nil && isTailOrHead() {
		if now.Sub(lastData) >= policy.silentGap {
			return true
		}
		if winRate, haveWin := rateOverWindow(samples, now, policy.trickleWindow, got); haveWin && winRate < policy.trickleMinRate {
			return true
		}
	}
	return false
}

type segmentHedgeEnv struct {
	policy       hedgePolicy
	stats        *segmentTransferStats
	suppress     *atomic.Bool
	acquireHedge func() (func(), bool)
	isTailOrHead func(idx int) bool
}

type rangeFetchResult struct {
	retryable  bool
	retryAfter time.Duration
	err        error
}

type hedgeFetchResult struct {
	split int64
	tail  []byte
	res   rangeFetchResult
}

// segmentRejectedError signals that a concurrent Range worker observed a 200 OK
// (server ignored Range or If-Range mismatched) or changed object validator.
// Unlike a transient network error, the caller must discard/restart cleanly
// without segmentation if the server does not honor Range.
type segmentRejectedError struct {
	disableSegmentation bool
	message             string
}

func (e *segmentRejectedError) Error() string { return e.message }

// readSegmented performs adaptive stream-to-range downloading:
//   - The already-open initial response stream writes chunk 0 (and any further
//     unclaimed leading chunks) directly into t.sink with zero extra buffering.
//   - Concurrent workers borrow extra connection slots from the shared pool and
//     fetch trailing chunks with Range + If-Range into bounded memory buffers.
//   - Once the initial stream reaches a chunk already claimed by a worker, it
//     closes cleanly, wakes a replacement worker (using this track's primary
//     connection slot), and switches to draining ready chunks into t.sink in
//     strict byte order so checkpoint fsync/resume invariants stay intact.
func (t *rangeTransfer) readSegmented(
	parentCtx context.Context,
	primaryCtx context.Context,
	cancelPrimary context.CancelCauseFunc,
	primaryBody io.ReadCloser,
	offset, total int64,
	primaryPeerIP string,
) (resumable bool, err error) {
	remaining := total - offset
	chunkSize := t.segments.chunkSizeFor(remaining)
	numChunks := int((remaining + chunkSize - 1) / chunkSize)
	if numChunks < 2 {
		return t.readBody(primaryCtx, cancelPrimary, primaryBody, total)
	}

	segStart := time.Now()
	stats := newSegmentTransferStats()
	stats.recordPeerIP(primaryPeerIP)

	var (
		pool   *segmentPool
		logger *slog.Logger
		policy hedgePolicy
	)
	if t.segments != nil {
		pool = t.segments.pool
		logger = t.segments.logger
		policy = t.segments.hedge.withDefaults()
	} else {
		policy = (hedgePolicy{}).withDefaults()
	}

	// Declared before wg.Wait defer (LIFO) so summary reads final stats after
	// all workers and hedge goroutines have exited.
	defer func() {
		if logger != nil && logger.Enabled(parentCtx, slog.LevelDebug) {
			stats.mu.Lock()
			slowestIdx := stats.slowestChunkIdx
			slowestMS := stats.slowestChunkDur.Milliseconds()
			retries := stats.chunkRetries
			hedgesStarted := stats.hedgesStarted
			hedgesWon := stats.hedgesWon
			hedgesFailed := stats.hedgesFailed
			ips := append([]string(nil), stats.peerIPs...)
			stats.mu.Unlock()
			logger.Debug("segmented transfer summary",
				"bytes", remaining,
				"chunks", numChunks,
				"chunk_bytes", chunkSize,
				"duration_ms", time.Since(segStart).Milliseconds(),
				"slowest_chunk_idx", slowestIdx,
				"slowest_chunk_ms", slowestMS,
				"chunk_retries", retries,
				"hedges_started", hedgesStarted,
				"hedges_won", hedgesWon,
				"hedges_failed", hedgesFailed,
				"peer_ips", ips,
				"err", err,
			)
		}
	}()

	chunkBounds := func(idx int) (start, end int64) {
		start = offset + int64(idx)*chunkSize
		end = min(start+chunkSize-1, total-1)
		return start, end
	}

	segCtx, segCancel := context.WithCancelCause(parentCtx)
	defer segCancel(nil)

	var (
		mu             sync.Mutex
		cond           = sync.NewCond(&mu)
		nextWrite      = 0
		claimed        = make([]bool, numChunks)
		nextClaim      = 1
		primaryDone    = false
		ready          = make(map[int][]byte)
		readyBudget    = make(map[int]int64)
		budgetCancels  = make(map[int]context.CancelFunc)
		fatalErr       error
		fatalResumable = true
	)
	claimed[0] = true

	maxWindow := max(t.segments.perTrack*2, 4)
	progress := newSegmentProgressTracker(offset, total, numChunks, t.onProgress)

	fallbackHedgeSem := limits.NewSemaphore(defaultMaxGlobalHedges)
	var suppressHedge atomic.Bool
	hedgeEnv := &segmentHedgeEnv{
		policy:   policy,
		stats:    stats,
		suppress: &suppressHedge,
		acquireHedge: func() (func(), bool) {
			if pool != nil && pool.hedgeConns != nil {
				return pool.hedgeConns.TryAcquire()
			}
			return fallbackHedgeSem.TryAcquire()
		},
		isTailOrHead: func(idx int) bool {
			mu.Lock()
			tail := nextClaim >= numChunks
			headBlocking := idx == nextWrite && len(ready) > 0
			mu.Unlock()
			return tail || headBlocking
		},
	}

	fail := func(err error, isResumable bool) {
		if err == nil {
			return
		}
		mu.Lock()
		if fatalErr == nil {
			fatalErr = err
			fatalResumable = isResumable
		} else if !isResumable {
			fatalResumable = false
		}
		cond.Broadcast()
		mu.Unlock()
		segCancel(err)
		cancelPrimary(err)
	}

	// Wake any goroutines blocked on cond.Wait if parentCtx/segCtx cancels.
	stopWatch := context.AfterFunc(segCtx, func() {
		mu.Lock()
		if fatalErr == nil {
			if cause := context.Cause(segCtx); cause != nil {
				fatalErr = cause
			} else {
				fatalErr = segCtx.Err()
			}
		}
		cond.Broadcast()
		mu.Unlock()
		cancelPrimary(context.Cause(segCtx))
	})
	defer stopWatch()

	// Ensure all worker goroutines exit and any unreleased memory budget bytes
	// are returned before readSegmented returns.
	var wg sync.WaitGroup
	defer func() {
		segCancel(nil)
		mu.Lock()
		cond.Broadcast()
		mu.Unlock()
		wg.Wait()
		mu.Lock()
		if pool != nil && pool.memBudget != nil {
			for idx, held := range readyBudget {
				if held > 0 {
					pool.memBudget.Release(held)
				}
				delete(readyBudget, idx)
			}
		}
		clear(ready)
		mu.Unlock()
	}()

	runWorker := func(needsExtraConn bool) {
		defer wg.Done()
		// carriedBudget holds a global memory budget reservation already granted
		// to this extra-connection worker by memBudget.Acquire while it
		// re-acquires an extraConns permit. Keeping the reservation instead of
		// releasing it before looping prevents a token-passing livelock when
		// multiple extra workers queue on a saturated global budget.
		var carriedBudget int64
		releaseCarried := func() {
			if carriedBudget > 0 && pool != nil && pool.memBudget != nil {
				pool.memBudget.Release(carriedBudget)
				carriedBudget = 0
			}
		}
		defer releaseCarried()

		for {
			if !needsExtraConn {
				mu.Lock()
				for !primaryDone && fatalErr == nil && nextClaim < numChunks {
					cond.Wait()
				}
				done := fatalErr != nil || nextClaim >= numChunks
				mu.Unlock()
				if done {
					return
				}
			} else {
				mu.Lock()
				if fatalErr != nil || nextClaim >= numChunks {
					mu.Unlock()
					releaseCarried()
					return
				}
				if nextClaim >= nextWrite+maxWindow {
					// Never hold global memory budget while sleeping on this
					// track's sliding window.
					if carriedBudget > 0 {
						mu.Unlock()
						releaseCarried()
						mu.Lock()
					}
					for fatalErr == nil && nextClaim < numChunks && nextClaim >= nextWrite+maxWindow {
						cond.Wait()
					}
					done := fatalErr != nil || nextClaim >= numChunks
					mu.Unlock()
					if done {
						return
					}
					continue
				}
				mu.Unlock()
			}

			var releaseConn func()
			if needsExtraConn && pool != nil && pool.extraConns != nil {
				var acqErr error
				releaseConn, acqErr = pool.extraConns.Acquire(segCtx)
				if acqErr != nil {
					releaseCarried()
					return
				}
			}

			// Claim the next chunk only while within the track's sliding window
			// and (for extra-connection workers) only when global memory budget
			// has room. If either backpressure limit is full, release the shared
			// extra connection first so other tracks can use it rather than
			// holding an idle slot or forcing the primary stream to hand off.
			// Lock/wait order is acyclic: no goroutine holding extraConns ever
			// blocks on memBudget (TryAcquire only; release extraConns before
			// blocking on memBudget.Acquire), so holding carriedBudget while
			// waiting on extraConns cannot deadlock.
			mu.Lock()
			if fatalErr != nil || nextClaim >= numChunks {
				mu.Unlock()
				if releaseConn != nil {
					releaseConn()
				}
				releaseCarried()
				return
			}
			if nextClaim >= nextWrite+maxWindow {
				mu.Unlock()
				if releaseConn != nil {
					releaseConn()
				}
				releaseCarried()
				mu.Lock()
				for fatalErr == nil && nextClaim < numChunks && nextClaim >= nextWrite+maxWindow {
					cond.Wait()
				}
				mu.Unlock()
				continue
			}
			probeStart, probeEnd := chunkBounds(nextClaim)
			probeLen := probeEnd - probeStart + 1
			probeIsHead := nextClaim == nextWrite
			var budgetHeld int64
			var excessBudget int64
			if needsExtraConn && pool != nil && pool.memBudget != nil {
				if probeIsHead {
					// Head-of-line chunks bypass global memory budget so no track
					// can deadlock behind buffered ahead chunks.
					excessBudget = carriedBudget
					carriedBudget = 0
				} else {
					needBudget := min(probeLen, pool.memBudget.maxCap)
					switch {
					case carriedBudget == 0:
						held, ok := pool.memBudget.TryAcquire(probeLen)
						if !ok {
							// Release the extra connection before blocking on global
							// memory budget so other tracks can use the connection slot.
							mu.Unlock()
							if releaseConn != nil {
								releaseConn()
							}
							waitHeld, acqErr := pool.memBudget.Acquire(segCtx, probeLen)
							if acqErr != nil {
								return
							}
							carriedBudget = waitHeld
							continue
						}
						budgetHeld = held
					case carriedBudget >= needBudget:
						budgetHeld = needBudget
						excessBudget = carriedBudget - needBudget
						carriedBudget = 0
					default:
						shortfall := needBudget - carriedBudget
						more, ok := pool.memBudget.TryAcquire(shortfall)
						if !ok {
							mu.Unlock()
							if releaseConn != nil {
								releaseConn()
							}
							releaseCarried()
							waitHeld, acqErr := pool.memBudget.Acquire(segCtx, probeLen)
							if acqErr != nil {
								return
							}
							carriedBudget = waitHeld
							continue
						}
						budgetHeld = carriedBudget + more
						carriedBudget = 0
					}
				}
			}
			idx := nextClaim
			claimed[idx] = true
			nextClaim++
			isHead := idx == nextWrite
			mu.Unlock()
			if excessBudget > 0 && pool != nil && pool.memBudget != nil {
				pool.memBudget.Release(excessBudget)
			}

			start, end := chunkBounds(idx)
			expectedLen := end - start + 1

			// Primary-slot replacement worker acquires global memory budget when
			// claiming a non-head chunk; if nextWrite reaches idx while waiting,
			// the writer cancels waitCtx and promotes it to budget-exempt head.
			if !needsExtraConn && !isHead && pool != nil && pool.memBudget != nil {
				waitCtx, cancelWait := context.WithCancel(segCtx)
				mu.Lock()
				if idx == nextWrite {
					isHead = true
				} else {
					budgetCancels[idx] = cancelWait
				}
				mu.Unlock()
				if !isHead {
					held, acqErr := pool.memBudget.Acquire(waitCtx, expectedLen)
					mu.Lock()
					delete(budgetCancels, idx)
					promoted := idx == nextWrite
					mu.Unlock()
					cancelWait()
					if acqErr != nil {
						if !promoted || segCtx.Err() != nil {
							return
						}
						budgetHeld = 0
					} else {
						budgetHeld = held
					}
				} else {
					cancelWait()
				}
			}

			chunkStart := time.Now()
			data, hedgedWin, fetchErr := t.fetchSegmentWithRetry(segCtx, idx, start, end, total, hedgeEnv, func(n int64) {
				progress.advance(idx, n)
			})
			if releaseConn != nil {
				releaseConn()
			}
			if fetchErr != nil {
				if budgetHeld > 0 && pool != nil && pool.memBudget != nil {
					pool.memBudget.Release(budgetHeld)
				}
				if segCtx.Err() == nil {
					fail(fetchErr, true)
				}
				return
			}
			stats.recordChunkDone(idx, expectedLen, time.Since(chunkStart), hedgedWin)

			mu.Lock()
			if fatalErr != nil {
				mu.Unlock()
				if budgetHeld > 0 && pool != nil && pool.memBudget != nil {
					pool.memBudget.Release(budgetHeld)
				}
				return
			}
			ready[idx] = data
			if budgetHeld > 0 {
				readyBudget[idx] = budgetHeld
			}
			cond.Broadcast()
			mu.Unlock()
		}
	}

	// Launch perTrack-1 extra-slot workers immediately, plus 1 primary-slot
	// replacement worker that activates as soon as the primary stream hands off.
	extraWorkers := min(t.segments.perTrack-1, numChunks-1)
	for range extraWorkers {
		wg.Add(1)
		go runWorker(true)
	}
	wg.Add(1)
	go runWorker(false)

	// Phase 1: stream leading unclaimed chunks directly from primaryBody into
	// t.sink without intermediate chunk buffering. Align the per-chunk stall
	// watchdog with maxSegmentStallTimeout (30s) since Phase 1 reads bounded
	// chunks rather than an unsegmented whole track.
	primaryStall := t.stall
	if primaryStall > maxSegmentStallTimeout {
		primaryStall = maxSegmentStallTimeout
	}
	var stallTimer *time.Timer
	var resetInterval time.Duration
	var lastReset time.Time
	if primaryStall > 0 {
		stallTimer = time.AfterFunc(primaryStall, func() { cancelPrimary(errTransferStalled) })
		resetInterval = min(primaryStall/4, time.Second)
		lastReset = time.Now()
	}
	stopPrimaryStall := func() {
		if stallTimer != nil {
			stallTimer.Stop()
		}
	}

	buf := make([]byte, transferBufferBytes)
	primaryIdx := 0
	reachedEOF := false
	for {
		start, end := chunkBounds(primaryIdx)
		want := end - start + 1
		chunkStart := time.Now()
		var got int64
		var written atomic.Int64
		var lastData atomic.Int64
		lastData.Store(chunkStart.UnixNano())

		var primaryHedge *chunkHedgeHandle
		if !policy.disabled {
			pIdx := primaryIdx
			primaryHedge = t.startChunkHedgeWatcher(
				segCtx, pIdx, start, end, total, hedgeEnv,
				&written, &lastData,
				func() string { return primaryPeerIP },
				func(n int64) { progress.advance(pIdx, n) },
				func(hr hedgeFetchResult) {
					if hr.res.err == nil {
						cancelPrimary(errHedgeSuperseded)
					} else if errors.As(hr.res.err, new(*segmentRejectedError)) {
						cancelPrimary(hr.res.err)
					}
				},
			)
		}

		primaryHedgedWin := false
		for got < want {
			toRead := int64(len(buf))
			if rem := want - got; rem < toRead {
				toRead = rem
			}
			n, readErr := primaryBody.Read(buf[:toRead])
			if n > 0 {
				now := time.Now()
				if stallTimer != nil && (resetInterval <= 0 || now.Sub(lastReset) >= resetInterval) {
					stallTimer.Reset(primaryStall)
					lastReset = now
				}
				if _, wErr := t.sink.Write(buf[:n]); wErr != nil {
					if primaryHedge != nil {
						primaryHedge.stopAndCancel(errHedgeCanceled)
						primaryHedge.wait()
					}
					stopPrimaryStall()
					fail(wErr, false)
					return false, wErr
				}
				got += int64(n)
				written.Store(got)
				lastData.Store(now.UnixNano())
				progress.advance(primaryIdx, got)
			}
			if readErr == io.EOF {
				reachedEOF = true
				if got < want {
					if primaryHedge != nil && primaryHedge.stopNoCancel() {
						primaryHedge.wait()
						if hr, ok := <-primaryHedge.resCh; ok {
							if hr.res.err == nil {
								stats.recordHedgeWon()
								if remOff := got - hr.split; remOff < int64(len(hr.tail)) {
									if _, wErr := t.sink.Write(hr.tail[remOff:]); wErr != nil {
										stopPrimaryStall()
										fail(wErr, false)
										return false, wErr
									}
								}
								progress.advance(primaryIdx, want)
								primaryHedgedWin = true
								break
							}
							if errors.As(hr.res.err, new(*segmentRejectedError)) {
								stopPrimaryStall()
								fail(hr.res.err, true)
								return true, hr.res.err
							}
						}
					} else if primaryHedge != nil {
						primaryHedge.wait()
					}
					stopPrimaryStall()
					truncErr := fmt.Errorf("download %s ended at %d of %d bytes", t.uri, offset+int64(primaryIdx)*chunkSize+got, total)
					fail(truncErr, true)
					return true, truncErr
				}
				break
			}
			if readErr != nil {
				if primaryHedge != nil {
					if segCtx.Err() == nil && primaryHedge.stopNoCancel() {
						primaryHedge.wait()
						if hr, ok := <-primaryHedge.resCh; ok {
							if hr.res.err == nil {
								stats.recordHedgeWon()
								if remOff := got - hr.split; remOff < int64(len(hr.tail)) {
									if _, wErr := t.sink.Write(hr.tail[remOff:]); wErr != nil {
										stopPrimaryStall()
										fail(wErr, false)
										return false, wErr
									}
								}
								progress.advance(primaryIdx, want)
								primaryHedgedWin = true
								break
							}
							if errors.As(hr.res.err, new(*segmentRejectedError)) {
								stopPrimaryStall()
								fail(hr.res.err, true)
								return true, hr.res.err
							}
						}
					} else {
						primaryHedge.stopAndCancel(errHedgeCanceled)
						primaryHedge.wait()
					}
				}
				stopPrimaryStall()
				if errors.Is(context.Cause(primaryCtx), errTransferStalled) {
					stallErr := fmt.Errorf("download %s stalled: no data for %s: %w", t.uri, primaryStall, errTransferStalled)
					fail(stallErr, true)
					return true, stallErr
				}
				// If a background worker already failed and cancelled primaryCtx,
				// report that worker's root cause instead of the secondary cancel.
				mu.Lock()
				existing := fatalErr
				existingResumable := fatalResumable
				mu.Unlock()
				if existing != nil {
					return existingResumable, existing
				}
				fail(readErr, true)
				return true, readErr
			}
		}

		if primaryHedge != nil {
			primaryHedge.stopAndCancel(errHedgeCanceled)
			primaryHedge.wait()
		}
		stats.recordChunkDone(primaryIdx, want, time.Since(chunkStart), primaryHedgedWin)

		mu.Lock()
		nextWrite = primaryIdx + 1
		if cw, ok := budgetCancels[nextWrite]; ok {
			cw()
		}
		cond.Broadcast()
		if nextWrite >= numChunks {
			primaryDone = true
			mu.Unlock()
			stopPrimaryStall()
			if !reachedEOF && !primaryHedgedWin && primaryCtx.Err() == nil {
				// Confirm EOF so HTTP/1.1 keep-alive can reuse the connection.
				var extra [1]byte
				if n, rErr := primaryBody.Read(extra[:]); n > 0 {
					overErr := fmt.Errorf("download %s returned more than %d bytes", t.uri, total)
					fail(overErr, true)
					return true, overErr
				} else if rErr != nil && rErr != io.EOF {
					fail(rErr, true)
					return true, rErr
				}
			}
			segCancel(nil)
			return true, nil
		}
		if fatalErr == nil && !primaryHedgedWin && primaryCtx.Err() == nil && !claimed[nextWrite] {
			claimed[nextWrite] = true
			if nextClaim <= nextWrite {
				nextClaim = nextWrite + 1
			}
			primaryIdx = nextWrite
			mu.Unlock()
			continue
		}
		primaryDone = true
		cond.Broadcast()
		mu.Unlock()
		break
	}
	stopPrimaryStall()
	_ = primaryBody.Close()

	// Phase 2: drain completed trailing chunks into t.sink in strict byte order.
	for {
		mu.Lock()
		for fatalErr == nil && nextWrite < numChunks && ready[nextWrite] == nil {
			cond.Wait()
		}
		if fatalErr != nil {
			err := fatalErr
			res := fatalResumable
			mu.Unlock()
			return res, err
		}
		if nextWrite >= numChunks {
			mu.Unlock()
			return true, nil
		}
		idx := nextWrite
		data := ready[idx]
		held := readyBudget[idx]
		delete(ready, idx)
		delete(readyBudget, idx)
		mu.Unlock()

		if _, wErr := t.sink.Write(data); wErr != nil {
			if held > 0 && pool != nil && pool.memBudget != nil {
				pool.memBudget.Release(held)
			}
			fail(wErr, false)
			return false, wErr
		}
		if held > 0 && pool != nil && pool.memBudget != nil {
			pool.memBudget.Release(held)
		}

		mu.Lock()
		nextWrite = idx + 1
		if cw, ok := budgetCancels[nextWrite]; ok {
			cw()
		}
		cond.Broadcast()
		mu.Unlock()
	}
}

type chunkHedgeHandle struct {
	mu      sync.Mutex
	stopped bool
	started bool
	cancel  context.CancelCauseFunc
	stopCh  chan struct{}
	done    chan struct{}
	resCh   chan hedgeFetchResult
}

func (h *chunkHedgeHandle) stopAndCancel(cause error) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if !h.stopped {
		h.stopped = true
		close(h.stopCh)
	}
	cancel := h.cancel
	h.mu.Unlock()
	if cancel != nil {
		cancel(cause)
	}
}

func (h *chunkHedgeHandle) stopNoCancel() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	if !h.stopped {
		h.stopped = true
		close(h.stopCh)
	}
	running := h.started
	h.mu.Unlock()
	return running
}

func (h *chunkHedgeHandle) wait() {
	if h == nil {
		return
	}
	<-h.done
}

// startChunkHedgeWatcher monitors one active chunk transfer and launches at
// most one non-destructive speculative Range request for the remaining bytes
// [start+split, end] when shouldTriggerHedge fires.
func (t *rangeTransfer) startChunkHedgeWatcher(
	ctx context.Context,
	idx int,
	start, end, total int64,
	env *segmentHedgeEnv,
	bytesRead *atomic.Int64,
	lastDataUnixNano *atomic.Int64,
	origPeerIP func() string,
	onChunkProgress func(int64),
	onResult func(hedgeFetchResult),
) *chunkHedgeHandle {
	h := &chunkHedgeHandle{
		stopCh: make(chan struct{}),
		done:   make(chan struct{}),
		resCh:  make(chan hedgeFetchResult, 1),
	}
	policy := env.policy
	want := end - start + 1
	startedAt := time.Now()
	maxKeep := max(policy.rateWindow, policy.trickleWindow) + 2*policy.pollInterval

	go func() {
		defer close(h.done)
		defer close(h.resCh)

		samples := []rateSample{{at: startedAt, bytes: bytesRead.Load()}}
		ticker := time.NewTicker(policy.pollInterval)
		defer ticker.Stop()

		var (
			releaseHedge func()
			split        int64
		)
		for {
			select {
			case <-h.stopCh:
				return
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				got := bytesRead.Load()
				if got >= want {
					return
				}
				samples = append(samples, rateSample{at: now, bytes: got})
				cutoff := now.Add(-maxKeep)
				trim := 0
				for trim+1 < len(samples) && samples[trim+1].at.Before(cutoff) {
					trim++
				}
				if trim > 0 {
					samples = samples[trim:]
				}

				if env.suppress != nil && env.suppress.Load() {
					continue
				}
				lastData := time.Unix(0, lastDataUnixNano.Load())
				isTailOrHead := func() bool {
					return env.isTailOrHead != nil && env.isTailOrHead(idx)
				}
				if !shouldTriggerHedge(policy, env.stats, samples, now, startedAt, lastData, got, want, isTailOrHead) {
					continue
				}
				rel, ok := env.acquireHedge()
				if !ok {
					continue
				}
				split = bytesRead.Load()
				if split >= want {
					rel()
					return
				}
				releaseHedge = rel
				goto launch
			}
		}

	launch:
		defer releaseHedge()
		hedgeCtx, cancelHedge := context.WithCancelCause(ctx)
		defer cancelHedge(nil)

		h.mu.Lock()
		if h.stopped {
			h.mu.Unlock()
			return
		}
		h.started = true
		h.cancel = cancelHedge
		h.mu.Unlock()

		env.stats.recordHedgeStarted()
		avoidIP := ""
		if origPeerIP != nil {
			avoidIP = origPeerIP()
		}
		tail := make([]byte, want-split)
		res := t.fetchRangeSlice(
			withHedgeDial(hedgeCtx, avoidIP),
			start+split, end, total, tail,
			func(n int64) {
				if onChunkProgress != nil {
					onChunkProgress(split + n)
				}
			},
			env.stats.recordPeerIP,
			func() {
				if env.suppress != nil {
					env.suppress.Store(true)
				}
			},
		)
		if res.err != nil && hedgeCtx.Err() == nil {
			env.stats.recordHedgeFailed()
		}
		hr := hedgeFetchResult{split: split, tail: tail, res: res}
		h.resCh <- hr
		if onResult != nil {
			h.mu.Lock()
			stopped := h.stopped
			h.mu.Unlock()
			if !stopped {
				onResult(hr)
			}
		}
	}()

	return h
}

func (t *rangeTransfer) fetchSegmentWithRetry(
	ctx context.Context,
	idx int,
	start, end, total int64,
	env *segmentHedgeEnv,
	onChunkProgress func(int64),
) ([]byte, bool, error) {
	var lastErr error
	for attempt := 0; attempt <= segmentMaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if attempt > 0 && env != nil {
			env.stats.recordRetry()
		}
		data, hedgedWin, retryable, retryAfter, err := t.fetchSegmentOnce(ctx, idx, start, end, total, env, onChunkProgress)
		if err == nil {
			return data, hedgedWin, nil
		}
		lastErr = err
		if !retryable || attempt == segmentMaxRetries || ctx.Err() != nil {
			return nil, false, err
		}
		backoff := segmentRetryBackoff
		if t.segments != nil && t.segments.retryBackoff != nil {
			backoff = t.segments.retryBackoff
		}
		delay := backoff(attempt, retryAfter)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return nil, false, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, false, lastErr
}

func segmentRetryBackoff(attempt int, retryAfter time.Duration) time.Duration {
	base := 250 * time.Millisecond * time.Duration(1<<min(attempt, 3))
	jitter := time.Duration(rand.Int64N(int64(base/2) + 1))
	delay := base + jitter
	if retryAfter > delay {
		delay = min(retryAfter, 10*time.Second)
	}
	return delay
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if secs, err := strconv.Atoi(value); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		if d := time.Until(when); d > 0 {
			return d
		}
	}
	return 0
}

func (t *rangeTransfer) fetchSegmentOnce(
	ctx context.Context,
	idx int,
	start, end, total int64,
	env *segmentHedgeEnv,
	onChunkProgress func(int64),
) (data []byte, hedgedWin bool, retryable bool, retryAfter time.Duration, err error) {
	expectedLen := end - start + 1
	buf := make([]byte, expectedLen)

	var stats *segmentTransferStats
	var suppress *atomic.Bool
	if env != nil {
		stats = env.stats
		suppress = env.suppress
	}
	onBackpressure := func() {
		if suppress != nil {
			suppress.Store(true)
		}
	}

	if env == nil || env.policy.disabled {
		res := t.fetchRangeSlice(ctx, start, end, total, buf, onChunkProgress, stats.recordPeerIP, onBackpressure)
		if res.err != nil {
			return nil, false, res.retryable, res.retryAfter, res.err
		}
		return buf, false, false, 0, nil
	}

	origCtx, cancelOrig := context.WithCancelCause(ctx)
	defer cancelOrig(nil)

	var (
		origGot    atomic.Int64
		lastData   atomic.Int64
		origPeerIP atomic.Pointer[string]
	)
	lastData.Store(time.Now().UnixNano())

	origDone := make(chan rangeFetchResult, 1)
	go func() {
		res := t.fetchRangeSlice(
			origCtx, start, end, total, buf,
			func(n int64) {
				origGot.Store(n)
				lastData.Store(time.Now().UnixNano())
				if onChunkProgress != nil {
					onChunkProgress(n)
				}
			},
			func(ip string) {
				if ip != "" {
					ipCopy := ip
					origPeerIP.Store(&ipCopy)
				}
				stats.recordPeerIP(ip)
			},
			onBackpressure,
		)
		origDone <- res
	}()

	hedge := t.startChunkHedgeWatcher(
		ctx, idx, start, end, total, env,
		&origGot, &lastData,
		func() string { return loadAtomicString(&origPeerIP) },
		onChunkProgress,
		nil,
	)

	hedgeCh := hedge.resCh
	for {
		select {
		case origRes := <-origDone:
			if origRes.err == nil {
				hedge.stopAndCancel(errHedgeCanceled)
				hedge.wait()
				return buf, false, false, 0, nil
			}
			// If orig failed transiently while a hedge is already in flight,
			// let the hedge finish the remaining tail before falling back to a
			// full chunk retry.
			if ctx.Err() == nil && !errors.As(origRes.err, new(*segmentRejectedError)) && hedgeCh != nil && hedge.stopNoCancel() {
				hr, ok := <-hedgeCh
				hedge.wait()
				if ok && hr.res.err == nil {
					stats.recordHedgeWon()
					copy(buf[hr.split:], hr.tail)
					if onChunkProgress != nil {
						onChunkProgress(expectedLen)
					}
					return buf, true, false, 0, nil
				}
				if ok && errors.As(hr.res.err, new(*segmentRejectedError)) {
					return nil, false, false, 0, hr.res.err
				}
				return nil, false, origRes.retryable, origRes.retryAfter, origRes.err
			}
			hedge.stopAndCancel(errHedgeCanceled)
			hedge.wait()
			return nil, false, origRes.retryable, origRes.retryAfter, origRes.err

		case hr, ok := <-hedgeCh:
			if !ok {
				hedgeCh = nil
				continue
			}
			if hr.res.err == nil {
				stats.recordHedgeWon()
				cancelOrig(errHedgeSuperseded)
				<-origDone
				hedge.wait()
				copy(buf[hr.split:], hr.tail)
				if onChunkProgress != nil {
					onChunkProgress(expectedLen)
				}
				return buf, true, false, 0, nil
			}
			if errors.As(hr.res.err, new(*segmentRejectedError)) {
				cancelOrig(hr.res.err)
				<-origDone
				hedge.wait()
				return nil, false, false, 0, hr.res.err
			}
			// Transient hedge failure leaves the original stream undisturbed.
			hedgeCh = nil
		}
	}
}

func (t *rangeTransfer) fetchRangeSlice(
	ctx context.Context,
	start, end, total int64,
	buf []byte,
	onBytes func(int64),
	onPeerIP func(string),
	onBackpressure func(),
) rangeFetchResult {
	expectedLen := end - start + 1
	reqCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, t.uri, nil)
	if err != nil {
		return rangeFetchResult{err: err}
	}
	if onPeerIP != nil {
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				if info.Conn != nil && info.Conn.RemoteAddr() != nil {
					if ip := remoteAddrIP(info.Conn.RemoteAddr().String()); ip != "" {
						onPeerIP(ip)
					}
				}
			},
		}))
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	if validator := resumeValidator(t.meta); validator != "" {
		req.Header.Set("If-Range", validator)
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return rangeFetchResult{retryable: ctx.Err() == nil, err: err}
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusPartialContent:
		rStart, rEnd, rTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || rStart != start || rEnd != end || rTotal != total ||
			(resp.ContentLength >= 0 && resp.ContentLength != expectedLen) {
			drainResponseBody(resp.Body)
			return rangeFetchResult{
				err: &segmentRejectedError{
					disableSegmentation: true,
					message:             fmt.Sprintf("download %s returned invalid segment Content-Range %q (want bytes %d-%d/%d)", t.uri, resp.Header.Get("Content-Range"), start, end, total),
				},
			}
		}
		if resumeObjectChanged(t.meta, resp.Header) {
			drainResponseBody(resp.Body)
			return rangeFetchResult{
				err: &segmentRejectedError{
					disableSegmentation: false,
					message:             fmt.Sprintf("download %s representation changed during segmented transfer", t.uri),
				},
			}
		}
	case http.StatusOK:
		// Server either ignored Range or If-Range detected an object change.
		// Restart cleanly and disable segmentation when the validator did not change.
		changed := resumeObjectChanged(t.meta, resp.Header)
		return rangeFetchResult{
			err: &segmentRejectedError{
				disableSegmentation: !changed,
				message:             fmt.Sprintf("download %s returned 200 OK for segment range bytes=%d-%d", t.uri, start, end),
			},
		}
	case http.StatusTooManyRequests, http.StatusRequestTimeout,
		http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) && onBackpressure != nil {
			onBackpressure()
		}
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		drainResponseBody(resp.Body)
		return rangeFetchResult{
			retryable:  true,
			retryAfter: retryAfter,
			err:        fmt.Errorf("download %s segment %d-%d failed: %s", t.uri, start, end, resp.Status),
		}
	default:
		drainResponseBody(resp.Body)
		return rangeFetchResult{
			err: fmt.Errorf("download %s segment %d-%d failed: %s", t.uri, start, end, resp.Status),
		}
	}

	chunkStall := t.stall
	if chunkStall > maxSegmentStallTimeout {
		chunkStall = maxSegmentStallTimeout
	}
	var stallTimer *time.Timer
	var resetInterval time.Duration
	var lastReset time.Time
	if chunkStall > 0 {
		stallTimer = time.AfterFunc(chunkStall, func() { cancel(errTransferStalled) })
		defer stallTimer.Stop()
		resetInterval = min(chunkStall/4, time.Second)
		lastReset = time.Now()
	}

	var got int64
	for got < expectedLen {
		readLimit := min(got+transferBufferBytes, expectedLen)
		n, readErr := resp.Body.Read(buf[got:readLimit])
		if n > 0 {
			if stallTimer != nil {
				if now := time.Now(); resetInterval <= 0 || now.Sub(lastReset) >= resetInterval {
					stallTimer.Reset(chunkStall)
					lastReset = now
				}
			}
			got += int64(n)
			if onBytes != nil {
				onBytes(got)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if errors.Is(context.Cause(reqCtx), errTransferStalled) {
				return rangeFetchResult{
					retryable: true,
					err:       fmt.Errorf("download %s segment %d-%d stalled: no data for %s: %w", t.uri, start, end, chunkStall, errTransferStalled),
				}
			}
			return rangeFetchResult{retryable: ctx.Err() == nil, err: readErr}
		}
	}
	if got != expectedLen {
		return rangeFetchResult{
			retryable: true,
			err:       fmt.Errorf("download %s segment %d-%d truncated at %d of %d bytes", t.uri, start, end, got, expectedLen),
		}
	}
	// Drain EOF so the HTTP/1.1 keep-alive connection returns cleanly to the pool.
	var extra [1]byte
	if n, rErr := resp.Body.Read(extra[:]); n > 0 {
		return rangeFetchResult{
			retryable: true,
			err:       fmt.Errorf("download %s segment %d-%d returned extra bytes past %d", t.uri, start, end, expectedLen),
		}
	} else if rErr != nil && rErr != io.EOF {
		return rangeFetchResult{retryable: true, err: rErr}
	}
	return rangeFetchResult{}
}
