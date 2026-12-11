package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/limits"

	"golang.org/x/time/rate"
)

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

func TestSegmentedDownloadReassemblesOutOfOrderChunks(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(1024*1024 + 137) // ~1 MiB + odd tail
	const chunkSize = 128 * 1024
	const etag = `"seg-v1"`

	var rangeReqs atomic.Int32
	var fullReqs atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept-Encoding"); got != "identity" {
			t.Errorf("Accept-Encoding = %q, want identity", got)
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		rh := r.Header.Get("Range")
		if rh == "" {
			fullReqs.Add(1)
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			// Drip the initial stream slowly so trailing Range workers finish first.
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
		if got := r.Header.Get("If-Range"); got != etag {
			t.Errorf("Range request If-Range = %q, want %q", got, etag)
		}
		start, end, ok := parseTestRangeHeader(rh, int64(len(payload)))
		if !ok {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		rangeReqs.Add(1)
		// Deliberately delay earlier chunks so later chunks complete out of order.
		if start < 512*1024 {
			time.Sleep(25 * time.Millisecond)
		}
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(part)
	}))
	defer server.Close()

	pool := &segmentPool{
		extraConns: limits.NewSemaphore(4),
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
	pool.memBudget.mu.Lock()
	avail, maxCap := pool.memBudget.avail, pool.memBudget.maxCap
	pool.memBudget.mu.Unlock()
	if avail != maxCap {
		t.Fatalf("memBudget leaked: avail=%d, want %d", avail, maxCap)
	}
}

func TestSegmentedDownloadRetriesTransientChunkFailures(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(512 * 1024)
	const chunkSize = 128 * 1024
	const etag = `"retry-v1"`

	var chunk2Attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			// Slow initial body so workers claim chunks 1..3.
			for off := 0; off < len(payload); off += 32 * 1024 {
				end := min(off+32*1024, len(payload))
				if _, err := w.Write(payload[off:end]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-time.After(8 * time.Millisecond):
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
		if start == 2*chunkSize {
			n := chunk2Attempts.Add(1)
			if n == 1 {
				w.Header().Set("Retry-After", "0")
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
			if n == 2 {
				part := payload[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
				w.Header().Set("Content-Length", strconv.Itoa(len(part)))
				w.WriteHeader(http.StatusPartialContent)
				// Truncated body triggers per-chunk retry.
				_, _ = w.Write(part[:len(part)/2])
				return
			}
		}
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(part)
	}))
	defer server.Close()

	cfg := &segmentConfig{
		perTrack:     4,
		minBytes:     256 * 1024,
		chunkBytes:   chunkSize,
		pool:         newSegmentPool(2),
		retryBackoff: func(int, time.Duration) time.Duration { return 5 * time.Millisecond },
	}
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, t.TempDir(), testResumeOwner, "retry.m4a",
		5*time.Second, cfg, nil,
	)
	if err != nil {
		t.Fatalf("download failed despite retryable chunk errors: %v", err)
	}
	assertFileBytes(t, path, payload)
	if got := chunk2Attempts.Load(); got != 3 {
		t.Fatalf("chunk 2 attempts = %d, want 3 (503 -> truncated -> ok)", got)
	}
}

func TestSegmentedDownloadFallsBackWhenRangeIgnored(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(512 * 1024)
	const etag = `"lying-server"`

	var fullReqs atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Server advertises Accept-Ranges: bytes on initial GET, but replies
		// 200 OK to Range requests.
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if r.Header.Get("Range") == "" {
			n := fullReqs.Add(1)
			w.WriteHeader(http.StatusOK)
			if n == 1 {
				// Slow first full GET so a Range worker triggers the 200 OK fallback.
				for off := 0; off < len(payload); off += 32 * 1024 {
					end := min(off+32*1024, len(payload))
					if _, err := w.Write(payload[off:end]); err != nil {
						return
					}
					w.(http.Flusher).Flush()
					select {
					case <-time.After(10 * time.Millisecond):
					case <-r.Context().Done():
						return
					}
				}
				return
			}
			_, _ = w.Write(payload)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: 128 * 1024,
		pool:       newSegmentPool(2),
	}
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, t.TempDir(), testResumeOwner, "fallback.m4a",
		5*time.Second, cfg, nil,
	)
	if err != nil {
		t.Fatalf("expected clean fallback after Range returned 200 OK: %v", err)
	}
	assertFileBytes(t, path, payload)
	if fullReqs.Load() != 2 {
		t.Fatalf("full GET requests = %d, want 2 (initial + single-stream fallback)", fullReqs.Load())
	}
}

