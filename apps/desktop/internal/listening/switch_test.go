package listening

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playerstate"
)

func TestSwitchStreamPreservesTransport(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to generate local renditions")
	}
	dir := t.TempDir()
	alac, flac := filepath.Join(dir, "song.m4a"), filepath.Join(dir, "copy.flac")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "30", "-c:a", "alac", alac,
		"-t", "30", "-c:a", "flac", flac).CombinedOutput(); err != nil {
		t.Fatalf("generate renditions: %v: %s", err, out)
	}
	fi, err := os.Stat(flac)
	if err != nil {
		t.Fatal(err)
	}
	// Hold back the incoming stream while the old decoder must still play.
	allow := make(chan struct{})
	session := fixtureSession("fixture", "123")
	session.resolve = func(ctx context.Context, req playback.Request, _ bool) (*playback.Stream, error) {
		if req.ID != "123" || (!req.Ahead && req.Policy.Mode != playback.Strict) {
			t.Errorf("unexpected switch request: %+v", req)
		}
		switch req.Quality {
		case playerstate.SlotHigh:
			<-ctx.Done()
			return nil, ctx.Err()
		case playerstate.SlotEfficient:
			return nil, playback.ErrQualityUnavailable
		case playerstate.SlotLossless:
		default:
			t.Errorf("unexpected switch quality: %q", req.Quality)
			return nil, playback.ErrQualityUnavailable
		}
		select {
		case <-allow:
			open := func(context.Context, http.Header) (*http.Response, error) {
				f, err := os.Open(flac)
				if err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Body: f, ContentLength: fi.Size()}, nil
			}
			return &playback.Stream{Open: open, Type: "flac", Codec: "flac", Quality: req.Quality, Size: fi.Size()}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	r := runQueue(t, session, Start{
		IDs: []string{"123"}, Files: map[string][]string{"123": {alac}}, Cache: t.TempDir(),
		AudioPreferences: playerstate.AudioPreferences{ListeningHistory: true},
	})
	timeout := time.After(10 * time.Second)
	var events []playerstate.Activity
	wait := func(match func(Status) bool) Status {
		t.Helper()
		for {
			var st Status
			select {
			case got, ok := <-r.status:
				if !ok {
					t.Fatal("queue closed while awaiting switch")
				}
				st = got
			case <-timeout:
				t.Fatal("timed out waiting for playback")
			}
			if st.Activity != nil {
				events = append(events, *st.Activity)
				continue
			}
			if st.Failure != "" {
				t.Fatalf("playback failed: %+v", st)
			}
			if st.SwitchFailure != "" && !match(st) {
				t.Fatalf("unexpected switch failure: %+v", st)
			}
			if match(st) {
				return st
			}
		}
	}
	var switchID uint64
	selectStream := func(slot string) {
		switchID++
		r.commands <- Command{Action: "switchStream", StreamSwitch: &playerstate.StreamSwitch{Slot: slot}, SwitchID: switchID}
	}
	wait(func(st Status) bool { return st.Playing })
	r.commands <- Command{Action: "seek", Value: 12}
	wait(func(st Status) bool { return st.Position >= 12*time.Second })
	selectStream(playerstate.SlotLossless)
	before := wait(func(st Status) bool { return st.Switching })
	if before.Loading || !before.Playing || before.Codec != "alac" {
		t.Fatalf("old stream stopped before replacement resolved: %+v", before)
	}
	wait(func(st Status) bool { return st.Position > before.Position })
	close(allow)
	switched := wait(func(st Status) bool {
		return st.SwitchID == switchID && !st.Switching && st.Codec == "flac" && !st.Loading
	})
	if !switched.Playing || switched.Position < 11*time.Second {
		t.Fatalf("playing switch restarted: %+v", switched)
	}

	r.commands <- Command{Action: "repeat", Value: 1}
	wait(func(st Status) bool { return st.Repeat == 1 })
	r.commands <- Command{Action: "seek", Value: 29}
	wait(func(st Status) bool { return st.Position >= 29*time.Second })
	replayed := wait(func(st Status) bool {
		return st.ID == "123" && !st.Loading && !st.Switching && st.Codec == "flac" && st.Position < time.Second
	})
	if !replayed.Playing {
		t.Fatalf("repeat-one dropped the explicit rendition: %+v", replayed)
	}
	r.commands <- Command{Action: "seek", Value: 12}
	wait(func(st Status) bool { return st.Position >= 12*time.Second })

	r.commands <- Command{Action: "pause"}
	paused := wait(func(st Status) bool { return !st.Playing && !st.Loading })
	selectStream(playerstate.SlotHigh)
	loading := wait(func(st Status) bool { return st.Switching })
	if loading.Playing || loading.Loading || loading.Position < 11*time.Second || loading.Duration != paused.Duration {
		t.Fatalf("lost progress during switch: %+v", loading)
	}
	r.commands <- Command{Action: "seek", Value: 18}
	selectStream(playerstate.SlotLocal)
	switched = wait(func(st Status) bool {
		return st.SwitchID == switchID && !st.Switching && st.Codec == "alac" && !st.Loading
	})
	if switched.Playing || switched.Position < 17*time.Second || switched.Position > 19*time.Second {
		t.Fatalf("superseding switch lost paused seek: %+v", switched)
	}

	selectStream(playerstate.SlotHigh)
	wait(func(st Status) bool { return st.Switching })
	r.commands <- Command{Action: "playAt", Value: 0}
	restarted := wait(func(st Status) bool { return !st.Loading && !st.Switching })
	if !restarted.Playing || restarted.Position >= time.Second {
		t.Fatalf("explicit replay inherited pending switch: %+v", restarted)
	}
	selectStream(playerstate.SlotEfficient)
	failed := wait(func(st Status) bool { return st.SwitchFailure != "" })
	if failed.SwitchFailure != "quality" || !failed.Playing || failed.Codec != "alac" {
		t.Fatalf("failed switch interrupted playback: %+v", failed)
	}

	// A normal cancellation must drain the SDK's final stop before execute
	// returns. The host can then release this queue's reporting session.
	for _, st := range r.stop(t) {
		if st.Activity != nil {
			events = append(events, *st.Activity)
		}
	}
	if len(events) < 2 || events[len(events)-2].Kind != "start" ||
		events[len(events)-1].Kind != "end" || events[len(events)-1].Reason != activity.EndExited {
		t.Fatalf("queue closed before reporting the final stop: %+v", events)
	}
}
