package artwork

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/ui"
)

func drainPosted(posted chan func()) int {
	n := 0
	for {
		select {
		case fn := <-posted:
			fn()
			n++
		default:
			return n
		}
	}
}

// TestHoldOverSlotCapDoesNotCancelOrStarve verifies that holding more than
// slots (6) covers in a retained view without ever calling Get loads all of
// them into their per-entry Signals with zero cancellations, and that
// releasing stalled holds frees slots immediately for newly held covers.
func TestHoldOverSlotCapDoesNotCancelOrStarve(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	pic := photo(t, 16)
	synctest.Test(t, func(t *testing.T) {
		var canceled atomic.Int32
		cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/stalled/") {
				<-r.Context().Done()
				canceled.Add(1)
				return
			}
			time.Sleep(20 * time.Millisecond)
			if r.Context().Err() != nil {
				canceled.Add(1)
				return
			}
			_, _ = w.Write(pic)
		})}
		win := newWindow(t, cdn)
		win.c.now = time.Now

		const count = 12
		sigs := make([]*ui.Signal[ui.ImageSource], count)
		rels := make([]func(), count)
		for i := range count {
			tpl := fmt.Sprintf("%s/grid/%02d/{w}x{h}bb.jpg", cdnURL, i)
			sigs[i], rels[i] = win.c.Hold(tpl, 200)
		}
		defer func() {
			for _, rel := range rels {
				rel()
			}
		}()

		for range 40 {
			synctest.Wait()
			drainPosted(win.posted)
			loaded := 0
			for _, s := range sigs {
				if s.Peek() != nil {
					loaded++
				}
			}
			if loaded == count {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		for i, s := range sigs {
			if s.Peek() == nil {
				t.Fatalf("cover %d never loaded into its Signal", i)
			}
		}
		if got := canceled.Load(); got != 0 {
			t.Errorf("canceled %d held covers, want 0", got)
		}

		// Now hold 6 stalled covers, release them, and hold 6 active covers:
		// releasing must immediately make stalled covers eligible for cancel
		// in pump without waiting for Get.
		stalledRels := make([]func(), slots)
		for i := range slots {
			_, stalledRels[i] = win.c.Hold(fmt.Sprintf("%s/stalled/%02d/{w}x{h}bb.jpg", cdnURL, i), 200)
		}
		nextSigs := make([]*ui.Signal[ui.ImageSource], slots)
		nextRels := make([]func(), slots)
		for i := range slots {
			stalledRels[i]()
			nextSigs[i], nextRels[i] = win.c.Hold(fmt.Sprintf("%s/fresh/%02d/{w}x{h}bb.jpg", cdnURL, i), 200)
		}
		defer func() {
			for _, rel := range nextRels {
				rel()
			}
		}()

		for range 40 {
			synctest.Wait()
			drainPosted(win.posted)
			loaded := 0
			for _, s := range nextSigs {
				if s.Peek() != nil {
					loaded++
				}
			}
			if loaded == slots {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		for i, s := range nextSigs {
			if s.Peek() == nil {
				t.Fatalf("fresh cover %d never loaded after releasing stalled holds", i)
			}
		}
		if got := canceled.Load(); got != slots {
			t.Errorf("canceled %d stalled covers, want %d", got, slots)
		}
	})
}

// TestHeldFailedCoverRetriesWithoutGet verifies that a held cover whose first
// fetch fails retries automatically via its per-entry timer without any Get
// calls and delivers the decoded image into the exact same Signal, even if
// sweep runs while it is held.
func TestHeldFailedCoverRetriesWithoutGet(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	pic := photo(t, 16)
	synctest.Test(t, func(t *testing.T) {
		var hits atomic.Int32
		cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write(pic)
		})}
		win := newWindow(t, cdn)
		win.c.now = time.Now

		tpl := cdnURL + "/retry/{w}x{h}bb.jpg"
		sig, rel := win.c.Hold(tpl, 200)
		defer rel()

		// Wait for initial failure to post back.
		synctest.Wait()
		drainPosted(win.posted)
		if sig.Peek() != nil {
			t.Fatal("expected nil after initial 503 failure")
		}
		if hits.Load() != 1 {
			t.Fatalf("hits after first attempt = %d, want 1", hits.Load())
		}

		// A sweep while held must not delete the failed entry or its Signal.
		win.c.sweep(time.Now().Add(failedRelease + time.Minute))
		k, b := Key(tpl, 200)
		if win.c.entries[coverKey{k, b}] == nil {
			t.Fatal("sweep deleted a held failed entry")
		}

		// Advance virtual clock past retryFirst: retry timer fires without Get.
		time.Sleep(retryFirst + 50*time.Millisecond)
		for range 20 {
			synctest.Wait()
			drainPosted(win.posted)
			if sig.Peek() != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if sig.Peek() == nil {
			t.Fatal("held cover did not auto-retry into its existing Signal")
		}
		if hits.Load() != 2 {
			t.Errorf("hits = %d, want 2", hits.Load())
		}
	})
}

