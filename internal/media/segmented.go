package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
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
)

// segmentPool holds process-wide backpressure limits shared across every
// segmented track transfer: extra Range connections beyond each track's primary
// connection and total out-of-order memory buffer bytes.
type segmentPool struct {
	extraConns *limits.Semaphore
	memBudget  *byteBudget
}

func newSegmentPool(maxParallel int) *segmentPool {
	if maxParallel < 1 {
		maxParallel = 1
	}
	extra := min(max(maxParallel*2, defaultPerTrackSegments-1), defaultMaxGlobalExtraConns)
	return &segmentPool{
		extraConns: limits.NewSemaphore(extra),
		memBudget:  newByteBudget(defaultGlobalSegmentBudget),
	}
}

// segmentConfig controls single-track concurrent Range downloading. A nil
// config or PerTrack <= 1 disables segmentation.
type segmentConfig struct {
	perTrack   int
	minBytes   int64
	chunkBytes int64 // 0 selects chunk size adaptively by remaining bytes
	pool       *segmentPool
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
	mu      sync.Mutex
	avail   int64
	maxCap  int64
	waiters []*budgetWaiter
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
		return n, nil
	case <-ctx.Done():
		b.mu.Lock()
		removed := false
		for i, cur := range b.waiters {
			if cur == w {
				b.waiters = append(b.waiters[:i], b.waiters[i+1:]...)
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
		b.avail += n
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
		b.waiters = b.waiters[1:]
		close(head.ready)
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
type segmentProgressTracker struct {
	mu       sync.Mutex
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
	if chunkBytes > p.perChunk[idx] {
		delta := chunkBytes - p.perChunk[idx]
		p.perChunk[idx] = chunkBytes
		p.done = min(p.done+delta, p.total)
		done := p.done
		p.mu.Unlock()
		p.report(done, p.total)
		return
	}
	p.mu.Unlock()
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
) (resumable bool, err error) {
	remaining := total - offset
	chunkSize := t.segments.chunkSizeFor(remaining)
	numChunks := int((remaining + chunkSize - 1) / chunkSize)
	if numChunks < 2 {
		return t.readBody(primaryCtx, cancelPrimary, primaryBody, total)
	}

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

	var pool *segmentPool
	if t.segments != nil {
		pool = t.segments.pool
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
				done := fatalErr != nil || nextClaim >= numChunks
				mu.Unlock()
				if done {
					return
				}
			}

			var releaseConn func()
			if needsExtraConn && pool != nil && pool.extraConns != nil {
				var acqErr error
				releaseConn, acqErr = pool.extraConns.Acquire(segCtx)
				if acqErr != nil {
					return
				}
			}

			// Claim the next chunk only while within the track's sliding window
			// and (for extra-connection workers) only when global memory budget
			// has room. If either backpressure limit is full, release the shared
			// extra connection first so other tracks can use it rather than
			// holding an idle slot or forcing the primary stream to hand off.
			mu.Lock()
			if fatalErr != nil || nextClaim >= numChunks {
				mu.Unlock()
				if releaseConn != nil {
					releaseConn()
				}
				return
			}
			if nextClaim >= nextWrite+maxWindow {
				if releaseConn != nil {
					mu.Unlock()
					releaseConn()
					mu.Lock()
				}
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
			if needsExtraConn && !probeIsHead && pool != nil && pool.memBudget != nil {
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
					// Hand back the probed reservation and loop so we acquire
					// extraConns before claiming a chunk cleanly.
					pool.memBudget.Release(waitHeld)
					continue
				}
				budgetHeld = held
			}
			idx := nextClaim
			claimed[idx] = true
			nextClaim++
			isHead := idx == nextWrite
			mu.Unlock()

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

			data, fetchErr := t.fetchSegmentWithRetry(segCtx, start, end, total, func(n int64) {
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
	// t.sink without intermediate chunk buffering.
	var stallTimer *time.Timer
	var resetInterval time.Duration
	var lastReset time.Time
	if t.stall > 0 {
		stallTimer = time.AfterFunc(t.stall, func() { cancelPrimary(errTransferStalled) })
		resetInterval = min(t.stall/4, time.Second)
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
		var got int64
		for got < want {
			toRead := int64(len(buf))
			if rem := want - got; rem < toRead {
				toRead = rem
			}
			n, readErr := primaryBody.Read(buf[:toRead])
			if n > 0 {
				if stallTimer != nil {
					if now := time.Now(); resetInterval <= 0 || now.Sub(lastReset) >= resetInterval {
						stallTimer.Reset(t.stall)
						lastReset = now
					}
				}
				if _, wErr := t.sink.Write(buf[:n]); wErr != nil {
					stopPrimaryStall()
					fail(wErr, false)
					return false, wErr
				}
				got += int64(n)
				progress.advance(primaryIdx, got)
			}
			if readErr == io.EOF {
				reachedEOF = true
				if got < want {
					stopPrimaryStall()
					truncErr := fmt.Errorf("download %s ended at %d of %d bytes", t.uri, offset+int64(primaryIdx)*chunkSize+got, total)
					fail(truncErr, true)
					return true, truncErr
				}
				break
			}
			if readErr != nil {
				stopPrimaryStall()
				if errors.Is(context.Cause(primaryCtx), errTransferStalled) {
					stallErr := fmt.Errorf("download %s stalled: no data for %s: %w", t.uri, t.stall, errTransferStalled)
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
			if !reachedEOF {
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
		if fatalErr == nil && !claimed[nextWrite] {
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

func (t *rangeTransfer) fetchSegmentWithRetry(
	ctx context.Context,
	start, end, total int64,
	onChunkProgress func(int64),
) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt <= segmentMaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, retryable, retryAfter, err := t.fetchSegmentOnce(ctx, start, end, total, onChunkProgress)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if !retryable || attempt == segmentMaxRetries || ctx.Err() != nil {
			return nil, err
		}
		delay := segmentRetryBackoff(attempt, retryAfter)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, lastErr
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
	start, end, total int64,
	onChunkProgress func(int64),
) (data []byte, retryable bool, retryAfter time.Duration, err error) {
	expectedLen := end - start + 1
	reqCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, t.uri, nil)
	if err != nil {
		return nil, false, 0, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	if validator := resumeValidator(t.meta); validator != "" {
		req.Header.Set("If-Range", validator)
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, ctx.Err() == nil, 0, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusPartialContent:
		rStart, rEnd, rTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || rStart != start || rEnd != end || rTotal != total ||
			(resp.ContentLength >= 0 && resp.ContentLength != expectedLen) {
			drainResponseBody(resp.Body)
			return nil, false, 0, &segmentRejectedError{
				disableSegmentation: true,
				message:             fmt.Sprintf("download %s returned invalid segment Content-Range %q (want bytes %d-%d/%d)", t.uri, resp.Header.Get("Content-Range"), start, end, total),
			}
		}
		if resumeObjectChanged(t.meta, resp.Header) {
			drainResponseBody(resp.Body)
			return nil, false, 0, &segmentRejectedError{
				disableSegmentation: false,
				message:             fmt.Sprintf("download %s representation changed during segmented transfer", t.uri),
			}
		}
	case http.StatusOK:
		// Server either ignored Range or If-Range detected an object change.
		// Restart cleanly and disable segmentation when the validator did not change.
		changed := resumeObjectChanged(t.meta, resp.Header)
		return nil, false, 0, &segmentRejectedError{
			disableSegmentation: !changed,
			message:             fmt.Sprintf("download %s returned 200 OK for segment range bytes=%d-%d", t.uri, start, end),
		}
	case http.StatusTooManyRequests, http.StatusRequestTimeout,
		http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
		drainResponseBody(resp.Body)
		return nil, true, retryAfter, fmt.Errorf("download %s segment %d-%d failed: %s", t.uri, start, end, resp.Status)
	default:
		drainResponseBody(resp.Body)
		return nil, false, 0, fmt.Errorf("download %s segment %d-%d failed: %s", t.uri, start, end, resp.Status)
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

	buf := make([]byte, expectedLen)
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
			if onChunkProgress != nil {
				onChunkProgress(got)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if errors.Is(context.Cause(reqCtx), errTransferStalled) {
				return nil, true, 0, fmt.Errorf("download %s segment %d-%d stalled: no data for %s: %w", t.uri, start, end, chunkStall, errTransferStalled)
			}
			return nil, ctx.Err() == nil, 0, readErr
		}
	}
	if got != expectedLen {
		return nil, true, 0, fmt.Errorf("download %s segment %d-%d truncated at %d of %d bytes", t.uri, start, end, got, expectedLen)
	}
	// Drain EOF so the HTTP/1.1 keep-alive connection returns cleanly to the pool.
	var extra [1]byte
	if n, rErr := resp.Body.Read(extra[:]); n > 0 {
		return nil, true, 0, fmt.Errorf("download %s segment %d-%d returned extra bytes past %d", t.uri, start, end, expectedLen)
	} else if rErr != nil && rErr != io.EOF {
		return nil, true, 0, rErr
	}
	return buf, false, 0, nil
}
