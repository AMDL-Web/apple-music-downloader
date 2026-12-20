package listening

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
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

func TestRenditionForSlotPreservesFallbackLevel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		base       playerstate.Stream
		slot       string
		wantAsk    string
		wantLevel  string
		wantAtmos  string
		wantPolicy playback.QualityMode
	}{
		{
			name:      "default hires + atmos ec3",
			base:      playerstate.Stream{},
			slot:      playerstate.SlotAtmosEC3,
			wantAsk:   "hires+ec3",
			wantLevel: "hires",
			wantAtmos: playback.AtmosEC3,
		},
		{
			name:      "lossless + atmos binaural",
			base:      playerstate.Stream{Level: "lossless"},
			slot:      playerstate.SlotAtmosBinaural,
			wantAsk:   "lossless+headphones",
			wantLevel: "lossless",
			wantAtmos: playback.AtmosHeadphones,
		},
		{
			name:       "efficient + atmos downmix with stable policy",
			base:       playerstate.Stream{Level: "efficient", Policy: "stable"},
			slot:       playerstate.SlotAtmosDownmix,
			wantAsk:    "efficient+speakers",
			wantLevel:  "efficient",
			wantAtmos:  playback.AtmosSpeakers,
			wantPolicy: playback.PreferStability,
		},
		{
			name:      "manual stereo slot does not re-enable atmos",
			base:      playerstate.Stream{Level: "hires", Atmos: "ec3"},
			slot:      playerstate.SlotLossless,
			wantAsk:   "lossless",
			wantLevel: "lossless",
			wantAtmos: playback.AtmosOff,
		},
		{
			name:      "manual high slot stays high",
			base:      playerstate.Stream{Level: "hires"},
			slot:      playerstate.SlotHigh,
			wantAsk:   "high",
			wantLevel: "high",
			wantAtmos: playback.AtmosOff,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotAsk, gotPolicy := renditionForSlot(tc.base, tc.slot)
			if gotAsk != tc.wantAsk || gotPolicy.Mode != tc.wantPolicy {
				t.Fatalf("renditionForSlot(%+v, %q) = (%q, %+v), want (%q, %q)",
					tc.base, tc.slot, gotAsk, gotPolicy, tc.wantAsk, tc.wantPolicy)
			}
			level, atmos := playback.SplitAsk(gotAsk)
			if level != tc.wantLevel || atmos != tc.wantAtmos {
				t.Fatalf("SplitAsk(%q) = (%q, %q), want (%q, %q)",
					gotAsk, level, atmos, tc.wantLevel, tc.wantAtmos)
			}
		})
	}
}

func TestAtmosSwitchInheritsFallbackLevelOnNextTrack(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to generate fixture audio")
	}
	dir := t.TempDir()
	track1 := filepath.Join(dir, "track1.m4a")
	atmos1 := filepath.Join(dir, "track1-atmos.flac")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "10", "-c:a", "alac", track1,
		"-t", "10", "-c:a", "flac", atmos1).CombinedOutput(); err != nil {
		t.Fatalf("generate fixture audio: %v: %s", err, out)
	}
	fi, err := os.Stat(atmos1)
	if err != nil {
		t.Fatal(err)
	}

	nextReqs := make(chan playback.Request, 8)
	session := fixtureSession("fixture", "11", "22")
	session.resolve = func(ctx context.Context, req playback.Request, _ bool) (*playback.Stream, error) {
		switch req.ID {
		case "11":
			open := func(context.Context, http.Header) (*http.Response, error) {
				f, err := os.Open(atmos1)
				if err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Body: f, ContentLength: fi.Size()}, nil
			}
			return &playback.Stream{Open: open, Type: "flac", Codec: "flac", Quality: req.Quality, Size: fi.Size()}, nil
		case "22":
			nextReqs <- req
			<-ctx.Done()
			return nil, ctx.Err()
		default:
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	r := runQueue(t, session, Start{
		IDs:   []string{"11", "22"},
		Files: map[string][]string{"11": {track1}},
		Cache: t.TempDir(),
	})
	timeout := time.After(10 * time.Second)
	wait := func(match func(Status) bool) Status {
		t.Helper()
		for {
			select {
			case st, ok := <-r.status:
				if !ok {
					t.Fatal("queue closed unexpectedly")
				}
				if st.Failure != "" {
					t.Fatalf("playback failed: %+v", st)
				}
				if match(st) {
					return st
				}
			case <-timeout:
				t.Fatal("timed out waiting for playback state")
			}
		}
	}

	wait(func(st Status) bool { return st.ID == "11" && st.Playing })
	// Wait for the initial pre-switch prefetch of track 2 so the post-switch
	// channel only observes requests issued after enabling Atmos on track 1.
	select {
	case req := <-nextReqs:
		if !req.Ahead || req.Quality != "hires" {
			t.Fatalf("initial track 2 prefetch = (%q, ahead=%v), want (hires, ahead=true)", req.Quality, req.Ahead)
		}
	case <-timeout:
		t.Fatal("timed out waiting for initial track 2 prefetch")
	}
	r.commands <- Command{
		Action:       "switchStream",
		StreamSwitch: &playerstate.StreamSwitch{Slot: playerstate.SlotAtmosEC3},
		SwitchID:     1,
	}
	wait(func(st Status) bool { return st.SwitchID == 1 && !st.Switching && st.Codec == "flac" })
	// Advance to track 2; its resolver request must combine Atmos with the
	// configured Hi-Res fallback tier ("hires+ec3"), never standalone "atmos-ec3"
	// (which playback.SplitAsk maps to "high" / AAC-256).
	r.commands <- Command{Action: "next", SelectionID: 1}
	for {
		select {
		case req := <-nextReqs:
			if req.Ahead {
				// The refreshed prefetch after the Atmos switch must keep hires+ec3.
				if req.Quality != "hires+ec3" {
					t.Fatalf("prefetched track 2 quality = %q, want hires+ec3", req.Quality)
				}
				continue
			}
			if req.Quality != "hires+ec3" || req.Policy.Mode != playback.PreferQuality {
				t.Fatalf("track 2 resolve = (%q, %+v), want (hires+ec3, PreferQuality)", req.Quality, req.Policy)
			}
			level, atmos := playback.SplitAsk(req.Quality)
			if level != "hires" || atmos != playback.AtmosEC3 {
				t.Fatalf("SplitAsk(%q) = (%q, %q), want (hires, ec3)", req.Quality, level, atmos)
			}
			return
		case <-timeout:
			t.Fatal("timed out waiting for track 2 resolution")
		}
	}
}
