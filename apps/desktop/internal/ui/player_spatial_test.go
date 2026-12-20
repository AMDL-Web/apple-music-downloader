package ui

import (
	"context"
	"fmt"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player/spatial"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/locales"
)

func sampleSpatialSnapshot(mix spatial.ObjectMix, tuning spatial.Tuning, orient spatial.Orientation, opts spatial.BinauralOptions) spatial.SceneSnapshot {
	snap := spatial.SceneSnapshot{
		Frame:       48000,
		SampleRate:  48000,
		Sequence:    1,
		Layout:      spatial.Binaural,
		Objects:     8,
		Beds:        4,
		Dynamic:     4,
		LFE:         3,
		LFERMS:      0.38,
		LFEPeak:     0.62,
		SpeakerRMS:  [12]float32{0.34, 0.32, 0.42, 0.38, 0.21, 0.19, 0.26, 0.24, 0.29, 0.27, 0.16, 0.15},
		Orientation: orient,
		Tuning:      tuning,
		Mix:         mix,
		Head:        opts.Head,
		Room:        opts.Room,
		Dynamics:    opts.Dynamics,
	}
	objs := []spatial.SceneObject{
		{Index: 0, Bed: "L", Active: true, X: -1, Y: 1, Z: 0, Gain: 1, RMS: 0.28, Peak: 0.48},
		{Index: 1, Bed: "R", Active: true, X: 1, Y: 1, Z: 0, Gain: 1, RMS: 0.25, Peak: 0.44},
		{Index: 2, Bed: "C", Active: true, X: 0, Y: 1, Z: 0, Gain: 1, RMS: 0.34, Peak: 0.55},
		{Index: 3, Bed: "LFE", IsLFE: true, Active: true, Gain: 1, RMS: 0.38, Peak: 0.62},
		{Index: 4, Active: true, X: -0.75, Y: 0.4, Z: 0.65, Gain: 1, RMS: 0.42, Peak: 0.72},
		{Index: 5, Active: true, X: 0.72, Y: -0.25, Z: 0.80, Gain: 1, RMS: 0.31, Peak: 0.58},
		{Index: 6, Active: true, X: 0.15, Y: -0.85, Z: 0.35, Gain: 1, RMS: 0.22, Peak: 0.41},
		{Index: 7, Active: true, X: -0.40, Y: -0.55, Z: 0.92, Gain: 1, RMS: 0.36, Peak: 0.60},
	}
	for i, o := range objs {
		o.Soloed = mix.Soloed(i)
		o.Muted = mix.Muted(i)
		o.Audible = mix.Audible(i)
		snap.Object[i] = o
	}
	return snap
}

