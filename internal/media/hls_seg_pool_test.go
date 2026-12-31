package media

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/hls"
)

func TestHLSSegSlabCacheBoundedReuseAndConcurrency(t *testing.T) {
	t.Parallel()

	// Cap at 1 MiB: fits two 512 KiB slabs or one 1 MiB slab, never unbounded.
	cache := newHLSSegSlabCache(1 << 20)

	s1 := cache.get(300 << 10)
	if len(s1) != 0 || cap(s1) != 512<<10 {
		t.Fatalf("get(300KiB) = len %d cap %d, want len 0 cap %d", len(s1), cap(s1), 512<<10)
	}
	s1 = append(s1, 1, 2, 3)
	cache.put(s1)

	// LIFO reuse resets length to 0 while keeping the exact same backing array.
	s2 := cache.get(400 << 10)
	if len(s2) != 0 || cap(s2) != 512<<10 {
		t.Fatalf("reused slab = len %d cap %d, want len 0 cap %d", len(s2), cap(s2), 512<<10)
	}
	if &s2[:1][0] != &s1[:1][0] {
		t.Fatal("expected LIFO reuse of returned slab")
	}
	cache.put(s2)

	// Putting three 512 KiB slabs into a 1 MiB cache drops the third instead of exceeding cap.
	a := make([]byte, 0, 512<<10)
	b := make([]byte, 0, 512<<10)
	cache.put(a)
	cache.put(b)
	cache.mu.Lock()
	idle := cache.idleBytes
	cache.mu.Unlock()
	if idle != 1<<20 {
		t.Fatalf("idleBytes = %d, want capped at %d", idle, 1<<20)
	}

	// Non-bucket capacities are ignored rather than stored.
	cache.put(make([]byte, 0, 12345))
	cache.mu.Lock()
	idleAfterOdd := cache.idleBytes
	cache.mu.Unlock()
	if idleAfterOdd != 1<<20 {
		t.Fatalf("idleBytes after odd-cap put = %d, want %d", idleAfterOdd, 1<<20)
	}

	// Hammer concurrently under -race across mixed bucket sizes.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sizes := []int{100 << 10, 400 << 10, 900 << 10}
			for i := range 64 {
				want := sizes[(id+i)%len(sizes)]
				buf := cache.get(want)
				buf = append(buf, byte(id), byte(i))
				cache.put(buf)
			}
		}(g)
	}
	wg.Wait()

	cache.mu.Lock()
	finalIdle := cache.idleBytes
	cache.mu.Unlock()
	if finalIdle < 0 || finalIdle > 1<<20 {
		t.Fatalf("final idleBytes = %d, out of [0, %d]", finalIdle, 1<<20)
	}
}

func TestSpillableSegWriterPooledGrowthAndSpill(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	segPath := filepath.Join(dir, "seg00001.part")

	var (
		segBuf    []byte
		spilled   bool
		spillFile *os.File
		spillBW   *bufio.Writer
	)
	sw := &spillableSegWriter{
		buf:         &segBuf,
		initialHint: 64 << 10,
		limit:       300 << 10,
		segPath:     segPath,
		onSpill: func(f *os.File, bw *bufio.Writer) {
			spilled = true
			spillFile, spillBW = f, bw
		},
	}

	chunkA := bytes.Repeat([]byte("A"), 200<<10)
	if n, err := sw.Write(chunkA); err != nil || n != len(chunkA) {
		t.Fatalf("Write(chunkA) = (%d, %v), want (%d, nil)", n, err, len(chunkA))
	}
	if spilled {
		t.Fatal("spilled prematurely while below limit")
	}
	if !isPooledHLSSegSlabCap(cap(segBuf)) {
		t.Fatalf("segBuf cap %d is not a pooled slab bucket", cap(segBuf))
	}

	// Crossing limit spills buffered bytes to segPath and releases segBuf immediately.
	chunkB := bytes.Repeat([]byte("B"), 200<<10)
	if n, err := sw.Write(chunkB); err != nil || n != len(chunkB) {
		t.Fatalf("Write(chunkB) = (%d, %v), want (%d, nil)", n, err, len(chunkB))
	}
	if !spilled {
		t.Fatal("expected spill when exceeding limit")
	}
	if segBuf != nil {
		t.Fatal("expected in-memory slab to be released immediately on spill")
	}
	if err := spillBW.Flush(); err != nil {
		t.Fatalf("spillBW.Flush: %v", err)
	}
	releaseHLSBufWriter(spillBW)
	if err := spillFile.Close(); err != nil {
		t.Fatalf("spillFile.Close: %v", err)
	}

	got, err := os.ReadFile(segPath)
	if err != nil {
		t.Fatalf("ReadFile(segPath): %v", err)
	}
	want := append(bytes.Clone(chunkA), chunkB...)
	if !bytes.Equal(got, want) {
		t.Fatalf("spilled file content mismatch: got %d bytes, want %d bytes", len(got), len(want))
	}
}

