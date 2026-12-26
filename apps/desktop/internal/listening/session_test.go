package listening

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/eac3"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"
	"github.com/SyngUp/amcore-hiro-go/player/spatial"

	"amdl/apps/desktop/internal/playerstate"
)

// The binding outlives each queue, like a session borrowed from the library.
func fixtureSession(scope string, ids ...string) *boundSession {
	s := &boundSession{ctx: context.Background(), scope: playback.Scope{AccountID: scope}, allowed: make(map[string]bool)}
	for _, id := range ids {
		s.allowed[id] = true
	}
	return s
}

type runningQueue struct {
	commands    chan Command
	preferences chan playerstate.AudioPreferences
	volume      chan float64
	status      chan Status
	cancel      context.CancelFunc
	err         error // read only after status closes
}

func runQueue(t *testing.T, session player.Session, start Start) *runningQueue {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r := &runningQueue{
		commands: make(chan Command, 16), preferences: make(chan playerstate.AudioPreferences, 1),
		volume: make(chan float64, 1), status: make(chan Status, 64), cancel: cancel,
	}
	go func() {
		controls := Controls{Commands: r.commands, Preferences: r.preferences, Volume: r.volume}
		r.err = execute(ctx, session, nil, start, controls, func(st Status) { r.status <- st })
		close(r.status)
	}()
	t.Cleanup(func() {
		r.stop(t)
		if !errors.Is(r.err, context.Canceled) {
			t.Errorf("queue exit: %v, want cancellation", r.err)
		}
	})
	return r
}

func (r *runningQueue) stop(t *testing.T) []Status {
	t.Helper()
	r.cancel()
	var final []Status
	timeout := time.After(3 * time.Second)
	for {
		select {
		case st, ok := <-r.status:
			if !ok {
				return final
			}
			final = append(final, st)
		case <-timeout:
			t.Fatal("queue did not stop after cancellation")
		}
	}
}

func TestStatusOrderIsIndependentOfQueue(t *testing.T) {
	t.Parallel()
	start := Start{IDs: []string{"11", "22"}}
	r := runQueue(t, fixtureSession("", start.IDs...), start)
	timeout := time.After(2 * time.Second)
	for {
		select {
		case st, ok := <-r.status:
			if !ok || st.ID != "11" || st.Index != 0 {
				t.Fatalf("UI mutation changed the queue: %+v", st)
			}
			if st.Order != nil {
				st.Order[0] = -1
				r.volume <- 0.25
			}
			if st.Volume == 0.25 && st.Failure == "account" {
				return
			}
		case <-timeout:
			t.Fatal("missing order, volume update or offline failure")
		}
	}
}

func TestSpatialControlLivePrefsAndTrackReset(t *testing.T) {
	t.Parallel()
	start := Start{
		IDs: []string{"11", "22"},
		AudioPreferences: playerstate.AudioPreferences{
			Spatial: playerstate.SpatialPreferences{Output: "binaural", Head: "D2"},
		},
	}
	r := runQueue(t, fixtureSession("", start.IDs...), start)
	timeout := time.After(3 * time.Second)
	var ctrl *playerstate.SpatialControl
	for ctrl == nil {
		select {
		case st, ok := <-r.status:
			if !ok {
				t.Fatal("queue closed before emitting SpatialControl")
			}
			ctrl = st.Spatial
		case <-timeout:
			t.Fatal("timed out waiting for SpatialControl")
		}
	}
	mix := spatial.ObjectMix{SoloMask: 1 << 2, MuteMask: 1 << 4}
	ctrl.SetObjectMix(mix)
	if got := ctrl.ObjectMix(); got != mix {
		t.Fatalf("ObjectMix = %+v, want %+v", got, mix)
	}
	r.preferences <- playerstate.AudioPreferences{
		Spatial: playerstate.SpatialPreferences{Output: "7.1.4", Head: "D1", Room: "far", Dynamics: true},
	}
	r.commands <- Command{Action: "next", SelectionID: 1}
	for {
		select {
		case st, ok := <-r.status:
			if !ok {
				t.Fatal("queue closed before switching track")
			}
			if st.SelectionID == 1 && st.ID == "22" {
				if got := ctrl.ObjectMix(); got != (spatial.ObjectMix{}) {
					t.Fatalf("ObjectMix leaked across track change: %+v", got)
				}
				if b := ctrl.Binaural(); b.Head != "D1" || b.Room != spatial.RoomFar || !b.Dynamics {
					t.Fatalf("BinauralOptions not hot-swapped: %+v", b)
				}
				return
			}
		case <-timeout:
			t.Fatal("timed out waiting for track switch and spatial pref update")
		}
	}
}

