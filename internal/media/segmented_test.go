package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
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
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       newSegmentPool(2),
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
		perTrack:   4,
		minBytes:   256 * 1024,
		chunkBytes: chunkSize,
		pool:       newSegmentPool(2),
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