func TestPlayerSpatialStageInteractiveControlsAndLifecycle(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, act := newTestApp(prefs)
	a.Act = applyingActions{fakeActions: act, app: a}
	p := NewPlayback()
	a.Player = p
	p.Available.Set(true)

	var (
		interactiveCalls []bool
		curMix           spatial.ObjectMix
		curTuning        = spatial.Tuning{HeightScale: 1}
		curOrient        spatial.Orientation
		curBinaural      = spatial.BinauralOptions{Head: "D2", Room: spatial.RoomDry, Dynamics: false}
		headTrackOn      bool
		recentered       int
	)
	ctrl := &playerstate.SpatialControl{
		Scene: func() (spatial.SceneSnapshot, bool) {
			return sampleSpatialSnapshot(curMix, curTuning, curOrient, curBinaural), true
		},
		SetInteractive: func(on bool) { interactiveCalls = append(interactiveCalls, on) },
		SetOrientation: func(o spatial.Orientation) error {
			curOrient = o
			headTrackOn = false
			return nil
		},
		HeadOrientation: func() spatial.Orientation { return curOrient },
		SetObjectMix:    func(m spatial.ObjectMix) { curMix = m },
		ObjectMix:       func() spatial.ObjectMix { return curMix },
		SetTuning: func(tu spatial.Tuning) error {
			curTuning = tu
			return nil
		},
		Tuning: func() spatial.Tuning { return curTuning },
		SetBinaural: func(b spatial.BinauralOptions) error {
			curBinaural = b
			return nil
		},
		Binaural:           func() spatial.BinauralOptions { return curBinaural },
		HeadTrackSupported: func() bool { return true },
		HeadTrackActive:    func() bool { return headTrackOn },
		SetHeadTracking: func(on bool) error {
			headTrackOn = on
			return nil
		},
		RecenterHead: func() {
			recentered++
			curOrient = spatial.Orientation{}
		},
	}

	p.Begin([]listening.Track{{ID: "atmos-1", Title: "Orbit", Artist: "SyngUp"}}, listening.Start{})
	p.Update(listening.Status{
		ID:       "atmos-1",
		Playing:  true,
		Codec:    "ec3",
		Position: 2 * time.Second,
		Duration: 16 * time.Second,
		Signal:   playerstate.Signal{SampleRate: 48000, Bitrate: 768000, Quality: playerstate.SlotAtmosEC3, SpatialLayout: "binaural"},
		Spatial:  ctrl,
	})
	p.expanded.Set(true)

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Advance(500 * time.Millisecond)
	// Wake edge controls like a user moving the cursor inside Now Playing.
	tt.MoveTo(ui.Point{X: 640, Y: 400})
	tt.Advance(250 * time.Millisecond)

	// Open the interactive 3D Spatial Stage from the Now Playing deck.
	if err := tt.Click(locales.PlayerSpatial()); err != nil {
		t.Fatalf("open spatial stage: %v", err)
	}
	tt.Advance(450 * time.Millisecond)

	if len(interactiveCalls) == 0 || !interactiveCalls[len(interactiveCalls)-1] {
		t.Fatalf("expected SetInteractive(true) when entering Spatial Stage, calls=%v", interactiveCalls)
	}

	// Solo via slim spectrum ribbon click, then Restore all.
	if err := tt.Click(fmt.Sprintf("%s 5", locales.PlayerSpatialSolo())); err != nil {
		t.Fatalf("click solo 5: %v", err)
	}
	tt.Frame()
	if !curMix.Soloed(4) {
		t.Fatalf("expected object 4 soloed, mix=%+v", curMix)
	}
	if err := tt.Click(locales.PlayerSpatialRestoreAll()); err != nil {
		t.Fatalf("click restore all: %v", err)
	}
	tt.Frame()
	if curMix != (spatial.ObjectMix{}) {
		t.Fatalf("expected Restore all to clear mix, got %+v", curMix)
	}

	// Live hot-swap Room (Mid), Dynamics, and Head Tracking.
	if err := tt.Click(locales.PlayerSpatialRoomMid()); err != nil {
		t.Fatalf("click room mid: %v", err)
	}
	tt.Frame()
	if curBinaural.Room != spatial.RoomMid || a.Settings.Spatial.Room != "mid" {
		t.Fatalf("room hot-swap failed: engine=%q settings=%q", curBinaural.Room, a.Settings.Spatial.Room)
	}
	if err := tt.Click(locales.PlayerSpatialDynamics()); err != nil {
		t.Fatalf("click dynamics: %v", err)
	}
	tt.Frame()
	if !curBinaural.Dynamics || !a.Settings.Spatial.Dynamics {
		t.Fatalf("dynamics hot-swap failed: engine=%v settings=%v", curBinaural.Dynamics, a.Settings.Spatial.Dynamics)
	}
	if err := tt.Click(locales.PlayerSpatialHeadTrack()); err != nil {
		t.Fatalf("click head tracking: %v", err)
	}
	tt.Frame()
	if !headTrackOn {
		t.Fatal("expected head tracking to activate")
	}

	// Open Spatial Controls frosted popover, drag Focus slider, and Reset.
	if err := tt.Click(locales.PlayerSpatialControls()); err != nil {
		t.Fatalf("open spatial controls popover: %v", err)
	}
	tt.Advance(250 * time.Millisecond)
	focusLabel, ok := tt.Find(locales.PlayerSpatialFocus())
	if !ok {
		t.Fatal("missing Focus slider inside spatial controls popover")
	}
	// Click ~78% along the slider track right next to the 44px label (8px gap + ~262px track).
	tt.ClickAt(ui.Point{X: focusLabel.X + focusLabel.W + 8 + 205, Y: focusLabel.Center().Y})
	tt.Frame()
	if curTuning.Focus < 0.65 {
		t.Fatalf("expected Focus slider click to update tuning.Focus >= 0.65, got %v (rect=%+v)", curTuning.Focus, focusLabel)
	}
	if err := tt.Click(locales.PlayerSpatialReset()); err != nil {
		t.Fatalf("click reset: %v", err)
	}
	tt.Frame()
	if recentered == 0 {
		t.Fatal("expected Reset while head-tracking to call RecenterHead")
	}

	// Close popover by switching to First Person view.
	if err := tt.Click(locales.PlayerSpatialFirstPerson()); err != nil {
		t.Fatalf("click first person: %v", err)
	}
	tt.Frame()

	// Return to Lyrics pane: interactive telemetry must turn back off.
	if err := tt.Click(locales.PlayerLyrics()); err != nil {
		t.Fatalf("return to lyrics: %v", err)
	}
	tt.Advance(450 * time.Millisecond)
	if interactiveCalls[len(interactiveCalls)-1] {
		t.Fatalf("expected SetInteractive(false) after leaving Spatial Stage, calls=%v", interactiveCalls)
	}
}

