package listening

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"

	"amdl/apps/desktop/internal/playerstate"
)

// Exercise the command channels and SDK without an account or output device.
func TestSkipBlockedStart(t *testing.T) {
	t.Parallel()
	var resolving atomic.Int32
	requests := make(chan playback.Request, 16)
	start := Start{IDs: []string{"11", "22", "33"}}
	session := fixtureSession("fixture", start.IDs...)
	session.resolve = func(ctx context.Context, req playback.Request, _ bool) (*playback.Stream, error) {
		resolving.Add(1)
		defer resolving.Add(-1)
		requests <- req
		<-ctx.Done()
		return nil, ctx.Err()
	}
	r := runQueue(t, session, start)
	want := func(id string, stream playerstate.Stream) {
		t.Helper()
		quality, policy := stream.Rendition()
		select {
		case got := <-requests:
			if got.ID != id || got.Quality != quality || got.Policy != policy || got.Ahead {
				t.Fatalf("got %+v, want song %s with %+v", got, id, stream)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("blocked waiting for song %s", id)
		}
	}
	want("11", playerstate.Stream{Level: "hires"})
	// Changing the profile must not restart the blocked selection. The
	// very next song must carry the new tier, fallback policy and mix.
	prefs := playerstate.AudioPreferences{Stream: playerstate.Stream{Level: "lossless", Policy: "strict", Atmos: "headphones"}}
	r.preferences <- prefs
	r.commands <- Command{Action: "next"}
	want("22", prefs.Stream)
	// Superseded selections may never reach the resolver. The reported
	// occurrences, however, must follow the commands even in a burst.
	for _, command := range []Command{
		{Action: "next"}, {Action: "previous"}, {Action: "previous"},
		{Action: "playAt", Value: 2}, {Action: "repeat", Value: 2}, {Action: "next"},
	} {
		r.commands <- command
	}
	var got []int
	wantOrder := []int{0, 1, 2, 1, 0, 2, 0}
	timeout := time.After(2 * time.Second)
	for len(got) < len(wantOrder) {
		select {
		case st, ok := <-r.status:
			if !ok || st.Failure != "" {
				t.Fatalf("unexpected failure: %+v", st)
			}
			if st.ID != "" && (len(got) == 0 || st.Index != got[len(got)-1]) {
				got = append(got, st.Index)
			}
		case <-timeout:
			t.Fatalf("stalled after %v", got)
		}
	}
	if !slices.Equal(got, wantOrder) {
		t.Fatalf("selections %v, want %v", got, wantOrder)
	}
	r.stop(t)
	if n := resolving.Load(); n != 0 {
		t.Fatalf("%d starts outlived the queue", n)
	}
}

func TestQueueSuccessorAfterJump(t *testing.T) {
	t.Parallel()
	ids := []string{"11", "22", "11", "44"}
	var q playOrder
	q.reorder(len(ids), 0, false)
	q.rotate(ids, 2)
	if q.index(0) != 2 || q.next(0) != 1 || q.next(1) != -1 {
		t.Fatal("jump did not preserve duplicate occurrence or stop at queue end")
	}
	q.repeat = player.RepeatAll
	if q.next(1) != 2 || q.index(q.next(1)) != 0 {
		t.Fatal("automatic handoff should wrap to the first occurrence")
	}
	q.repeat = player.RepeatOne
	if q.next(1) != 1 || q.step(2, 1) != 3 {
		t.Fatal("single repeat must not trap manual skips")
	}
	q.repeat = player.RepeatOff
	published := q.snapshot()
	q.order[0], q.slots.Order[0] = -1, -1
	if published.order[0] != 0 || published.index(0) != 2 {
		t.Fatal("SDK snapshot shared a mutable queue slice")
	}
	q.slots.Order[0] = 2
	q.reorder(len(ids), 2, true)
	if q.index(0) != 0 || q.index(q.next(0)) != 1 {
		t.Fatal("shuffle should keep the decoder and replan its successor")
	}
	current := q.order[2]
	q.rotate(ids, 2)
	if published.index(0) != 2 || published.next(1) != -1 {
		t.Fatal("reorder or rotation mutated an in-flight SDK handoff")
	}
	q.reorder(len(ids), current, false)
	if q.index(0) != current {
		t.Fatal("unshuffle should restore original occurrence after a jump")
	}
}

func TestQueueQualityPreferenceReturnsAfterUnavailableTrack(t *testing.T) {
	t.Parallel()
	ids := []string{"1", "2", "3"}
	order := []int{0, 1, 2}
	preferred := playerstate.StreamSwitch{Slot: playerstate.SlotAtmosEC3}
	legacyOverride := map[int]playerstate.StreamSwitch{
		1: {Slot: playerstate.SlotHigh},
	}

	first := streamOverrideForQueue(0, order, ids, nil, &preferred)
	second := streamOverrideForQueue(1, order, ids, legacyOverride, &preferred)
	third := streamOverrideForQueue(2, order, ids, nil, &preferred)
	for name, got := range map[string]*streamOverride{"first": first, "second": second, "third": third} {
		if got == nil || got.sw != preferred || got.strict {
			t.Fatalf("%s override = %+v, want non-strict queue preference %+v", name, got, preferred)
		}
	}
	// The resolver may fall back for song 2, but that result is not written
	// back to preferred; song 3 must still receive the Atmos preference.
	if third.sw != preferred {
		t.Fatalf("queue preference changed after track fallback: %+v", third.sw)
	}
}