func TestSegmentedDownloadRestartsWhenETagChangesMidTransfer(t *testing.T) {
	t.Parallel()
	oldPayload := bytes.Repeat([]byte("OLD!"), 128*1024) // 512 KiB
	newPayload := deterministicPayload(512 * 1024)

	var version atomic.Int32
	version.Store(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Header.Get("Range") == "" {
			if version.Load() == 1 {
				w.Header().Set("ETag", `"v1"`)
				w.Header().Set("Content-Length", strconv.Itoa(len(oldPayload)))
				w.WriteHeader(http.StatusOK)
				// Slow drip so a worker hits the version flip mid-transfer.
				for off := 0; off < len(oldPayload); off += 32 * 1024 {
					end := min(off+32*1024, len(oldPayload))
					if _, err := w.Write(oldPayload[off:end]); err != nil {
						return
					}
					w.(http.Flusher).Flush()
					select {
					case <-time.After(10 * time.Millisecond):
					case <-r.Context().Done():
						return
					}
				}
				return
			}
			w.Header().Set("ETag", `"v2"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(newPayload)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(newPayload)
			return
		}
		// Any Range against v1 discovers that the server flipped to v2.
		if r.Header.Get("If-Range") == `"v1"` {
			version.Store(2)
			start, end, _ := parseTestRangeHeader(r.Header.Get("Range"), int64(len(newPayload)))
			w.Header().Set("ETag", `"v2"`)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(newPayload)))
			w.Header().Set("Content-Length", strconv.Itoa(int(end-start+1)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(newPayload[start : end+1])
			return
		}
		start, end, _ := parseTestRangeHeader(r.Header.Get("Range"), int64(len(newPayload)))
		w.Header().Set("ETag", `"v2"`)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(newPayload)))
		w.Header().Set("Content-Length", strconv.Itoa(int(end-start+1)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(newPayload[start : end+1])
	}))
	defer server.Close()

	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: 128 * 1024,
		pool:       newSegmentPool(2),
	}
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, t.TempDir(), testResumeOwner, "changed.m4a",
		5*time.Second, cfg, nil,
	)
	if err != nil {
		t.Fatalf("restart on ETag change failed: %v", err)
	}
	assertFileBytes(t, path, newPayload)
}

func TestSegmentedDownloadSkipsIneligibleResponses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		size         int
		acceptRanges string
		etag         string
	}{
		{name: "below minBytes threshold", size: 200 * 1024, acceptRanges: "bytes", etag: `"strong"`},
		{name: "no Accept-Ranges header", size: 512 * 1024, acceptRanges: "", etag: `"strong"`},
		{name: "weak ETag only", size: 512 * 1024, acceptRanges: "bytes", etag: `W/"weak"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			payload := deterministicPayload(tt.size)
			var reqs atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				if r.Header.Get("Range") != "" {
					t.Errorf("unexpected Range header %q", r.Header.Get("Range"))
				}
				if tt.acceptRanges != "" {
					w.Header().Set("Accept-Ranges", tt.acceptRanges)
				}
				if tt.etag != "" {
					w.Header().Set("ETag", tt.etag)
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload)
			}))
			defer server.Close()

			cfg := &segmentConfig{
				perTrack:   4,
				minBytes:   256 * 1024,
				chunkBytes: 128 * 1024,
				pool:       newSegmentPool(2),
			}
			path, err := downloadToCheckpointWithSegments(
				context.Background(), server.Client(), server.URL, t.TempDir(), testResumeOwner, "skip.m4a",
				5*time.Second, cfg, nil,
			)
			if err != nil {
				t.Fatal(err)
			}
			assertFileBytes(t, path, payload)
			if got := reqs.Load(); got != 1 {
				t.Fatalf("requests = %d, want 1 (no segmentation)", got)
			}
		})
	}
}