// TestReleaseDecodedAndResumeDeliversToExistingSignal verifies the hide-to-tray
// lifecycle: Pause + ReleaseDecoded drops RAM bytes and sets held Signals to
// nil without removing held entries, and Resume reloads from disk into the
// exact same Signal with zero extra network fetches.
func TestReleaseDecodedAndResumeDeliversToExistingSignal(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	pic := photo(t, 16)
	var hits atomic.Int32
	cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(pic)
	})}

	dir := t.TempDir()
	posted := make(chan func(), 64)
	c := NewWith(func(fn func()) { posted <- fn }, cdn).WithDisk(dir)

	tpl := cdnURL + "/tray/{w}x{h}bb.jpg"
	sig, rel := c.Hold(tpl, 200)
	defer rel()

	deadline := time.After(5 * time.Second)
	for sig.Peek() == nil {
		select {
		case fn := <-posted:
			fn()
		case <-deadline:
			t.Fatal("initial cover never loaded")
		}
	}
	if c.bytes == 0 {
		t.Fatal("expected decoded bytes > 0 after load")
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}

	c.Pause()
	c.ReleaseDecoded()
	if c.bytes != 0 {
		t.Fatalf("c.bytes after ReleaseDecoded = %d, want 0", c.bytes)
	}
	if sig.Peek() != nil {
		t.Fatal("held Signal should be cleared to nil on ReleaseDecoded")
	}
	if c.Peek(tpl, 200) != nil {
		t.Fatal("Peek should return nil after ReleaseDecoded")
	}

	c.Resume()
	deadline = time.After(5 * time.Second)
	for sig.Peek() == nil {
		select {
		case fn := <-posted:
			fn()
		case <-deadline:
			t.Fatal("resumed cover never reloaded into existing Signal")
		}
	}
	if hits.Load() != 1 {
		t.Errorf("Resume fetched from network (%d hits), expected disk cache hit", hits.Load())
	}
}

// TestHoldPresignedURLRotationSharesEntry verifies that presigned URLs whose
// X-Amz-Signature rotates map to the same Key and share one entry & Signal.
func TestHoldPresignedURLRotationSharesEntry(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	pic := photo(t, 16)
	var hits atomic.Int32
	cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(pic)
	})}

	posted := make(chan func(), 64)
	c := NewWith(func(fn func()) { posted <- fn }, cdn)

	u1 := cdnURL + "/sq-mq/99/image?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=aaaa"
	u2 := cdnURL + "/sq-mq/99/image?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=bbbb"
	k1, b1 := Key(u1, 128)
	k2, b2 := Key(u2, 512)
	if k1 != k2 || b1 != 0 || b2 != 0 {
		t.Fatalf("Key mismatch: (%q,%d) vs (%q,%d)", k1, b1, k2, b2)
	}

	s1, r1 := c.Hold(u1, 128)
	s2, r2 := c.Hold(u2, 512)
	defer r1()
	defer r2()
	if s1 != s2 {
		t.Fatal("presigned URLs with different signatures created separate Signals")
	}
	deadline := time.After(5 * time.Second)
	for s1.Peek() == nil {
		select {
		case fn := <-posted:
			fn()
		case <-deadline:
			t.Fatal("presigned cover never loaded")
		}
	}
	if hits.Load() != 1 {
		t.Errorf("hits = %d, want 1", hits.Load())
	}
}

// TestPausedCacheStartsZeroFetchesUntilResumed verifies that Hold while paused
// registers holders without starting any HTTP fetches until Resume is called.
func TestPausedCacheStartsZeroFetchesUntilResumed(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	pic := photo(t, 16)
	var hits atomic.Int32
	cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(pic)
	})}
	posted := make(chan func(), 64)
	c := NewWith(func(fn func()) { posted <- fn }, cdn)
	c.Pause()

	var sigs []*ui.Signal[ui.ImageSource]
	for i := range 4 {
		sig, rel := c.Hold(fmt.Sprintf("%s/paused/%02d/{w}x{h}bb.jpg", cdnURL, i), 128)
		defer rel()
		sigs = append(sigs, sig)
	}
	drainPosted(posted)
	if c.running != 0 || hits.Load() != 0 {
		t.Fatalf("paused cache started fetches: running=%d hits=%d", c.running, hits.Load())
	}

	c.Resume()
	deadline := time.After(5 * time.Second)
	for {
		loaded := 0
		for _, s := range sigs {
			if s.Peek() != nil {
				loaded++
			}
		}
		if loaded == len(sigs) {
			break
		}
		select {
		case fn := <-posted:
			fn()
		case <-deadline:
			t.Fatalf("after Resume only %d/%d covers loaded", loaded, len(sigs))
		}
	}
	if hits.Load() != 4 {
		t.Errorf("hits = %d, want 4", hits.Load())
	}
}

