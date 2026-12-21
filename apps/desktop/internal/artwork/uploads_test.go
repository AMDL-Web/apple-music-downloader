package artwork

import (
	"bytes"
	"fmt"
	"image"
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// One library upload can have a different object path for each track.
// The disk and fetch keys must stay distinct even when the pixels are shared.
func TestUploadedCoverSharesOnlyIdenticalPictures(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	first, second := photo(t, 64), photo(t, 63)
	n := max(len(first), len(second))
	first = append(first, make([]byte, n-len(first))...)
	second = append(second, make([]byte, n-len(second))...)
	if bytes.Equal(first, second) {
		t.Fatal("need distinct photos")
	}
	w := newWindow(t, memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			w.Write(second)
			return
		}
		w.Write(first)
	})})
	signed := func(path string) string { return "https://example.invalid/" + path + "?X-Amz-Signature=a" }
	var sources []string
	for i := range slots * 2 {
		u := signed(fmt.Sprint(i))
		sources = append(sources, u)
		w.c.Get(u, 128)
	}
	other := signed("other")
	w.c.Get(other, 128)
	for w.c.running != 0 {
		(<-w.posted)()
	}
	a, b := w.c.Peek(sources[0], 128), w.c.Peek(other, 128)
	if a == nil || b == nil || a == b {
		t.Fatal("merged different covers with the same encoded size")
	}
	for _, u := range sources[1:] {
		if w.c.Peek(u, 128) != a {
			t.Fatal("decoded a copy for each of the identical per-song uploads")
		}
	}
	if w.c.bytes != decodedBytes(a)+decodedBytes(b) {
		t.Fatalf("shared covers charged %d decoded bytes", w.c.bytes)
	}
	sig, release := w.c.Hold(sources[0], 128)
	defer release()
	w.c.keep = 1
	w.clock = w.clock.Add(time.Minute)
	w.c.Get(sources[0], 128)
	w.c.sweep(w.clock)
	drainPosted(w.posted)
	if sig.Peek() != a || w.c.bytes != decodedBytes(a) {
		t.Fatal("evicting copies released a visible cover")
	}
	w.c.ReleaseDecoded()
	if w.c.bytes != 0 {
		t.Fatal("failed to release shared covers")
	}
	getOnce(t, w.c, w.posted, sources[0], 128)
	if got := w.c.Peek(sources[0], 128); got == nil || got == a {
		t.Error("used stale pixels after releasing decoded covers")
	}
}

func TestRawDedupeDigestIndexAndCleanup(t *testing.T) {
	t.Parallel()
	c := NewWith(nil, http.DefaultTransport)
	bodyA := bytes.Repeat([]byte("a"), 128)
	bodyB := bytes.Repeat([]byte("b"), 128)
	u1 := "https://example.invalid/1?X-Amz-Signature=1"
	u2 := "https://example.invalid/2?X-Amz-Signature=2"
	u3 := "https://example.invalid/3?X-Amz-Signature=3"

	c.putRaw(u1, 0, bodyA)
	c.putRaw(u2, 0, bytes.Clone(bodyA))
	c.putRaw(u3, 0, bodyB)

	k1, _ := Key(u1, 0)
	k2, _ := Key(u2, 0)
	k3, _ := Key(u3, 0)
	if c.raw[k1].original != c.raw[k2].original {
		t.Fatal("identical presigned bodies did not share original via digest index")
	}
	if c.raw[k1].original == c.raw[k3].original {
		t.Fatal("distinct same-length presigned bodies were merged")
	}
	if len(c.rawIndex) != 2 {
		t.Fatalf("rawIndex len = %d, want 2", len(c.rawIndex))
	}

	c.rawMu.Lock()
	c.dropRaw(k1)
	if len(c.rawIndex) != 2 {
		c.rawMu.Unlock()
		t.Fatalf("rawIndex dropped shared original while ref still held: len=%d", len(c.rawIndex))
	}
	c.dropRaw(k2)
	c.dropRaw(k3)
	c.rawMu.Unlock()

	if len(c.rawIndex) != 0 || c.rawHead != "" || c.rawTail != "" || c.rawBytes != 0 {
		t.Fatalf("cleanup left state: index=%d head=%q tail=%q bytes=%d", len(c.rawIndex), c.rawHead, c.rawTail, c.rawBytes)
	}
}

func TestSweepEvictsInBoundedBatches(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	w := newWindow(t, http.DefaultTransport)
	c := w.c
	c.keep = 1
	total := sweepBatchLimit + 4
	for i := range total {
		bm := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
		k := coverKey{template: fmt.Sprintf("%s/batch-%d", cdnURL, i), px: 64}
		e := &entry{
			img:   bm,
			bytes: decodedBytes(bm),
			used:  w.clock.Add(time.Duration(i) * time.Millisecond),
		}
		c.entries[k] = e
		c.retainCover(bm)
	}
	w.clock = w.clock.Add(shownLately + time.Second)

	c.sweep(w.clock)
	if got := len(c.entries); got != total-sweepBatchLimit {
		t.Fatalf("after first sweep pass entries = %d, want %d", got, total-sweepBatchLimit)
	}
	drainPosted(w.posted)
	if len(c.entries) != 0 || c.bytes != 0 {
		t.Fatalf("after follow-up sweep entries=%d bytes=%d, want 0", len(c.entries), c.bytes)
	}
}