func TestSegmentedDownloadResumesFromSyncedCheckpoint(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(1024 * 1024)
	const syncedPrefix = 300 * 1024
	const chunkSize = 128 * 1024
	const etag = `"resume-seg"`

	var rangeStarts sync.Map
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		rh := r.Header.Get("Range")
		start, end, ok := parseTestRangeHeader(rh, int64(len(payload)))
		if !ok {
			t.Errorf("unexpected Range %q", rh)
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		rangeStarts.Store(start, true)
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		if start == syncedPrefix {
			// Slow initial resumed stream so trailing segments run concurrently.
			for off := 0; off < len(part); off += 32 * 1024 {
				e := min(off+32*1024, len(part))
				if _, err := w.Write(part[off:e]); err != nil {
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
		_, _ = w.Write(part)
	}))
	defer server.Close()

	dir := t.TempDir()
	key := filepath.Join(dir, "resumed.m4a")
	checkpoint, metaPath := mustResumePaths(t, dir, testResumeOwner, key)
	// Simulate crash with unsynced garbage past syncedPrefix: loadResumeCheckpoint
	// must truncate back to syncedPrefix before segmented resume begins.
	partialWithUnsyncedTail := append(append([]byte(nil), payload[:syncedPrefix]...), bytes.Repeat([]byte{0xff}, 4096)...)
	if err := os.WriteFile(checkpoint, partialWithUnsyncedTail, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeResumeMetadata(metaPath, resumeMetadata{
		Version:    resumeMetadataVersion,
		SourceHash: sourceFingerprint(server.URL),
		ETag:       etag,
		Total:      int64(len(payload)),
		Synced:     syncedPrefix,
	}); err != nil {
		t.Fatal(err)
	}

	cfg := &segmentConfig{
		perTrack:     4,
		minBytes:     256 * 1024,
		chunkBytes:   chunkSize,
		pool:         newSegmentPool(2),
		retryBackoff: func(int, time.Duration) time.Duration { return 5 * time.Millisecond },
	}
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, dir, testResumeOwner, key,
		5*time.Second, cfg, nil,
	)
	if err != nil {
		t.Fatalf("resumed segmented download failed: %v", err)
	}
	assertFileBytes(t, path, payload)

	count := 0
	rangeStarts.Range(func(_, _ any) bool { count++; return true })
	if count < 2 {
		t.Fatalf("distinct resumed range starts = %d, want >= 2", count)
	}
}

func TestSegmentedDownloadBoundedMemoryAndNoDeadlock(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(1024 * 1024)
	const chunkSize = 128 * 1024
	wantHash := sha256.Sum256(payload)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"tight-budget"`)
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			for off := 0; off < len(payload); off += 32 * 1024 {
				end := min(off+32*1024, len(payload))
				if _, err := w.Write(payload[off:end]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-time.After(4 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
			return
		}
		start, end, _ := parseTestRangeHeader(rh, int64(len(payload)))
		if start == chunkSize {
			// Slow down chunk 1 so chunk 2+ fill the tiny global budget first.
			time.Sleep(30 * time.Millisecond)
		}
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(part)
	}))
	defer server.Close()

	// Tiny global budget (only 1 chunk!) shared by 3 concurrent tracks:
	// head-of-line promotion must guarantee zero deadlock and zero leaks.
	pool := &segmentPool{
		extraConns: limits.NewSemaphore(4),
		memBudget:  newByteBudget(chunkSize),
	}
	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       pool,
	}

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i := range 3 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, err := downloadToCheckpointWithSegments(
				ctx, server.Client(), server.URL, dir, testResumeOwner, fmt.Sprintf("track-%d.m4a", idx),
				5*time.Second, cfg, nil,
			)
			if err != nil {
				errs <- err
				return
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				errs <- err
				return
			}
			if sha256.Sum256(raw) != wantHash {
				errs <- fmt.Errorf("track %d hash mismatch", idx)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	pool.memBudget.mu.Lock()
	avail, maxCap := pool.memBudget.avail, pool.memBudget.maxCap
	pool.memBudget.mu.Unlock()
	if avail != maxCap {
		t.Fatalf("memBudget leaked: avail=%d, want %d", avail, maxCap)
	}
}

func TestSegmentedDownloadAdaptsWhenExtraConnsExhausted(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(512 * 1024)
	var reqs atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"busy-pool"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	// Exhaust every extra connection permit so the track must complete cleanly
	// on its primary connection with zero wasted Range handoffs.
	extra := limits.NewSemaphore(1)
	releaseBusy, err := extra.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseBusy()

	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: 128 * 1024,
		pool:       &segmentPool{extraConns: extra, memBudget: newByteBudget(1 << 20)},
	}
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, t.TempDir(), testResumeOwner, "busy.m4a",
		5*time.Second, cfg, nil,
	)
	if err != nil {
		t.Fatalf("download failed with busy extraConns: %v", err)
	}
	assertFileBytes(t, path, payload)
	if got := reqs.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1 when extra connection pool is fully occupied", got)
	}
}

func TestSegmentedDownloadCancellationReleasesResources(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(1024 * 1024)
	startedRange := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"cancel-test"`)
		if r.Header.Get("Range") == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload[:64*1024])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		select {
		case startedRange <- struct{}{}:
		default:
		}
		start, end, _ := parseTestRangeHeader(r.Header.Get("Range"), int64(len(payload)))
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(part[:1024])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	pool := &segmentPool{
		extraConns: limits.NewSemaphore(3),
		memBudget:  newByteBudget(512 * 1024),
	}
	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: 128 * 1024,
		pool:       pool,
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-startedRange
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	_, err := downloadToCheckpointWithSegments(
		ctx, server.Client(), server.URL, t.TempDir(), testResumeOwner, "cancel.m4a",
		5*time.Second, cfg, nil,
	)
	if err == nil {
		t.Fatal("cancelled download succeeded")
	}

	// Verify all pool permits and memory budget bytes were returned cleanly.
	pool.memBudget.mu.Lock()
	avail, maxCap := pool.memBudget.avail, pool.memBudget.maxCap
	pool.memBudget.mu.Unlock()
	if avail != maxCap {
		t.Fatalf("memBudget leaked after cancel: avail=%d, want %d", avail, maxCap)
	}
	for i := range 3 {
		rel, ok := pool.extraConns.TryAcquire()
		if !ok {
			t.Fatalf("extraConns permit %d was not released after cancel", i)
		}
		defer rel()
	}
}

func fastTestHedgePolicy() hedgePolicy {
	return hedgePolicy{
		minAge:         80 * time.Millisecond,
		rateWindow:     60 * time.Millisecond,
		minRemaining:   16 * 1024,
		slowRatio:      0.20,
		minETA:         80 * time.Millisecond,
		etaMultiplier:  2.0,
		pollInterval:   15 * time.Millisecond,
		silentGap:      120 * time.Millisecond,
		trickleWindow:  140 * time.Millisecond,
		trickleMinRate: 16 * 1024,
	}
}

