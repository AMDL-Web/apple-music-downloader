package listening

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player/audio"
)

type fakePreviewVoice struct {
	mu       sync.Mutex
	startErr error
	playing  bool
	loop     bool
	vol      float64
	starts   int
	pauses   int
	closes   int
	closed   bool
}

func (v *fakePreviewVoice) Start(time.Duration) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.starts++
	if v.startErr != nil {
		return v.startErr
	}
	v.playing = true
	return nil
}

func (v *fakePreviewVoice) Pause() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.pauses++
	v.playing = false
}

func (v *fakePreviewVoice) Close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closes++
	v.playing = false
	v.closed = true
}

func (v *fakePreviewVoice) SetLoop(loop bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.loop = loop
}

func (v *fakePreviewVoice) SetVolume(vol float64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.vol = vol
}

func (v *fakePreviewVoice) Volume() float64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.vol
}

func (v *fakePreviewVoice) Playing() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.playing
}

func (v *fakePreviewVoice) snapshot() (playing, loop, closed bool, vol float64, starts, closes int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.playing, v.loop, v.closed, v.vol, v.starts, v.closes
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

func TestPreviewLRUEvictionBoundedCompressedBytes(t *testing.T) {
	t.Parallel()
	lru := newPreviewLRU(100)
	lru.put("u1", bytes.Repeat([]byte("a"), 40))
	lru.put("u2", bytes.Repeat([]byte("b"), 40))
	// Touch u1 so u2 becomes least recently used.
	if _, ok := lru.get("u1"); !ok {
		t.Fatal("u1 missing after put")
	}
	// Adding 40 bytes pushes total to 120 > 100, evicting u2 (not u1).
	lru.put("u3", bytes.Repeat([]byte("c"), 40))
	if lru.contains("u2") {
		t.Fatal("expected u2 to be evicted as LRU")
	}
	if !lru.contains("u1") || !lru.contains("u3") {
		t.Fatal("expected u1 and u3 to remain cached")
	}
	if lru.curBytes != 80 {
		t.Fatalf("curBytes = %d, want 80", lru.curBytes)
	}
	// Oversized entry (> maxBytes) must not evict valid entries or be stored.
	lru.put("huge", bytes.Repeat([]byte("z"), 101))
	if lru.contains("huge") || lru.curBytes != 80 {
		t.Fatalf("oversized entry corrupted LRU: contains=%v curBytes=%d", lru.contains("huge"), lru.curBytes)
	}
}

func TestAssignSlidePreviewsDeduplicatesAndFallsBack(t *testing.T) {
	t.Parallel()
	got := AssignSlidePreviews([]SlidePreviewRequest{
		{SlideKey: "cover"}, // silent slide
		{
			SlideKey: "topSong",
			Candidates: []PreviewCandidate{
				{TrackID: "t1", URL: "https://example.test/t1.m4a"},
			},
		},
		{
			SlideKey: "topArtist",
			Candidates: []PreviewCandidate{
				{TrackID: "t1", URL: "https://example.test/t1.m4a"}, // already used
				{TrackID: "t2", URL: "https://example.test/t2.m4a"}, // should be chosen
			},
		},
		{
			SlideKey: "topAlbum",
			Candidates: []PreviewCandidate{
				{TrackID: "t1", URL: "https://example.test/t1.m4a"},
				{TrackID: "t2", URL: "https://example.test/t2.m4a"},
				// All exhausted: must fall back to first playable candidate (t1).
			},
		},
		{
			SlideKey: "minutes",
			Candidates: []PreviewCandidate{
				{TrackID: "t_empty", URL: ""},
				{URL: "https://example.test/no-id.m4a"},
			},
		},
		{SlideKey: "share"}, // silent slide
	})

	want := []AssignedSlidePreview{
		{SlideKey: "cover"},
		{SlideKey: "topSong", TrackID: "t1", URL: "https://example.test/t1.m4a"},
		{SlideKey: "topArtist", TrackID: "t2", URL: "https://example.test/t2.m4a"},
		{SlideKey: "topAlbum", TrackID: "t1", URL: "https://example.test/t1.m4a"},
		{SlideKey: "minutes", TrackID: "", URL: "https://example.test/no-id.m4a"},
		{SlideKey: "share"},
	}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("slide[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestPreviewDeckCrossfadeMuteBackgroundPauseAndExclusive(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mp4")
		_, _ = w.Write([]byte("fake-m4a:" + r.URL.Path))
	}))
	defer srv.Close()

	var mu sync.Mutex
	var created []*fakePreviewVoice
	var nextStartErr error

	var exclusiveCalls atomic.Int32
	deck := NewPreviewDeck(PreviewDeckOptions{
		Transport: srv.Client().Transport,
		MaxVolume: 0.50,
		FadeDur:   60 * time.Millisecond,
		FadeTick:  5 * time.Millisecond,
		OnExclusive: func() {
			exclusiveCalls.Add(1)
		},
		newVoice: func([]byte) (previewVoice, error) {
			mu.Lock()
			err := nextStartErr
			v := &fakePreviewVoice{startErr: err}
			created = append(created, v)
			mu.Unlock()
			return v, nil
		},
	})
	defer deck.Close()

	// 1. Start track A and fade up to 0.50 with looping enabled.
	deck.PlayURL(context.Background(), srv.URL+"/a.m4a")
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		if len(created) < 1 {
			return false
		}
		playing, loop, _, vol, _, _ := created[0].snapshot()
		return playing && loop && vol >= 0.49
	}, "track A did not fade in to maxVolume")

	// 2. Crossfade to track B: A must fade out and close cleanly; B reaches 0.50.
	deck.PlayURL(context.Background(), srv.URL+"/b.m4a")
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		if len(created) < 2 {
			return false
		}
		_, _, aClosed, aVol, _, _ := created[0].snapshot()
		bPlaying, bLoop, _, bVol, _, _ := created[1].snapshot()
		return aClosed && aVol == 0 && bPlaying && bLoop && bVol >= 0.49
	}, "crossfade A->B did not settle cleanly")

	// 3. Mute zeroes volume and pauses; unmute resumes and fades back up.
	deck.SetMuted(true)
	if !deck.Muted() {
		t.Fatal("Muted() = false after SetMuted(true)")
	}
	playing, _, _, vol, _, _ := created[1].snapshot()
	if playing || vol != 0 {
		t.Fatalf("muted voice state: playing=%v vol=%.2f, want false/0", playing, vol)
	}
	deck.SetMuted(false)
	waitUntil(t, 2*time.Second, func() bool {
		p, _, _, v, _, _ := created[1].snapshot()
		return p && v >= 0.49
	}, "unmute did not resume and fade back in")

	// 4. Background pause pauses cleanly and resumes when visible again.
	deck.SetBackgroundPaused(true)
	if !deck.BackgroundPaused() {
		t.Fatal("BackgroundPaused() = false after SetBackgroundPaused(true)")
	}
	if p, _, _, v, _, _ := created[1].snapshot(); p || v != 0 {
		t.Fatalf("background-paused voice state: playing=%v vol=%.2f, want false/0", p, v)
	}
	deck.SetBackgroundPaused(false)
	waitUntil(t, 2*time.Second, func() bool {
		p, _, _, v, _, _ := created[1].snapshot()
		return p && v >= 0.49
	}, "background resume did not fade back in")

	// 5. Exclusive audio error mutes, flags ExclusiveBlocked, fires callback,
	// closes overlapping voices, and refuses concurrent retries.
	mu.Lock()
	nextStartErr = audio.ErrExclusive
	mu.Unlock()
	deck.PlayURL(context.Background(), srv.URL+"/c.m4a")
	waitUntil(t, 2*time.Second, func() bool {
		return deck.ExclusiveBlocked() && deck.Muted() && exclusiveCalls.Load() == 1
	}, "ErrExclusive did not set ExclusiveBlocked + Muted + invoke callback")

	// Subsequent PlayURL while blocked must not decode or retry Start(0).
	mu.Lock()
	countBefore := len(created)
	mu.Unlock()
	deck.PlayURL(context.Background(), srv.URL+"/d.m4a")
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	countAfter := len(created)
	mu.Unlock()
	if countAfter != countBefore {
		t.Fatalf("PlayURL while ExclusiveBlocked created %d new voices, want 0", countAfter-countBefore)
	}
}