func TestSpatialSpeakerLayoutsAndAiming(t *testing.T) {
	t.Parallel()
	cases := []struct {
		layout spatial.Layout
		want   int
	}{
		{spatial.Binaural, 12},
		{spatial.Surround714, 12},
		{spatial.Surround51, 6},
		{spatial.Surround71, 8},
		{spatial.Surround512, 8},
	}
	for _, tc := range cases {
		speakers := spatialSpeakersForLayout(tc.layout)
		if got := len(speakers); got != tc.want {
			t.Errorf("spatialSpeakersForLayout(%q) = %d, want %d", tc.layout, got, tc.want)
		}
		for _, sp := range speakers {
			_, fwd, _ := speakerBasis(sp)
			toOrigin := vec3{-sp.pos.x, -sp.pos.y, 0}.norm()
			if sp.kind == speakerCeiling {
				toOrigin = vec3{-sp.pos.x, -sp.pos.y, -sp.pos.z}.norm()
			}
			if dot := fwd.dot(toOrigin); dot < 0.999 {
				t.Errorf("%q speaker %s aim dot origin = %.4f, want >= 0.999", tc.layout, sp.label, dot)
			}
		}
	}
	// Verify 7.1.4 / binaural virtual speaker azimuth & elevation match SADIE II HRIR directions.
	wantAngles := map[string][2]float64{
		"L": {-30, 0}, "R": {30, 0}, "C": {0, 0},
		"Ls": {-90, 0}, "Rs": {90, 0}, "Lb": {-135, 0}, "Rb": {135, 0},
		"Tfl": {-45, 45}, "Tfr": {45, 45}, "Tbl": {-135, 45}, "Tbr": {135, 45},
	}
	for _, sp := range spatialSpeakersForLayout(spatial.Binaural) {
		want, ok := wantAngles[sp.label]
		if !ok {
			continue // LFE is omnidirectional on floor
		}
		az := math.Atan2(float64(sp.pos.x), float64(sp.pos.y)) * 180 / math.Pi
		horiz := math.Hypot(float64(sp.pos.x), float64(sp.pos.y))
		el := math.Atan2(float64(sp.pos.z), horiz) * 180 / math.Pi
		if math.Abs(az-want[0]) > 0.1 || math.Abs(el-want[1]) > 0.1 {
			t.Errorf("binaural speaker %s = (az=%.1f°, el=%.1f°), want (%.1f°, %.1f°)", sp.label, az, el, want[0], want[1])
		}
	}
}