func TestSegmentedDownloadHedgesSlowTailChunkSubRange(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(1024*1024 + 511)
	const chunkSize = 128 * 1024
	const etag = `"tail-hedge-v1"`
	// Make chunk 7 (a 128 KiB tail chunk) stall in slow-drip mode after
	// delivering its first 64 KiB.
	tailChunkStart := int64(7 * chunkSize)

	var (
		mu              sync.Mutex
		tailRangeStarts []int64
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			// Slight delay on primary so workers claim chunks 1..7 immediately.
			for off := 0; off < len(payload); off += 32 * 1024 {
				end := min(off+32*1024, len(payload))
				if _, err := w.Write(payload[off:end]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-time.After(3 * time.Millisecond):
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
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)

		if start >= tailChunkStart {
			mu.Lock()
			tailRangeStarts = append(tailRangeStarts, start)
			mu.Unlock()
		}
		// Original request for chunk 7 delivers 64 KiB fast, then drips 1 KiB
		// every 100ms so the 5s stall watchdog would never fire.
		if start == tailChunkStart {
			first := min(64*1024, len(part))
			if _, err := w.Write(part[:first]); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			for off := first; off < len(part); off += 1024 {
				e := min(off+1024, len(part))
				select {
				case <-time.After(100 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
				if _, err := w.Write(part[off:e]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
			}
			return
		}
		// All other chunks and the sub-range hedge complete at full speed.
		_, _ = w.Write(part)
	}))
	defer server.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	pool := &segmentPool{
		extraConns: limits.NewSemaphore(4),
		hedgeConns: limits.NewSemaphore(2),
		memBudget:  newByteBudget(2 << 20),
	}
	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       pool,
		hedge:      fastTestHedgePolicy(),
		logger:     logger,
	}

	started := time.Now()
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, t.TempDir(), testResumeOwner, "tail-hedge.m4a",
		5*time.Second, cfg, nil,
	)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("tail-hedged download failed: %v", err)
	}
	assertFileBytes(t, path, payload)

	// Without hedging, dripping 64 KiB at 1 KiB/100ms would take ~6.4s.
	if elapsed > 3500*time.Millisecond {
		t.Fatalf("tail-hedged download took %v, expected prompt hedge rescue", elapsed)
	}
	mu.Lock()
	gotStarts := append([]int64(nil), tailRangeStarts...)
	mu.Unlock()
	foundSubRange := false
	for _, s := range gotStarts {
		if s > tailChunkStart {
			foundSubRange = true
			break
		}
	}
	if !foundSubRange {
		t.Fatalf("tail chunk range starts = %v, want a sub-range hedge with start > %d", gotStarts, tailChunkStart)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "segmented transfer summary") || !strings.Contains(logs, "hedges_won=1") {
		t.Fatalf("debug logs missing expected hedge summary:\n%s", logs)
	}
	for i := range 2 {
		rel, ok := pool.hedgeConns.TryAcquire()
		if !ok {
			t.Fatalf("hedgeConns permit %d leaked", i)
		}
		defer rel()
	}
}

func TestSegmentedDownloadHedgesSlowPrimaryChunk0(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(512 * 1024)
	const chunkSize = 128 * 1024
	const etag = `"chunk0-hedge"`

	var (
		mu            sync.Mutex
		chunk0SubReqs []int64
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			// Deliver 32 KiB of Chunk 0, then stall in slow-drip so workers finish
			// chunks 1..3 and sit in ready while Chunk 0 pins head-of-line.
			if _, err := w.Write(payload[:32*1024]); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			for off := 32 * 1024; off < len(payload); off += 512 {
				e := min(off+512, len(payload))
				select {
				case <-time.After(40 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
				if _, err := w.Write(payload[off:e]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
			}
			return
		}
		start, end, ok := parseTestRangeHeader(rh, int64(len(payload)))
		if !ok {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if start < chunkSize {
			mu.Lock()
			chunk0SubReqs = append(chunk0SubReqs, start)
			mu.Unlock()
		}
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(part)
	}))
	defer server.Close()

	pool := &segmentPool{
		extraConns: limits.NewSemaphore(4),
		hedgeConns: limits.NewSemaphore(2),
		memBudget:  newByteBudget(1 << 20),
	}
	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       pool,
		hedge:      fastTestHedgePolicy(),
	}

	started := time.Now()
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, t.TempDir(), testResumeOwner, "chunk0-hedge.m4a",
		5*time.Second, cfg, nil,
	)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("chunk0-hedged download failed: %v", err)
	}
	assertFileBytes(t, path, payload)
	// Without hedging, dripping 96 KiB at 512 B/40ms would take ~7.7s.
	if elapsed > 3500*time.Millisecond {
		t.Fatalf("chunk0-hedged download took %v, expected prompt rescue", elapsed)
	}
	mu.Lock()
	got := append([]int64(nil), chunk0SubReqs...)
	mu.Unlock()
	if len(got) != 1 || got[0] < 32*1024 || got[0] >= chunkSize {
		t.Fatalf("chunk0 sub-range hedge starts = %v, want single sub-range in [32KiB, 128KiB)", got)
	}
	pool.memBudget.mu.Lock()
	avail, maxCap := pool.memBudget.avail, pool.memBudget.maxCap
	pool.memBudget.mu.Unlock()
	if avail != maxCap {
		t.Fatalf("memBudget leaked: avail=%d want %d", avail, maxCap)
	}
}