// TestBrowsing500HeldCoversTriggersReleasePixelsOnSweep verifies that browsing
// 500 covers purely through Hold/release (with zero Get calls) schedules sweep
// and calls ReleasePixels on offscreen covers while keeping active holds intact.
func TestBrowsing500HeldCoversTriggersReleasePixelsOnSweep(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	pic := pngBytes(t)
	cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(pic)
	})}

	posted := make(chan func(), 1024)
	clock := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	c := NewWith(func(fn func()) { posted <- fn }, cdn).WithClock(func() time.Time { return clock })

	// Keep one cover actively held throughout the entire browse session.
	activeTpl := cdnURL + "/active/{w}x{h}bb.jpg"
	activeSig, activeRel := c.Hold(activeTpl, 128)
	defer activeRel()
	for activeSig.Peek() == nil {
		fn := <-posted
		fn()
	}

	const total = 500
	for i := range total {
		tpl := fmt.Sprintf("%s/browse/%03d/{w}x{h}bb.jpg", cdnURL, i)
		sig, rel := c.Hold(tpl, 128)
		for sig.Peek() == nil {
			fn := <-posted
			fn()
		}
		rel()
		// Advance clock ~200ms per cover so 500 covers span > sweepEvery (1m).
		clock = clock.Add(200 * time.Millisecond)
		drainPosted(posted)
	}
	// Advance past shownLately + sweepEvery on a final release to guarantee sweep runs.
	clock = clock.Add(sweepEvery + shownLately + time.Second)
	sigFinal, relFinal := c.Hold(cdnURL+"/final/{w}x{h}bb.jpg", 128)
	for sigFinal.Peek() == nil {
		fn := <-posted
		fn()
	}
	relFinal()
	drainPosted(posted)

	ak, ab := Key(activeTpl, 128)
	if ae := c.entries[coverKey{ak, ab}]; ae == nil || ae.pixelsReleased {
		t.Fatalf("actively held cover had pixels released or was evicted: %+v", ae)
	}
	releasedCount := 0
	for i := range total {
		k, b := Key(fmt.Sprintf("%s/browse/%03d/{w}x{h}bb.jpg", cdnURL, i), 128)
		if e := c.entries[coverKey{k, b}]; e != nil && e.pixelsReleased {
			releasedCount++
		}
	}
	if releasedCount < 400 {
		t.Errorf("expected offscreen covers to have ReleasePixels run via sweep, got %d/%d", releasedCount, total)
	}
}

// TestReleaseDecodedAndRecreateIgnoresStaleFetchCallback verifies that a stale
// in-flight fetch callback from an entry deleted by ReleaseDecoded cannot clear
// running/loading state or re-enqueue a recreated entry that shares the same
// coverKey and initial gen=1.
func TestReleaseDecodedAndRecreateIgnoresStaleFetchCallback(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	pic := photo(t, 16)

	var hits atomic.Int32
	req1Started := make(chan struct{})
	req1Finish := make(chan struct{})
	req2Started := make(chan struct{})
	req2Finish := make(chan struct{})

	cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch hits.Add(1) {
		case 1:
			close(req1Started)
			<-r.Context().Done()
			<-req1Finish
		case 2:
			close(req2Started)
			<-req2Finish
			_, _ = w.Write(pic)
		default:
			_, _ = w.Write(pic)
		}
	})}

	posted := make(chan func(), 64)
	c := NewWith(func(fn func()) { posted <- fn }, cdn)
	tpl := cdnURL + "/recreate/{w}x{h}bb.jpg"
	k, b := Key(tpl, 200)
	ck := coverKey{k, b}

	// Start request 1 (entry1, gen=1), leave the view, and hide to tray.
	_, rel1 := c.Hold(tpl, 200)
	<-req1Started
	entry1 := c.entries[ck]
	rel1()
	c.ReleaseDecoded()
	if c.entries[ck] != nil {
		t.Fatal("ReleaseDecoded should remove unheld entry")
	}

	// Re-open the same cover before request 1's canceled callback returns:
	// entry2 is a new *entry whose initial fetch also has gen=1.
	sig2, rel2 := c.Hold(tpl, 200)
	defer rel2()
	<-req2Started
	entry2 := c.entries[ck]
	if entry2 == nil || entry2 == entry1 || entry2.gen != 1 {
		t.Fatalf("expected fresh entry2 with gen=1, got %p (entry1=%p) gen=%d", entry2, entry1, entry2.gen)
	}

	// Release request 1's canceled callback and run it on the UI thread.
	close(req1Finish)
	select {
	case fn := <-posted:
		fn()
	case <-time.After(5 * time.Second):
		t.Fatal("stale request 1 callback never posted")
	}

	if !entry2.running || !entry2.loading {
		t.Fatalf("stale callback clobbered entry2 state: running=%v loading=%v", entry2.running, entry2.loading)
	}
	if len(c.queue) != 0 {
		t.Fatalf("stale callback re-enqueued cover: queue=%d", len(c.queue))
	}

	// Now let request 2 finish cleanly into sig2 with no duplicate fetch.
	close(req2Finish)
	deadline := time.After(5 * time.Second)
	for sig2.Peek() == nil {
		select {
		case fn := <-posted:
			fn()
		case <-deadline:
			t.Fatal("request 2 never delivered decoded image")
		}
	}
	if got := hits.Load(); got != 2 {
		t.Errorf("total CDN hits = %d, want 2 (no duplicate fetch)", got)
	}
}

