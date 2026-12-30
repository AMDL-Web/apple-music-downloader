package media

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// Segmented Range splitting, dual-channel tail hedging, 429 suppression,
// ByteBudget FIFO/cancellation, and If-Range mismatch recovery are tested in
// amcore-hiro-go/cdnhttp. These tests verify amdl's segmentPool/segmentConfig
// translation and downloadToCheckpointWithSegments adapter wiring.

func deterministicPayload(size int) []byte {
	out := make([]byte, size)
	for i := range out {
		out[i] = byte((i*31 + i/257) & 0xff)
	}
	return out
}

func parseTestRangeHeader(h string, total int64) (start, end int64, ok bool) {
	rest, found := strings.CutPrefix(h, "bytes=")
	if !found {
		return 0, 0, false
	}
	a, b, found := strings.Cut(rest, "-")
	if !found {
		return 0, 0, false
	}
	s, err := strconv.ParseInt(a, 10, 64)
	if err != nil || s < 0 || s >= total {
		return 0, 0, false
	}
	if b == "" {
		return s, total - 1, true
	}
	e, err := strconv.ParseInt(b, 10, 64)
	if err != nil || e < s {
		return 0, 0, false
	}
	if e >= total {
		e = total - 1
	}
	return s, e, true
}

func TestSegmentedDownloadAdapterForwardsConfigProgressAndPool(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(1024*1024 + 137)
	const chunkSize = 128 * 1024
	const etag = `"seg-v1"`

	var rangeReqs atomic.Int32
	var fullReqs atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		rh := r.Header.Get("Range")
		if rh == "" {
			fullReqs.Add(1)
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			for off := 0; off < len(payload); off += 32 * 1024 {
				end := min(off+32*1024, len(payload))
				if _, err := w.Write(payload[off:end]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-time.After(5 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
			return
		}
		start, end, ok := parseTestRangeHeader(rh, int64(len(payload)))
		if !ok {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		rangeReqs.Add(1)
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(part)
	}))
	defer server.Close()

	pool := &segmentPool{
		extraConns: ampapi.NewSemaphore(4),
		hedgeConns: ampapi.NewSemaphore(2),
		memBudget:  newByteBudget(512 * 1024),
	}
	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       pool,
	}

	var progMu sync.Mutex
	var progress []float64
	dir := t.TempDir()
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, dir, testResumeOwner, "out.m4a",
		5*time.Second, cfg, func(done, total int64) {
			progMu.Lock()
			progress = append(progress, float64(done)/float64(total))
			progMu.Unlock()
		},
	)
	if err != nil {
		t.Fatalf("segmented download failed: %v", err)
	}
	assertFileBytes(t, path, payload)

	if fullReqs.Load() != 1 {
		t.Fatalf("full GET requests = %d, want 1", fullReqs.Load())
	}
	if rangeReqs.Load() < 2 {
		t.Fatalf("range requests = %d, want >= 2 concurrent segments", rangeReqs.Load())
	}
	if len(progress) == 0 || progress[len(progress)-1] != 1 {
		t.Fatalf("progress = %v, want final 1.0", progress)
	}
	for i := 1; i < len(progress); i++ {
		if progress[i] < progress[i-1] {
			t.Fatalf("progress regressed at %d: %v -> %v", i, progress[i-1], progress[i])
		}
	}
	if avail, maxCap := pool.memBudget.Available(), pool.memBudget.Capacity(); avail != maxCap {
		t.Fatalf("memBudget leaked: avail=%d, want %d", avail, maxCap)
	}
}

func TestSegmentConfigNilDisablesSegmentationAndZeroStallDisablesTimer(t *testing.T) {
	t.Parallel()
	var nilCfg *segmentConfig
	opts := nilCfg.toSegmentedOptions(http.DefaultClient, 0)
	if opts.PerTrack != 1 {
		t.Fatalf("nil segmentConfig PerTrack = %d, want 1 (disabled)", opts.PerTrack)
	}
	if opts.StallTimeout >= 0 {
		t.Fatalf("zero stall mapped to %v, want negative to disable cdnhttp stall timer", opts.StallTimeout)
	}

	_, pool := newDownloadPools(4, 4, false)
	cfg := defaultSegmentConfig(pool)
	opts2 := cfg.toSegmentedOptions(http.DefaultClient, 15*time.Second)
	if opts2.PerTrack != defaultPerTrackSegments || opts2.StallTimeout != 15*time.Second || opts2.ByteBudget != pool.memBudget {
		t.Fatalf("defaultSegmentConfig options mismatch: %+v", opts2)
	}
}

func TestNewSegmentPoolForConstrainedMemory(t *testing.T) {
	t.Parallel()
	unconstrained := newSegmentPoolFor(8, false)
	if got := unconstrained.memBudget.Available(); got != defaultGlobalSegmentBudget {
		t.Fatalf("unconstrained memBudget = %d, want %d", got, defaultGlobalSegmentBudget)
	}
	if got := unconstrained.extraConns.Limit(); got != defaultMaxGlobalExtraConns {
		t.Fatalf("unconstrained extraConns limit = %d, want %d", got, defaultMaxGlobalExtraConns)
	}
	if got := unconstrained.hedgeConns.Limit(); got != defaultMaxGlobalHedges {
		t.Fatalf("unconstrained hedgeConns limit = %d, want %d", got, defaultMaxGlobalHedges)
	}

	constrained := newSegmentPoolFor(8, true)
	if got := constrained.memBudget.Available(); got != constrainedGlobalSegmentBudget {
		t.Fatalf("constrained memBudget = %d, want %d", got, constrainedGlobalSegmentBudget)
	}
	if got := constrained.extraConns.Limit(); got != constrainedMaxGlobalExtraConns {
		t.Fatalf("constrained extraConns limit = %d, want %d", got, constrainedMaxGlobalExtraConns)
	}
	if got := constrained.hedgeConns.Limit(); got != constrainedMaxGlobalHedges {
		t.Fatalf("constrained hedgeConns limit = %d, want %d", got, constrainedMaxGlobalHedges)
	}
}
