package ui

import (
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player/spatial"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/playerstate"
)

func TestPlaybackStateDeduplicatesIdenticalStatus(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	p := NewPlayback()
	base := listening.Status{
		ID:       "101",
		Index:    0,
		Playing:  false,
		Position: 12 * time.Second,
		Duration: 3 * time.Minute,
		Volume:   0.65,
		Buffered: 0.4,
	}
	p.Begin([]listening.Track{{ID: "101", Title: "Song", Duration: 3 * time.Minute}}, listening.Start{Volume: 0.65})
	p.Update(base)

	var runs int
	tt := ui.NewTester(func() {
		ui.Effect(func() {
			_ = p.State.Get()
			runs++
		})
	}, 100, 40)
	defer tt.Close()
	tt.Frame()
	if runs != 1 {
		t.Fatalf("initial effect runs = %d, want 1", runs)
	}

	// Pushing an identical Status must not wake State.Get() subscribers.
	p.Update(base)
	tt.Frame()
	if runs != 1 {
		t.Fatalf("identical Status woke State.Get() subscriber: runs=%d, want 1", runs)
	}

	// Position change must wake State.Get().
	moved := base
	moved.Position = 13 * time.Second
	p.Update(moved)
	tt.Frame()
	if runs != 2 {
		t.Fatalf("Position change did not wake State.Get(): runs=%d, want 2", runs)
	}

	// Buffered change must wake State.Get().
	buf := moved
	buf.Buffered = 0.75
	p.Update(buf)
	tt.Frame()
	if runs != 3 {
		t.Fatalf("Buffered change did not wake State.Get(): runs=%d, want 3", runs)
	}

	// Repeating the latest Status again must remain quiet.
	p.Update(buf)
	tt.Frame()
	if runs != 3 {
		t.Fatalf("repeated latest Status woke State.Get(): runs=%d, want 3", runs)
	}
}

func TestPlayerSpatialPassive30FPSAndInteractive60FPS(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, act := newTestApp(prefs)
	a.Act = applyingActions{fakeActions: act, app: a}
	a.NoMotion = false
	p := NewPlayback()
	a.Player = p
	p.Available.Set(true)

	curMix := spatial.ObjectMix{}
	curTuning := spatial.Tuning{HeightScale: 1}
	curOrient := spatial.Orientation{}
	curBinaural := spatial.BinauralOptions{Head: "D2", Room: spatial.RoomDry, Dynamics: true}
	ctrl := &playerstate.SpatialControl{
		Scene: func() (spatial.SceneSnapshot, bool) {
			return sampleSpatialSnapshot(curMix, curTuning, curOrient, curBinaural), true
		},
		SetInteractive:     func(bool) {},
		SetOrientation:     func(o spatial.Orientation) error { curOrient = o; return nil },
		HeadOrientation:    func() spatial.Orientation { return curOrient },
		SetObjectMix:       func(m spatial.ObjectMix) { curMix = m },
		ObjectMix:          func() spatial.ObjectMix { return curMix },
		SetTuning:          func(tu spatial.Tuning) error { curTuning = tu; return nil },
		Tuning:             func() spatial.Tuning { return curTuning },
		SetBinaural:        func(b spatial.BinauralOptions) error { curBinaural = b; return nil },
		Binaural:           func() spatial.BinauralOptions { return curBinaural },
		HeadTrackSupported: func() bool { return false },
		HeadTrackActive:    func() bool { return false },
	}
	p.Begin([]listening.Track{{ID: "atmos-pace", Title: "Orbit", Artist: "SyngUp", Duration: 3 * time.Minute}}, listening.Start{})
	p.Update(listening.Status{
		ID:       "atmos-pace",
		Playing:  true,
		Codec:    "ec3",
		Position: 2 * time.Second,
		Duration: 3 * time.Minute,
		Signal:   playerstate.Signal{SampleRate: 48000, Bitrate: 768000, Quality: playerstate.SlotAtmosEC3, SpatialLayout: "binaural"},
		Spatial:  ctrl,
	})
	p.expanded.Set(true)
	p.selectPane(spatialPane)

	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	// Settle deck reveal / pane opacity animations so only spatial-canvas paces frames.
	for range 8 {
		tt.Advance(200 * time.Millisecond)
	}
	tt.Frame()

	// Passive desktop Spatial playback must pace at 30 fps (~30 frames/s), not uncapped AnimationFrame.
	if tt.FrameRequested() {
		t.Fatal("passive desktop spatial stage requested uncapped AnimationFrame")
	}
	if _, ok := tt.NextTimer(); !ok {
		t.Fatal("passive desktop spatial stage did not schedule pacing timer")
	}
	beforePassive := tt.Stats().Frames
	tt.Advance(time.Second)
	if frames := tt.Stats().Frames - beforePassive; frames < 24 || frames > 36 {
		t.Fatalf("passive spatial drew %d frames in 1s, want 24..36 (30 fps)", frames)
	}

	// Holding a pointer drag on the 3D dome boosts pacing to 60 fps (~60 frames/s).
	tt.Press(ui.Point{X: 640, Y: 380}, 0)
	tt.Frame()
	beforeDrag := tt.Stats().Frames
	tt.Advance(time.Second)
	if frames := tt.Stats().Frames - beforeDrag; frames < 50 {
		t.Fatalf("interactive drag spatial drew %d frames in 1s, want >= 50 (60 fps)", frames)
	}
	tt.Release(ui.Point{X: 640, Y: 380})
	tt.Frame()
	beforeSettled := tt.Stats().Frames
	tt.Advance(time.Second)
	if frames := tt.Stats().Frames - beforeSettled; frames < 24 || frames > 36 {
		t.Fatalf("post-drag spatial drew %d frames in 1s, want 24..36 (30 fps)", frames)
	}
}