// TestHoldUsesDecodedBucketPreviewUntilTargetLoads verifies that Hold
// synchronously initializes its Signal from any already-decoded bucket of the
// same artwork (both downscaling e.g. 512->128 and upscaling e.g. 128->512),
// protects the borrowed bitmap from idle pixel release while the target bucket
// loads, and seamlessly swaps onto the exact same Signal once decoded.
func TestHoldUsesDecodedBucketPreviewUntilTargetLoads(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	pic512 := photo(t, 64)
	pic128 := photo(t, 16)

	blockSmall := make(chan struct{})
	cdn := memLink{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "128x128") {
			select {
			case <-blockSmall:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write(pic128)
			return
		}
		_, _ = w.Write(pic512)
	})}

	clock := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	posted := make(chan func(), 128)
	c := NewWith(func(fn func()) { posted <- fn }, cdn).WithClock(func() time.Time { return clock })

	tpl := cdnURL + "/bucket-fallback/{w}x{h}bb.jpg"
	sig512, rel512 := c.Hold(tpl, 512)
	for sig512.Peek() == nil || c.running != 0 {
		(<-posted)()
	}
	bm512 := sig512.Peek()
	bytesBefore := c.bytes

	// Holding 80px (128px bucket) while 128px HTTP is blocked immediately
	// returns the already-decoded 512px bitmap on the Signal without double-counting bytes.
	sig128, rel128 := c.Hold(tpl, 80)
	defer rel128()
	if sig128.Peek() != bm512 {
		t.Fatalf("Hold(80) initial Signal = %v, want decoded 512px bitmap %v", sig128.Peek(), bm512)
	}
	if c.Peek(tpl, 80) != nil {
		t.Fatal("Peek(80) should stay nil until 128px bucket finishes decoding")
	}
	if c.bytes != bytesBefore {
		t.Fatalf("borrowed preview changed c.bytes from %d to %d", bytesBefore, c.bytes)
	}

	// Even if 512px unmounts and idle sweep runs while 128px is still blocked,
	// the borrowed 512px bitmap must not have its pixels stripped out from under sig128.
	rel512()
	clock = clock.Add(shownLately + time.Minute)
	c.sweep(clock)
	k, _ := Key(tpl, 512)
	if e512 := c.entries[coverKey{k, 512}]; e512 == nil || e512.pixelsReleased {
		t.Fatalf("sweep released pixels of actively borrowed 512px bitmap: %+v", e512)
	}

	// Unblock 128px: Signal swaps seamlessly to the 128px bitmap and clears borrow ref.
	close(blockSmall)
	for sig128.Peek() == bm512 || c.running != 0 {
		(<-posted)()
	}
	if sig128.Peek() == nil || sig128.Peek() == bm512 {
		t.Fatalf("128px decode did not replace borrowed preview on Signal")
	}
	if len(c.borrowedRefs) != 0 {
		t.Fatalf("borrowedRefs not cleared after target decode: %v", c.borrowedRefs)
	}
	if c.Peek(tpl, 80) != sig128.Peek() {
		t.Fatal("Peek(80) did not match final decoded 128px bitmap")
	}
}