func TestPreviewDeckPrefetchConcurrencyAndCancellation(t *testing.T) {
	t.Parallel()
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var canceled atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{}, 8)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			_, _ = w.Write([]byte("compressed-m4a-bytes"))
		case <-r.Context().Done():
			canceled.Add(1)
		}
	}))
	defer srv.Close()

	var decodeCalls atomic.Int32
	deck := NewPreviewDeck(PreviewDeckOptions{
		Transport: srv.Client().Transport,
		newVoice: func([]byte) (previewVoice, error) {
			decodeCalls.Add(1)
			return &fakePreviewVoice{}, nil
		},
	})

	// Launch 4 unique URLs: concurrency must stay <= 2 and decodeCalls must stay 0.
	deck.Prefetch([]string{
		srv.URL + "/1.m4a",
		srv.URL + "/2.m4a",
		srv.URL + "/3.m4a",
		srv.URL + "/4.m4a",
		srv.URL + "/1.m4a", // duplicate
	})

	// Wait until 2 requests are active, then verify no 3rd enters concurrently.
	for range 2 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for prefetch requests to start")
		}
	}
	time.Sleep(25 * time.Millisecond)
	if got := maxInFlight.Load(); got > previewPrefetchParallel {
		t.Fatalf("prefetch concurrency peaked at %d, want <= %d", got, previewPrefetchParallel)
	}
	if got := decodeCalls.Load(); got != 0 {
		t.Fatalf("Prefetch decoded %d tracks, want 0 (compressed bytes only)", got)
	}

	// Close must cancel active HTTP fetches promptly without hanging.
	done := make(chan struct{})
	go func() {
		deck.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("deck.Close() hung waiting for canceled prefetch requests")
	}
	waitUntil(t, 2*time.Second, func() bool {
		return canceled.Load() >= 2
	}, "expected Close() to cancel in-flight prefetch HTTP requests")
	close(release)
}