func TestSegmentedDownloadUniformSlowNetworkAvoidsFalseHedges(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(512 * 1024)
	const chunkSize = 128 * 1024
	const etag = `"uniform-slow"`

	var rangeReqs atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		rh := r.Header.Get("Range")
		var part []byte
		if rh == "" {
			part = payload
			w.Header().Set("Content-Length", strconv.Itoa(len(part)))
			w.WriteHeader(http.StatusOK)
		} else {
			rangeReqs.Add(1)
			start, end, ok := parseTestRangeHeader(rh, int64(len(payload)))
			if !ok {
				http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
				return
			}
			part = payload[start : end+1]
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.Header().Set("Content-Length", strconv.Itoa(len(part)))
			w.WriteHeader(http.StatusPartialContent)
		}
		// Every stream delivers uniformly at ~32 KiB / 40ms (~800 KiB/s): well
		// above the 16 KiB/s trickle floor, and identical across all chunks so
		// the relative straggler channel must not fire.
		for off := 0; off < len(part); off += 32 * 1024 {
			e := min(off+32*1024, len(part))
			if _, err := w.Write(part[off:e]); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-time.After(40 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
	}))
	defer server.Close()

	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       newSegmentPool(2),
		hedge:      fastTestHedgePolicy(),
	}
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, t.TempDir(), testResumeOwner, "slow-uniform.m4a",
		5*time.Second, cfg, nil,
	)
	if err != nil {
		t.Fatalf("uniform slow download failed: %v", err)
	}
	assertFileBytes(t, path, payload)
	// 4 chunks total: primary reads chunk 0, workers read chunks 1..3 -> 3 Range requests, 0 hedges.
	if got := rangeReqs.Load(); got != 3 {
		t.Fatalf("range requests = %d, want 3 (zero false hedges on uniform slow network)", got)
	}
}

func TestSegmentedDownloadSuppressesHedgeAfter429(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(512 * 1024)
	const chunkSize = 128 * 1024
	const etag = `"suppress-429"`

	var chunk1Hit atomic.Int32
	var chunk3Reqs atomic.Int32
	chunk1Done429 := make(chan struct{})
	var once429 sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			for off := 0; off < len(payload); off += 32 * 1024 {
				e := min(off+32*1024, len(payload))
				if _, err := w.Write(payload[off:e]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-time.After(10 * time.Millisecond):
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
		if start == chunkSize && chunk1Hit.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			once429.Do(func() { close(chunk1Done429) })
			return
		}
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		if start >= 3*chunkSize {
			chunk3Reqs.Add(1)
			// Wait for chunk 1's 429 to register suppression, then pause past
			// fastTestHedgePolicy's silentGap (120ms); hedge must stay suppressed.
			select {
			case <-chunk1Done429:
			case <-r.Context().Done():
				return
			}
			select {
			case <-time.After(220 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		_, _ = w.Write(part)
	}))
	defer server.Close()

	cfg := &segmentConfig{
		perTrack:     4,
		minBytes:     256 * 1024,
		chunkBytes:   chunkSize,
		pool:         newSegmentPool(2),
		hedge:        fastTestHedgePolicy(),
		retryBackoff: func(int, time.Duration) time.Duration { return 5 * time.Millisecond },
	}
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, t.TempDir(), testResumeOwner, "suppress-429.m4a",
		5*time.Second, cfg, nil,
	)
	if err != nil {
		t.Fatalf("download failed: %v", err)
	}
	assertFileBytes(t, path, payload)
	if chunk1Hit.Load() < 2 {
		t.Fatalf("chunk 1 hits = %d, want >= 2 (429 + retry)", chunk1Hit.Load())
	}
	if got := chunk3Reqs.Load(); got != 1 {
		t.Fatalf("chunk 3 requests = %d, want 1 (hedge suppressed after 429)", got)
	}
}

func TestSegmentedDownloadNonDestructiveWhenHedgeFails(t *testing.T) {
	t.Parallel()
	payload := deterministicPayload(512 * 1024)
	const chunkSize = 128 * 1024
	const etag = `"non-destructive-hedge"`
	const tailStart = int64(3 * chunkSize)

	var hedgeHit atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", etag)
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			for off := 0; off < len(payload); off += 32 * 1024 {
				e := min(off+32*1024, len(payload))
				if _, err := w.Write(payload[off:e]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-time.After(4 * time.Millisecond):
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
		// Any sub-range hedge for chunk 3 fails with 503; the original slow
		// stream must remain undisturbed and finish the chunk cleanly.
		if start > tailStart {
			hedgeHit.Add(1)
			http.Error(w, "edge busy", http.StatusServiceUnavailable)
			return
		}
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		if start == tailStart {
			if _, err := w.Write(part[:32*1024]); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			// Pause long enough for the hedge to fire and fail, then finish.
			select {
			case <-time.After(220 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write(part[32*1024:])
			return
		}
		_, _ = w.Write(part)
	}))
	defer server.Close()

	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       newSegmentPool(2),
		hedge:      fastTestHedgePolicy(),
	}
	path, err := downloadToCheckpointWithSegments(
		context.Background(), server.Client(), server.URL, t.TempDir(), testResumeOwner, "nondestructive.m4a",
		5*time.Second, cfg, nil,
	)
	if err != nil {
		t.Fatalf("download failed when hedge returned 503: %v", err)
	}
	assertFileBytes(t, path, payload)
	if hedgeHit.Load() != 1 {
		t.Fatalf("hedge hits = %d, want 1", hedgeHit.Load())
	}
}