func TestDownloadAndDecryptMultiSegmentHLSPooledAndSpillBudget(t *testing.T) {
	t.Parallel()

	// Build a valid clear fMP4 init + 6 distinct fragments.
	initSeg, fragA := testBuildSyntheticFMP4("vide", "hvc1", 60000, 1920, 1080, bytes.Repeat([]byte("SEG-A-01"), 4096))
	_, fragB := testBuildSyntheticFMP4("vide", "hvc1", 60000, 1920, 1080, bytes.Repeat([]byte("SEG-B-02"), 8192))
	frags := [][]byte{fragA, fragB, fragA, fragB, fragA, fragB}

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/init.mp4" {
			w.Header().Set("Content-Length", strconv.Itoa(len(initSeg)))
			_, _ = w.Write(initSeg)
			return
		}
		var idx int
		if _, err := fmt.Sscanf(r.URL.Path, "/seg-%d.m4s", &idx); err != nil || idx < 0 || idx >= len(frags) {
			http.NotFound(w, r)
			return
		}
		// Force a retry on segment 2 first attempt to exercise pooled-buffer reset on retry.
		if idx == 2 && attempts.Add(1) == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(frags[idx])))
			_, _ = w.Write(frags[idx][:len(frags[idx])/2])
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(frags[idx])))
		_, _ = w.Write(frags[idx])
	}))
	defer srv.Close()

	segs := make([]hls.Segment, len(frags))
	for i := range segs {
		segs[i] = hls.Segment{URI: fmt.Sprintf("%s/seg-%d.m4s", srv.URL, i)}
	}
	pl := hls.EncryptedMediaPlaylist{InitURI: srv.URL + "/init.mp4", Segments: segs}

	// Test both tight-budget spill path (1 MiB budget < 2 MiB reserve) and normal pooled in-memory path.
	for _, tc := range []struct {
		name   string
		budget int64
	}{
		{"in_memory_pooled", 16 << 20},
		{"tight_budget_spill", 1 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := &segmentPool{
				memBudget: cdnhttp.NewByteBudget(tc.budget),
			}
			d := &Downloader{http: srv.Client(), segmentPool: pool}

			dir := t.TempDir()
			dst := filepath.Join(dir, "video.mp4")
			if err := d.downloadAndDecryptMultiSegmentHLS(context.Background(), srv.URL+"/pl.m3u8", pl, nil, nil, dst, nil); err != nil {
				t.Fatalf("downloadAndDecryptMultiSegmentHLS(%s): %v", tc.name, err)
			}

			if avail, capBytes := pool.memBudget.Available(), pool.memBudget.Capacity(); avail != capBytes {
				t.Fatalf("memBudget leaked: avail=%d, want %d", avail, capBytes)
			}

			var want bytes.Buffer
			want.Write(initSeg)
			for _, fr := range frags {
				want.Write(fr)
			}
			got, err := os.ReadFile(dst)
			if err != nil {
				t.Fatalf("ReadFile(dst): %v", err)
			}
			if !bytes.Equal(got, want.Bytes()) {
				t.Fatalf("output mismatch: got %d bytes, want %d bytes", len(got), want.Len())
			}

			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("ReadDir: %v", err)
			}
			if len(entries) != 1 || entries[0].Name() != "video.mp4" {
				t.Fatalf("unexpected leftover temp files in %s: %d entries", dir, len(entries))
			}
		})
	}
}