func TestManualSelectionAcknowledgedBeforeResolution(t *testing.T) {
	t.Parallel()
	start := Start{IDs: []string{"11", "22", "11"}}
	s := fixtureSession("", start.IDs...)
	s.resolve = func(ctx context.Context, _ playback.Request, _ bool) (*playback.Stream, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	r := runQueue(t, s, start)
	timeout := time.After(3 * time.Second)
	for _, tc := range []struct {
		cmd   Command
		index int
	}{
		{Command{Action: "playAt", Value: 2, SelectionID: 1}, 2},
		{Command{Action: "previous", SelectionID: 2}, 1},
		{Command{Action: "next", SelectionID: 3}, 2},
	} {
		r.commands <- tc.cmd
		for {
			select {
			case st, ok := <-r.status:
				if !ok || st.Failure != "" {
					t.Fatalf("unexpected exit or failure: %+v", st)
				}
				if st.SelectionID != tc.cmd.SelectionID {
					continue
				}
				if !st.Loading || st.Index != tc.index || st.ID != start.IDs[tc.index] {
					t.Fatalf("%s acknowledged the wrong selection: %+v", tc.cmd.Action, st)
				}
			case <-timeout:
				t.Fatalf("%s blocked on resolution", tc.cmd.Action)
			}
			break
		}
	}
}

func TestExecuteRestoresSavedOrderAndInitialPosition(t *testing.T) {
	t.Parallel()
	start := Start{
		IDs:      []string{"11", "22", "33"},
		Index:    1,              // occurrence 1 ("22")
		Order:    []int{2, 1, 0}, // display order: "33", "22", "11"
		Shuffle:  true,
		Repeat:   2,
		Position: 45 * time.Second,
	}
	resolved := make(chan string, 4)
	s := fixtureSession("", start.IDs...)
	s.resolve = func(ctx context.Context, req playback.Request, _ bool) (*playback.Stream, error) {
		resolved <- req.ID
		<-ctx.Done()
		return nil, ctx.Err()
	}
	r := runQueue(t, s, start)
	timeout := time.After(3 * time.Second)
	select {
	case id := <-resolved:
		if id != "22" {
			t.Fatalf("first resolved song = %q, want 22", id)
		}
	case <-timeout:
		t.Fatal("did not start resolving restored song")
	}
	select {
	case st, ok := <-r.status:
		if !ok || st.Failure != "" {
			t.Fatalf("unexpected exit or failure: %+v", st)
		}
		if st.ID != "22" || st.Index != 1 || !st.Shuffle || st.Repeat != 2 || st.Position != 45*time.Second {
			t.Fatalf("restored status = %+v", st)
		}
		if st.Order != nil && !slices.Equal(st.Order, start.Order) {
			t.Fatalf("restored order = %v, want %v", st.Order, start.Order)
		}
	case <-timeout:
		t.Fatal("missing restored loading status")
	}
	// Advancing follows the restored shuffled order ("11" at display index 2) and starts at 0.
	r.commands <- Command{Action: "next", SelectionID: 1}
	select {
	case id := <-resolved:
		if id != "11" {
			t.Fatalf("next resolved song = %q, want 11", id)
		}
	case <-timeout:
		t.Fatal("did not resolve next song in restored order")
	}
	for {
		select {
		case st, ok := <-r.status:
			if !ok || st.Failure != "" {
				t.Fatalf("unexpected exit or failure after next: %+v", st)
			}
			if st.SelectionID != 1 {
				continue
			}
			if st.ID != "11" || st.Index != 2 || st.Position != 0 {
				t.Fatalf("next status = %+v, want song 11 at index 2 position 0", st)
			}
		case <-timeout:
			t.Fatal("missing next status")
		}
		break
	}
}

func TestPlaybackFailureDetailClassifiesDecoderErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want string
	}{
		{fmt.Errorf("OAMD: %w: truncated field at bit 585", spatial.ErrInvalid), "spatial_invalid"},
		{spatial.ErrNoJOC, "spatial_no_joc"},
		{fmt.Errorf("ISF: %w", spatial.ErrUnsupported), "spatial_unsupported"},
		{eac3.ErrBadConfig, "eac3_config"},
		{ammp4.ErrPlausibilityFailed, "plausibility"},
		{io.ErrUnexpectedEOF, "eof"},
		{errors.New("unclassified /private/path"), ""},
	}
	for _, tc := range cases {
		if got := playbackFailureDetail(tc.err); got != tc.want {
			t.Errorf("playbackFailureDetail(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// TestExecuteStopsTickerWhenNotPlayingOrLoading verifies that execute stops its
// 250ms polling ticker whenever !Playing && !Loading && !Starved (e.g. paused,
// ended, or failed), emitting 0 Hz instead of 4 Hz while still reacting
// immediately to commands on the channel.
func TestExecuteStopsTickerWhenNotPlayingOrLoading(t *testing.T) {
	t.Parallel()
	start := Start{IDs: []string{"11", "22"}}
	r := runQueue(t, fixtureSession("", start.IDs...), start)

	// Wait until the session settles into its non-playing, non-loading state.
	timeout := time.After(3 * time.Second)
	for {
		select {
		case st, ok := <-r.status:
			if !ok {
				t.Fatal("queue closed unexpectedly")
			}
			if !st.Playing && !st.Loading && !st.Starved && st.Failure != "" {
				goto settled
			}
		case <-timeout:
			t.Fatal("timed out waiting for non-playing settled state")
		}
	}
settled:
	// Drain any queued immediate transitions, then verify zero 250ms ticks
	// fire over 650ms (would have fired 2-3 times with an always-on ticker).
	drain := time.NewTimer(50 * time.Millisecond)
	defer drain.Stop()
drainLoop:
	for {
		select {
		case <-r.status:
		case <-drain.C:
			break drainLoop
		}
	}
	select {
	case st := <-r.status:
		t.Fatalf("unexpected status tick while idle/non-playing: %+v", st)
	case <-time.After(650 * time.Millisecond):
	}

	// Commands (e.g. volume change) must still wake the loop immediately.
	r.volume <- 0.42
	select {
	case st, ok := <-r.status:
		if !ok || st.Volume != 0.42 {
			t.Fatalf("command wake status = ok:%v vol:%v, want 0.42", ok, st.Volume)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("volume command did not wake idle session loop")
	}
}

// TestExecutePauseResamplesPostFadePositionThenStopsAtZeroHz verifies that
// transitioning from Playing -> paused schedules one delayed resample to catch
// the engine's async fade-out position, settles to 0 Hz afterwards, and resumes
// periodic ticks when playback restarts.
func TestExecutePauseResamplesPostFadePositionThenStopsAtZeroHz(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to generate local audio fixture")
	}
	alac := filepath.Join(t.TempDir(), "tone.m4a")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "15", "-c:a", "alac", alac).CombinedOutput(); err != nil {
		t.Fatalf("generate audio fixture: %v: %s", err, out)
	}

	r := runQueue(t, fixtureSession("fixture", "123"), Start{
		IDs:   []string{"123"},
		Files: map[string][]string{"123": {alac}},
		Cache: t.TempDir(),
	})

	timeout := time.After(10 * time.Second)
	waitStatus := func(match func(Status) bool) Status {
		t.Helper()
		for {
			select {
			case st, ok := <-r.status:
				if !ok {
					t.Fatal("queue closed unexpectedly")
				}
				if st.Activity != nil {
					continue
				}
				if st.Failure != "" {
					t.Fatalf("playback failed: %+v", st)
				}
				if match(st) {
					return st
				}
			case <-timeout:
				t.Fatal("timed out waiting for playback status")
			}
		}
	}

	assertQuiet := func(label string) {
		t.Helper()
		quietTimer := time.NewTimer(650 * time.Millisecond)
		defer quietTimer.Stop()
		for {
			select {
			case st, ok := <-r.status:
				if !ok {
					t.Fatalf("%s: queue closed during quiet window", label)
				}
				if st.Activity != nil {
					continue
				}
				t.Fatalf("%s: unexpected status tick after pause fade settled: %+v", label, st)
			case <-quietTimer.C:
				return
			}
		}
	}

	probeLivePos := func(vol float64) time.Duration {
		t.Helper()
		r.volume <- vol
		return waitStatus(func(st Status) bool { return st.Volume == vol }).Position
	}

	collectSettled := func(initial Status) (Status, int) {
		t.Helper()
		settled := initial
		count := 0
		win := time.NewTimer(500 * time.Millisecond)
		defer win.Stop()
		for {
			select {
			case st, ok := <-r.status:
				if !ok {
					t.Fatal("queue closed before post-fade settle")
				}
				if st.Activity != nil {
					continue
				}
				if st.Playing {
					t.Fatalf("unexpected playing status while paused: %+v", st)
				}
				settled = st
				count++
			case <-win.C:
				return settled, count
			}
		}
	}

	// 1. Plain pause: delayed resample must match the engine's exact settled
	// post-fade position, then remain at 0 Hz.
	waitStatus(func(st Status) bool { return st.Playing && st.Position > 0 })
	r.commands <- Command{Action: "pause"}
	paused := waitStatus(func(st Status) bool { return !st.Playing && !st.Loading })
	settled, count := collectSettled(paused)
	if count == 0 {
		t.Fatal("plain pause: missing delayed post-fade position resample")
	}
	if live := probeLivePos(0.61); settled.Position != live {
		t.Fatalf("plain pause: settled position %v != live engine position %v (initial %v)", settled.Position, live, paused.Position)
	}
	assertQuiet("plain pause")

	// 2. Boundary next on last track during pause fade-out (~60ms after pause)
	// stays paused on the same track and must NOT cancel the post-fade resample.
	r.commands <- Command{Action: "resume"}
	waitStatus(func(st Status) bool { return st.Playing && st.Position > settled.Position })
	r.commands <- Command{Action: "pause"}
	pausedNext := waitStatus(func(st Status) bool { return !st.Playing && !st.Loading })
	midFade := time.NewTimer(60 * time.Millisecond)
	<-midFade.C
	r.commands <- Command{Action: "next", SelectionID: 1}
	settledNext, _ := collectSettled(pausedNext)
	if live := probeLivePos(0.62); settledNext.Position != live {
		t.Fatalf("boundary next during fade: settled position %v != live engine position %v (initial %v)", settledNext.Position, live, pausedNext.Position)
	}
	assertQuiet("boundary next during fade")

	// 3. Paused seek + first-track previous during pause fade-out must likewise
	// finish at the exact settled engine position and return to 0 Hz.
	r.commands <- Command{Action: "resume"}
	waitStatus(func(st Status) bool { return st.Playing && st.Position > settledNext.Position })
	r.commands <- Command{Action: "pause"}
	pausedSeek := waitStatus(func(st Status) bool { return !st.Playing && !st.Loading })
	midFade.Reset(60 * time.Millisecond)
	<-midFade.C
	r.commands <- Command{Action: "seek", Value: 5}
	settledSeek, _ := collectSettled(pausedSeek)
	if live := probeLivePos(0.63); settledSeek.Position != live {
		t.Fatalf("paused seek during fade: settled position %v != live engine position %v", settledSeek.Position, live)
	}
	assertQuiet("paused seek during fade")

	// 4. First-track previous during fade-out (seeks to 0 while paused).
	r.commands <- Command{Action: "resume"}
	waitStatus(func(st Status) bool { return st.Playing && st.Position >= 5*time.Second })
	r.commands <- Command{Action: "pause"}
	pausedPrev := waitStatus(func(st Status) bool { return !st.Playing && !st.Loading })
	midFade.Reset(60 * time.Millisecond)
	<-midFade.C
	r.commands <- Command{Action: "previous", SelectionID: 2}
	settledPrev, _ := collectSettled(pausedPrev)
	if live := probeLivePos(0.64); settledPrev.Position != live {
		t.Fatalf("boundary previous during fade: settled position %v != live engine position %v", settledPrev.Position, live)
	}
	assertQuiet("boundary previous during fade")

	// Resuming restarts the 250ms ticker and advances position again.
	r.commands <- Command{Action: "resume"}
	waitStatus(func(st Status) bool { return st.Playing && st.Position > settledPrev.Position })
}