func TestSegmentProgressTrackerSerializesConcurrentCallbacks(t *testing.T) {
	t.Parallel()
	const (
		numChunks = 8
		chunkLen  = 64 * 1024
		total     = numChunks * chunkLen
	)
	// Deliberately unsynchronized state inside report (matching trackRun.stageSetter
	// and progressGate, which are single-writer by design). Running under -race
	// fails immediately if segmentProgressTracker invokes report concurrently.
	var (
		lastDone int64
		calls    int
	)
	tracker := newSegmentProgressTracker(0, total, numChunks, func(done, gotTotal int64) {
		if gotTotal != total {
			t.Errorf("total = %d, want %d", gotTotal, total)
		}
		if done < lastDone {
			t.Errorf("progress regressed: %d < %d", done, lastDone)
		}
		lastDone = done
		calls++
	})

	var wg sync.WaitGroup
	for idx := range numChunks {
		wg.Add(1)
		go func(chunkIdx int) {
			defer wg.Done()
			for n := int64(1024); n <= chunkLen; n += 1024 {
				tracker.advance(chunkIdx, n)
			}
		}(idx)
	}
	wg.Wait()
	if lastDone != total || calls == 0 {
		t.Fatalf("final progress = (%d/%d, calls=%d), want complete", lastDone, total, calls)
	}
}

