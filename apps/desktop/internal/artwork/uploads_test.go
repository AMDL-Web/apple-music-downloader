package artwork

import (
	"bytes"
	"fmt"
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
