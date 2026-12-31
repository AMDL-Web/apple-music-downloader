package media

import (
	"bufio"
	"io"
	"runtime"
	"sync"
)

const (
	// hlsSegPoolMaxIdleBytes bounds total idle RAM retained across all
	// multi-segment HLS slab buckets. Active downloads reuse slabs LIFO;
	// idle slabs are released automatically on GC via the expiry canary.
	hlsSegPoolMaxIdleBytes = 32 << 20
)

// hlsSegSlabSizes lists the exact-capacity buckets pooled for multi-segment
// HLS in-memory downloads (up to hlsInMemMaxSegBytes).
var hlsSegSlabSizes = [...]int{
	256 << 10,
	512 << 10,
	1 << 20,
	2 << 20,
	4 << 20,
	6 << 20,
	hlsInMemMaxSegBytes,
}

type hlsSegSlabBucket struct {
	stack   [][]byte
	touched bool
}

// hlsSegSlabCache caches exact-capacity []byte slabs with a shared idle byte
// cap and GC-driven expiry so idle periods return memory promptly without
// per-segment multi-megabyte heap churn during active 4K MV downloads.
type hlsSegSlabCache struct {
	mu           sync.Mutex
	buckets      map[int]*hlsSegSlabBucket
	maxIdleBytes int
	idleBytes    int
	armed        bool
}

func newHLSSegSlabCache(maxIdleBytes int) *hlsSegSlabCache {
	return &hlsSegSlabCache{
		buckets:      make(map[int]*hlsSegSlabBucket, len(hlsSegSlabSizes)),
		maxIdleBytes: maxIdleBytes,
	}
}

// hlsSegSlabCanaries keeps the GC expiry token separate from the cache so the
// cleanup argument has no path back to the cache being watched.
var hlsSegSlabCanaries sync.Pool

var hlsSegSlabs = newHLSSegSlabCache(hlsSegPoolMaxIdleBytes)

func hlsSegSlabBucketFor(want int) int {
	for _, capacity := range hlsSegSlabSizes {
		if capacity >= want {
			return capacity
		}
	}
	return 0
}

func isPooledHLSSegSlabCap(capacity int) bool {
	for _, size := range hlsSegSlabSizes {
		if size == capacity {
			return true
		}
	}
	return false
}

func (c *hlsSegSlabCache) get(want int) []byte {
	capacity := hlsSegSlabBucketFor(want)
	if capacity == 0 {
		if want <= 0 {
			return nil
		}
		return make([]byte, 0, want)
	}
	c.mu.Lock()
	if b := c.buckets[capacity]; b != nil {
		b.touched = true
		if n := len(b.stack); n > 0 {
			buf := b.stack[n-1]
			b.stack[n-1] = nil
			b.stack = b.stack[:n-1]
			c.idleBytes -= capacity
			c.mu.Unlock()
			return buf[:0]
		}
	}
	c.mu.Unlock()
	return make([]byte, 0, capacity)
}

func (c *hlsSegSlabCache) put(buf []byte) {
	capacity := cap(buf)
	if !isPooledHLSSegSlabCap(capacity) {
		return
	}
	buf = buf[:0]
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.buckets[capacity]
	if b != nil {
		b.touched = true
	}
	if capacity > c.maxIdleBytes-c.idleBytes {
		return
	}
	if b == nil {
		b = &hlsSegSlabBucket{touched: true}
		c.buckets[capacity] = b
	}
	b.stack = append(b.stack, buf)
	c.idleBytes += capacity
	if !c.armed {
		c.armLocked()
	}
}

func (c *hlsSegSlabCache) armLocked() {
	c.armed = true
	// Avoid tiny allocations that could share a GC slot with a long-lived object.
	token := new([32]byte)
	runtime.AddCleanup(token, (*hlsSegSlabCache).expire, c)
	hlsSegSlabCanaries.Put(token)
}

func (c *hlsSegSlabCache) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for size, b := range c.buckets {
		if b.touched && len(b.stack) > 0 {
			b.touched = false
			continue
		}
		c.idleBytes -= size * len(b.stack)
		delete(c.buckets, size)
	}
	c.armed = false
	if c.idleBytes > 0 {
		c.armLocked()
	}
}

func acquireHLSSegSlab(want int) []byte {
	return hlsSegSlabs.get(want)
}

func releaseHLSSegSlab(buf []byte) {
	hlsSegSlabs.put(buf)
}

var hlsBufWriterPool = sync.Pool{
	New: func() any { return bufio.NewWriterSize(nil, transferBufferBytes) },
}

func acquireHLSBufWriter(w io.Writer) *bufio.Writer {
	bw := hlsBufWriterPool.Get().(*bufio.Writer)
	bw.Reset(w)
	return bw
}

func releaseHLSBufWriter(bw *bufio.Writer) {
	if bw == nil {
		return
	}
	bw.Reset(nil)
	hlsBufWriterPool.Put(bw)
}

var hlsCopyBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, transferBufferBytes)
		return &b
	},
}

func acquireHLSCopyBuf() *[]byte {
	return hlsCopyBufPool.Get().(*[]byte)
}

func releaseHLSCopyBuf(bp *[]byte) {
	if bp == nil || cap(*bp) != transferBufferBytes {
		return
	}
	*bp = (*bp)[:transferBufferBytes]
	hlsCopyBufPool.Put(bp)
}