func TestSpatialFirstPersonEdgeMarkerDirections(t *testing.T) {
	t.Parallel()
	r := ui.Rect{X: 20, Y: 10, W: 1200, H: 760}
	cam := buildSpatialCamera(r, true, 0, 0, 0, 1, vec3{}, spatial.Orientation{})

	if _, _, _, ok := spatialFirstPersonEdgeMarker(r, cam, vec3{0, 1, 0}); ok {
		t.Fatal("front-center object should stay in the first-person playfield")
	}

	right, dx, dy, ok := spatialFirstPersonEdgeMarker(r, cam, vec3{6, 1, 0})
	if !ok {
		t.Fatal("right-side object should receive an edge marker")
	}
	if right.X < r.X+r.W-spatialFPEdgeInset-0.1 || math.Abs(float64(dy)) > 0.01 || dx <= 0 {
		t.Fatalf("right marker = point=%+v dir=(%.3f, %.3f), want right edge", right, dx, dy)
	}

	back, dx, dy, ok := spatialFirstPersonEdgeMarker(r, cam, vec3{0, -1, 0})
	if !ok {
		t.Fatal("rear object should receive an edge marker")
	}
	if back.Y < r.Y+r.H-spatialFPBottomClear-0.1 || math.Abs(float64(dx)) > 0.01 || dy <= 0 {
		t.Fatalf("back marker = point=%+v dir=(%.3f, %.3f), want bottom edge", back, dx, dy)
	}

	above, dx, dy, ok := spatialFirstPersonEdgeMarker(r, cam, vec3{0, 1, 6})
	if !ok {
		t.Fatal("overhead object should receive an edge marker")
	}
	if above.Y > r.Y+spatialFPTopClear+0.1 || math.Abs(float64(dx)) > 0.01 || dy >= 0 {
		t.Fatalf("overhead marker = point=%+v dir=(%.3f, %.3f), want top edge", above, dx, dy)
	}
}

func TestSpatialDynamicObjectSilentOnsetAndPauseTrails(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	st := newSpatialStageState()
	now := time.Unix(1000, 0)

	// Priming/silent frame: dynamic object 1 carries raw OAMD (0,0,0) -> (-1,+1,0)
	// with zero RMS. It must NOT initialize at the front-left corner.
	silentSnap := spatial.SceneSnapshot{
		Frame:      0,
		SampleRate: 48000,
		Layout:     spatial.Binaural,
		Objects:    2,
		LFE:        0,
	}
	silentSnap.Object[0] = spatial.SceneObject{Index: 0, Bed: "LFE", IsLFE: true, Active: true, Gain: 1, Audible: true}
	silentSnap.Object[1] = spatial.SceneObject{Index: 1, Active: true, X: -1, Y: 1, Z: 0, Gain: 1, RMS: 0, Audible: true}

	st.step(now, silentSnap, true, true, false, func(spatial.Orientation) {}, func() {})
	if st.orbs[1].initialized {
		t.Fatalf("silent dynamic object initialized prematurely at %+v", st.orbs[1].pos)
	}

	// First audible frame places object 1 on the right ceiling (+0.8, -0.4, +0.9).
	// It must snap cleanly into place with zero cross-room trail from front-left.
	activeSnap := silentSnap
	activeSnap.Frame = 1536
	activeSnap.Object[1] = spatial.SceneObject{Index: 1, Active: true, X: 0.8, Y: -0.4, Z: 0.9, Gain: 1, RMS: 0.35, Audible: true}
	now = now.Add(16 * time.Millisecond)
	st.step(now, activeSnap, true, true, false, func(spatial.Orientation) {}, func() {})
	if !st.orbs[1].initialized {
		t.Fatal("audible dynamic object failed to initialize")
	}
	wantPos := vec3{0.8 * spatialMixRadius, -0.4 * spatialMixRadius, 0.9 * spatialMixRadius}
	if dist := st.orbs[1].pos.sub(wantPos).len(); dist > 1e-4 {
		t.Fatalf("onset pos = %+v, want exact snap to %+v (dist=%.4f)", st.orbs[1].pos, wantPos, dist)
	}

	// Build a few motion frames so a trail exists, then pause with a silent reset
	// frame back at (-1, +1, 0): position must hold and trail must evaporate.
	for k := 1; k <= 6; k++ {
		now = now.Add(16 * time.Millisecond)
		activeSnap.Frame += 1536
		activeSnap.Object[1].X = 0.8 - float32(k)*0.03
		st.step(now, activeSnap, true, true, false, func(spatial.Orientation) {}, func() {})
	}
	if st.orbs[1].trailCount < 3 {
		t.Fatalf("expected active moving object to accumulate trail, got %d", st.orbs[1].trailCount)
	}
	heldPos := st.orbs[1].pos
	for range 12 {
		now = now.Add(16 * time.Millisecond)
		silentSnap.Frame = activeSnap.Frame
		st.step(now, silentSnap, true, false, false, func(spatial.Orientation) {}, func() {})
	}
	if st.orbs[1].trailCount != 0 {
		t.Fatalf("expected paused trail to clear cleanly, got trailCount=%d", st.orbs[1].trailCount)
	}
	if dist := st.orbs[1].pos.sub(heldPos).len(); dist > 1e-4 {
		t.Fatalf("silent/paused reset dragged orb from %+v to %+v", heldPos, st.orbs[1].pos)
	}
}