func TestSegmentedDownloadMultiTrackSaturatedBudgetNoSpin(t *testing.T) {
	t.Parallel()
	const (
		chunkSize = 128 * 1024
		numTracks = 4
		numChunks = 8
	)
	payload := deterministicPayload(numChunks * chunkSize)
	wantHash := sha256.Sum256(payload)

	// Pace responses so all 4 tracks saturate the global memory budget
	// concurrently with multiple extra workers queued on memBudget.Acquire.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"saturated-no-spin"`)
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			for off := 0; off < len(payload); off += 32 * 1024 {
				end := min(off+32*1024, len(payload))
				if _, err := w.Write(payload[off:end]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-time.After(8 * time.Millisecond):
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
		select {
		case <-time.After(10 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(part)
	}))
	defer server.Close()

	// 4 tracks x 3 extra workers = 12 extra workers sharing 6 extraConns and a
	// 2-chunk global memory budget. Before the carriedBudget fix, releasing one
	// chunk triggered a token-passing livelock with tens/hundreds of thousands
	// of byteBudget waiter wakeups.
	pool := &segmentPool{
		extraConns: limits.NewSemaphore(6),
		memBudget:  newByteBudget(2 * chunkSize),
	}
	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       pool,
	}

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, numTracks)
	for i := range numTracks {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, err := downloadToCheckpointWithSegments(
				ctx, server.Client(), server.URL, dir, testResumeOwner, fmt.Sprintf("sat-%d.m4a", idx),
				5*time.Second, cfg, nil,
			)
			if err != nil {
				errs <- err
				return
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				errs <- err
				return
			}
			if sha256.Sum256(raw) != wantHash {
				errs <- fmt.Errorf("track %d hash mismatch", idx)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	pool.memBudget.mu.Lock()
	avail, maxCap := pool.memBudget.avail, pool.memBudget.maxCap
	waiters := len(pool.memBudget.waiters)
	grants := pool.memBudget.waiterGrants
	pool.memBudget.mu.Unlock()

	if avail != maxCap || waiters != 0 {
		t.Fatalf("memBudget not clean: avail=%d maxCap=%d waiters=%d", avail, maxCap, waiters)
	}
	const maxExpectedGrants = numTracks * numChunks * 4
	if grants > maxExpectedGrants {
		t.Fatalf("byteBudget waiterGrants = %d, want <= %d (token-passing spin detected)", grants, maxExpectedGrants)
	}
	for i := range 6 {
		rel, ok := pool.extraConns.TryAcquire()
		if !ok {
			t.Fatalf("extraConns permit %d leaked", i)
		}
		defer rel()
	}
}

func TestSegmentedDownloadTightBudgetAndSingleExtraConnNoDeadlock(t *testing.T) {
	t.Parallel()
	const (
		chunkSize = 128 * 1024
		numTracks = 4
	)
	// Odd tail (37 KiB) exercises trimming carriedBudget when a worker that
	// waited for a full chunkSize reservation later claims the smaller tail.
	payload := deterministicPayload(8*chunkSize + 37*1024)
	wantHash := sha256.Sum256(payload)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"tight-single-conn"`)
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			for off := 0; off < len(payload); off += 32 * 1024 {
				end := min(off+32*1024, len(payload))
				if _, err := w.Write(payload[off:end]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-time.After(4 * time.Millisecond):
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
		if start == chunkSize {
			select {
			case <-time.After(15 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(part)
	}))
	defer server.Close()

	// Extreme contention: 1 global extra connection AND 1-chunk global memory
	// budget shared across 4 tracks with odd tail chunks.
	pool := &segmentPool{
		extraConns: limits.NewSemaphore(1),
		memBudget:  newByteBudget(chunkSize),
	}
	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       pool,
	}

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, numTracks)
	for i := range numTracks {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, err := downloadToCheckpointWithSegments(
				ctx, server.Client(), server.URL, dir, testResumeOwner, fmt.Sprintf("tight-%d.m4a", idx),
				5*time.Second, cfg, nil,
			)
			if err != nil {
				errs <- err
				return
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				errs <- err
				return
			}
			if sha256.Sum256(raw) != wantHash {
				errs <- fmt.Errorf("track %d hash mismatch", idx)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	pool.memBudget.mu.Lock()
	avail, maxCap := pool.memBudget.avail, pool.memBudget.maxCap
	waiters := len(pool.memBudget.waiters)
	grants := pool.memBudget.waiterGrants
	pool.memBudget.mu.Unlock()
	if avail != maxCap || waiters != 0 {
		t.Fatalf("memBudget not clean: avail=%d maxCap=%d waiters=%d", avail, maxCap, waiters)
	}
	if grants > 200 {
		t.Fatalf("byteBudget waiterGrants = %d, want <= 200", grants)
	}
	rel, ok := pool.extraConns.TryAcquire()
	if !ok {
		t.Fatal("extraConns permit leaked")
	}
	rel()
}

func TestSegmentedDownloadCancellationReleasesCarriedBudget(t *testing.T) {
	t.Parallel()
	const chunkSize = 128 * 1024
	payload := deterministicPayload(4 * chunkSize)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"cancel-carried"`)
		if r.Header.Get("Range") == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload[:16*1024])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		<-r.Context().Done()
	}))
	defer server.Close()

	pool := &segmentPool{
		extraConns: limits.NewSemaphore(1),
		memBudget:  newByteBudget(chunkSize),
	}
	// Pre-occupy the entire memory budget so the extra worker releases
	// extraConns and queues in memBudget.Acquire.
	held, err := pool.memBudget.Acquire(context.Background(), chunkSize)
	if err != nil {
		t.Fatal(err)
	}
	releasedHold := false
	defer func() {
		if !releasedHold {
			pool.memBudget.Release(held)
		}
	}()

	cfg := &segmentConfig{
		perTrack:   2, // 1 extra worker + 1 primary replacement worker
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       pool,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, dlErr := downloadToCheckpointWithSegments(
			ctx, server.Client(), server.URL, t.TempDir(), testResumeOwner, "cancel-carried.m4a",
			5*time.Second, cfg, nil,
		)
		done <- dlErr
	}()

	// Wait until the extra worker has released extraConns and is queued on memBudget.
	deadline := time.Now().Add(5 * time.Second)
	for {
		pool.memBudget.mu.Lock()
		nWaiters := len(pool.memBudget.waiters)
		pool.memBudget.mu.Unlock()
		if nWaiters > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for extra worker to queue on memBudget")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Now occupy the sole extraConns permit and release memBudget: the extra
	// worker receives carriedBudget and blocks in extraConns.Acquire(segCtx).
	relConn, err := pool.extraConns.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	releasedHold = true
	pool.memBudget.Release(held)

	// Wait until the worker has taken the budget (avail == 0, waiters == 0).
	for {
		pool.memBudget.mu.Lock()
		avail := pool.memBudget.avail
		nWaiters := len(pool.memBudget.waiters)
		pool.memBudget.mu.Unlock()
		if avail == 0 && nWaiters == 0 {
			break
		}
		if time.Now().After(deadline) {
			relConn()
			t.Fatal("timed out waiting for worker to hold carriedBudget")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Cancel while the worker holds carriedBudget and is blocked on extraConns.
	cancel()
	select {
	case dlErr := <-done:
		if dlErr == nil {
			relConn()
			t.Fatal("cancelled download succeeded")
		}
	case <-time.After(5 * time.Second):
		relConn()
		t.Fatal("timed out waiting for cancelled download to exit")
	}
	relConn()

	pool.memBudget.mu.Lock()
	avail, maxCap := pool.memBudget.avail, pool.memBudget.maxCap
	nWaiters := len(pool.memBudget.waiters)
	pool.memBudget.mu.Unlock()
	if avail != maxCap || nWaiters != 0 {
		t.Fatalf("carriedBudget leaked after cancel: avail=%d maxCap=%d waiters=%d", avail, maxCap, nWaiters)
	}
	relCheck, ok := pool.extraConns.TryAcquire()
	if !ok {
		t.Fatal("extraConns permit leaked after cancel")
	}
	relCheck()
}

func TestByteBudgetCancelDoesNotLeak(t *testing.T) {
	t.Parallel()
	b := newByteBudget(100)
	held, err := b.Acquire(context.Background(), 100)
	if err != nil || held != 100 {
		t.Fatalf("initial acquire = (%d, %v), want (100, nil)", held, err)
	}

	for range 50 {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			got, acqErr := b.Acquire(ctx, 100)
			if acqErr == nil {
				b.Release(got)
			}
			done <- acqErr
		}()
		// Race cancellation against concurrent release.
		cancel()
		b.Release(held)
		<-done
		held, err = b.Acquire(context.Background(), 100)
		if err != nil || held != 100 {
			t.Fatalf("re-acquire = (%d, %v), want (100, nil)", held, err)
		}
	}
	b.Release(held)

	b.mu.Lock()
	avail, maxCap, waiters := b.avail, b.maxCap, len(b.waiters)
	b.mu.Unlock()
	if avail != maxCap || waiters != 0 {
		t.Fatalf("byteBudget leaked: avail=%d maxCap=%d waiters=%d", avail, maxCap, waiters)
	}
}

// Under simultaneous budget saturation, mid-flight cancellation of peer tracks,
// and transient HTTP 503 Range retries, surviving tracks must still complete
// byte-exact with zero leaked memBudget/extraConns permits and bounded wakeups.
func TestSegmentedDownloadSaturatedPoolWithCancelAndRetries(t *testing.T) {
	t.Parallel()
	const (
		chunkSize = 64 * 1024
		numChunks = 8
	)
	payload := deterministicPayload(numChunks * chunkSize)
	wantHash := sha256.Sum256(payload)

	var rangeReqs atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"sat-cancel-retry"`)
		rh := r.Header.Get("Range")
		if rh == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			for off := 0; off < len(payload); off += 32 * 1024 {
				end := min(off+32*1024, len(payload))
				if _, err := w.Write(payload[off:end]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-time.After(3 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
			return
		}
		// Inject transient 503 on every 5th Range request to exercise retry
		// handback under budget pressure.
		if rangeReqs.Add(1)%5 == 0 {
			w.Header().Set("Retry-After", "0")
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		start, end, ok := parseTestRangeHeader(rh, int64(len(payload)))
		if !ok {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		part := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(part)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(part)
	}))
	defer server.Close()

	pool := &segmentPool{
		extraConns: limits.NewSemaphore(2),
		memBudget:  newByteBudget(chunkSize),
	}
	cfg := &segmentConfig{
		perTrack:   4,
		minBytes:   2 * chunkSize,
		chunkBytes: chunkSize,
		pool:       pool,
		retryBackoff: func(int, time.Duration) time.Duration {
			return time.Millisecond
		},
	}

	dir := t.TempDir()
	parentCtx, parentCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer parentCancel()

	cancelCtx, cancelPeers := context.WithCancel(parentCtx)
	defer cancelPeers()

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := range 4 {
		wg.Add(1)
		trackCtx := parentCtx
		expectCancel := i%2 == 1
		if expectCancel {
			trackCtx = cancelCtx
		}
		go func(idx int, ctx context.Context, canceled bool) {
			defer wg.Done()
			p, err := downloadToCheckpointWithSegments(
				ctx, server.Client(), server.URL, dir, testResumeOwner, fmt.Sprintf("mix-%d.m4a", idx),
				5*time.Second, cfg, nil,
			)
			if canceled {
				if err == nil {
					return // finished before cancel landed
				}
				if !errors.Is(err, context.Canceled) {
					errs <- fmt.Errorf("canceled track %d returned %v, want context.Canceled", idx, err)
				}
				return
			}
			if err != nil {
				errs <- fmt.Errorf("surviving track %d: %w", idx, err)
				return
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				errs <- err
				return
			}
			if sha256.Sum256(raw) != wantHash {
				errs <- fmt.Errorf("surviving track %d hash mismatch", idx)
			}
		}(i, trackCtx, expectCancel)
	}

	// Cancel peer tracks mid-flight while budget and extraConns are contended.
	time.Sleep(15 * time.Millisecond)
	cancelPeers()

	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	pool.memBudget.mu.Lock()
	avail, maxCap := pool.memBudget.avail, pool.memBudget.maxCap
	waiters := len(pool.memBudget.waiters)
	grants := pool.memBudget.waiterGrants
	pool.memBudget.mu.Unlock()
	if avail != maxCap || waiters != 0 {
		t.Fatalf("memBudget leaked under cancel+retry saturation: avail=%d maxCap=%d waiters=%d", avail, maxCap, waiters)
	}
	if grants > 200 {
		t.Fatalf("byteBudget waiterGrants = %d, want <= 200", grants)
	}
	for i := range 2 {
		rel, ok := pool.extraConns.TryAcquire()
		if !ok {
			t.Fatalf("extraConns permit %d leaked", i)
		}
		defer rel()
	}
}

func BenchmarkSegmentedDownloadMultiTrackFullBudget(b *testing.B) {
	const (
		trackSize  = 96 << 20 // 96 MiB
		numTracks  = 4
		aggRateBps = 50 << 20 // 50 MiB/s aggregate
		writeChunk = 64 << 10 // 64 KiB
	)
	chunkBuf := make([]byte, writeChunk)
	for i := range chunkBuf {
		chunkBuf[i] = byte(i)
	}

	for b.Loop() {
		lim := rate.NewLimiter(rate.Limit(aggRateBps), 256<<10)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("ETag", `"bench-96m"`)
			rh := r.Header.Get("Range")
			var start, end int64
			if rh == "" {
				start, end = 0, trackSize-1
				w.Header().Set("Content-Length", strconv.FormatInt(trackSize, 10))
				w.WriteHeader(http.StatusOK)
			} else {
				var ok bool
				start, end, ok = parseTestRangeHeader(rh, trackSize)
				if !ok {
					http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
					return
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, trackSize))
				w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
				w.WriteHeader(http.StatusPartialContent)
			}
			ctx := r.Context()
			for off := start; off <= end; {
				n := min(int64(writeChunk), end-off+1)
				if err := lim.WaitN(ctx, int(n)); err != nil {
					return
				}
				if _, err := w.Write(chunkBuf[:n]); err != nil {
					return
				}
				off += n
			}
		}))

		client := newHTTPClientFor(numTracks, nil)
		pool := newSegmentPool(numTracks)
		cfg := defaultSegmentConfig(pool)
		dir := b.TempDir()

		var wg sync.WaitGroup
		errs := make(chan error, numTracks)
		for i := range numTracks {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_, err := downloadToCheckpointWithSegments(
					context.Background(), client, server.URL, dir, testResumeOwner, fmt.Sprintf("bench-%d.m4a", idx),
					30*time.Second, cfg, nil,
				)
				if err != nil {
					errs <- err
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		client.CloseIdleConnections()
		server.Close()
		for err := range errs {
			b.Fatal(err)
		}
	}
}