func TestPlayerSpatialStageNonEC3SwitchPrompt(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	synctest.Test(t, func(t *testing.T) {
		prefs := mode.DefaultSettings()
		prefs.Mode = mode.Standalone
		a, act := newTestApp(prefs)
		a.Act = applyingActions{fakeActions: act, app: a}
		p := NewPlayback()
		a.Player = p
		p.Available.Set(true)
		p.TrackStreams = func(_ context.Context, _ listening.Track) ([]playerstate.TrackStream, error) {
			return []playerstate.TrackStream{
				{Slot: playerstate.SlotLossless, Codec: "alac", BitDepth: 24, SampleRate: 48000, Quality: "lossless"},
				{Slot: playerstate.SlotAtmosEC3, Codec: "ec3", SampleRate: 48000, BitRate: 768000, Quality: "atmos-ec3"},
			}, nil
		}
		var switched []playerstate.StreamSwitch
		p.SwitchStream = func(sw playerstate.StreamSwitch) { switched = append(switched, sw) }
		p.Begin([]listening.Track{{ID: "song-1", Title: "Song"}}, listening.Start{})
		p.Update(listening.Status{
			ID:      "song-1",
			Playing: true,
			Codec:   "alac",
			Signal:  playerstate.Signal{BitDepth: 24, SampleRate: 48000, Quality: "lossless"},
		})
		p.expanded.Set(true)
		tt := stillTester(a.View, 1280, 800)
		defer tt.Close()
		tt.Advance(400 * time.Millisecond)
		tt.MoveTo(ui.Point{X: 640, Y: 400})
		tt.Advance(250 * time.Millisecond)
		if err := tt.Click(locales.PlayerSpatial()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		tt.Advance(400 * time.Millisecond)
		// Entering Spatial Stage on a stereo track that offers an Atmos EC-3
		// rendition must automatically trigger the switch without a second click.
		if len(switched) != 1 || switched[0].Slot != playerstate.SlotAtmosEC3 {
			t.Fatalf("auto-switched = %+v, want [atmos-ec3]", switched)
		}
	})
}

func TestSpatialExplanatoryTextsSingleLineAllLocales(t *testing.T) {
	ui.TakeTurn(t)
	for _, loc := range []string{"en", "zh-Hans", "zh-Hant", "ja"} {
		t.Run(loc, func(t *testing.T) {
			setTestLocale(t, loc)
			cases := []struct {
				name string
				text string
				maxW float32
				size float32
			}{
				{"atmos-help", locales.PlayerAtmosHelp(), 640, 12},
				{"spatial-output-help", locales.PlayerSpatialOutputHelp(), 640, 12},
				{"spatial-switch-prompt", locales.PlayerSpatialSwitchPrompt(), 900, 14},
				{"spatial-unavailable", locales.PlayerSpatialUnavailable(), 900, 14},
				{"spatial-hint", locales.PlayerSpatialHint(), 1200, 11},
			}
			for _, tc := range cases {
				var h float32
				tt := stillTester(func() {
					el := ui.Box().Style(style.Width(tc.maxW)).Children(func() {
						ui.Text(tc.text).Style(style.FontSize(tc.size), style.LineHeight(1.4))
					})
					ui.Effect(func() {
						if sz := el.Size().Get(); sz.Height > 0 {
							h = sz.Height
						}
					})
				}, 1280, 100)
				tt.SetLocale(loc)
				tt.Frame()
				tt.Close()
				if h > tc.size*1.4*1.45 {
					t.Errorf("[%s] %s wrapped past 1 line (h=%.1f): %q", loc, tc.name, h, tc.text)
				}
			}
		})
	}
}
