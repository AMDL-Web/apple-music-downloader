//go:build !js

package app

import (
	"context"
	"image"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playeripc"
	appui "amdl/apps/desktop/internal/ui"
)

func TestSwitchVideoKeepsActiveSessionUntilReplacement(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := appui.NewPlayback(false)
	a := &App{log: slog.Default(), view: &appui.App{Player: p}, headless: newHeadlessLoop(1280, 800, 1)}
	a.player.library = &listening.Library{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	track := listening.Track{ID: "42", IsVideo: true}
	vs := &videoSession{ctx: ctx, cancel: cancel, track: track, wantPlaying: true, resolved: listening.ResolvedVideo{Quality: "local"}}
	a.player.video = vs
	a.player.mixed = &mixedQueue{tracks: []listening.Track{track}}
	p.Begin([]listening.Track{track}, listening.Start{})
	p.VideoQuality.Set("local")
	a.switchVideoQuality("720p")
	if ctx.Err() != nil || a.player.video != vs || p.VideoQuality.Peek() != "720p" {
		t.Fatal("request retired the playing source before the new video was available")
	}
	first := a.player.nextVideo
	a.switchVideoQuality("1080p")
	if first.ctx.Err() == nil || !p.VideoSwitching.Peek() {
		t.Fatal("reselecting did not cancel just the first pending source")
	}
	for p.VideoSwitching.Peek() {
		select {
		case task := <-a.headless.queue:
			task.fn()
		case <-time.After(2 * time.Second):
			t.Fatal("resolution did not complete")
		}
	}
	if ctx.Err() != nil || a.player.video != vs || a.player.nextVideo != nil || p.VideoQuality.Peek() != "local" || !p.VideoSwitchFailed.Peek() {
		t.Fatal("failed source did not roll back to uninterrupted playback")
	}
}

func TestVideoHandoffRejectsStaleFramesAndFollowsTransport(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	now := time.Now()
	var h videoHandoff
	seek, _, _ := h.align(now, 5*time.Second, 0, true)
	if seek <= 5*time.Second {
		t.Fatal("did not seek ahead of the moving source")
	}
	if _, _, ready := h.align(now.Add(200*ms), seek, seek, true); ready {
		t.Fatal("the clock reported the requested seek without decoding")
	}
	if _, hold, ready := h.align(now.Add(250*ms), 5250*ms, seek+150*ms, true); !hold || ready {
		t.Fatal("ahead of the active source: must wait without replacing it")
	}
	if _, hold, ready := h.align(now.Add(350*ms), 5350*ms, seek+150*ms, true); hold || ready {
		t.Fatal("resume the silent player before switching pictures")
	}
	if _, _, ready := h.align(now.Add(470*ms), 5470*ms, seek+270*ms, true); !ready {
		t.Fatal("running, aligned pictures should hand off")
	}
	seek, _, ready := h.align(now.Add(490*ms), 20*time.Second, 5470*ms, false)
	if ready || seek < 19*time.Second {
		t.Fatal("ignored a seek and pause during preroll")
	}
	if _, _, ready := h.align(now.Add(560*ms), 20*time.Second, seek+60*ms, false); !ready {
		t.Fatal("paused player should accept a warmed picture")
	}
}

func TestHLSHandoffLearnsStartupBeforeWarmCorrection(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	now := time.Now()
	var first videoHandoff
	target := first.primeHLS(now, 5*time.Second, 0, 0)
	first.align(now.Add(150*ms), 5150*ms, target, true)
	if first.hlsStartup != 0 {
		t.Fatal("a seek target is not a decoded picture")
	}
	// The silent decoder starts moving 500 ms after open, despite a
	// cached loopback. It is already behind when we see the first frame.
	seek, _, ready := first.align(now.Add(550*ms), 5550*ms, target+50*ms, true)
	if ready || seek <= 5550*ms {
		t.Fatal("late picture did not trigger a correction")
	}
	first.align(now.Add(610*ms), 5610*ms, seek+45*ms, true)
	var second videoHandoff
	target = second.primeHLS(now, 9*time.Second, 0, first.hlsStartup)
	seek, hold, ready := second.align(now.Add(550*ms), 9550*ms, target+50*ms, true)
	if !ready || hold || seek >= 0 {
		t.Fatalf("repeated the miss with the same startup delay: learned %v", first.hlsStartup)
	}
}

func TestPrimedHandoffWaitsForMotionNotFixedDelay(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	now := time.Now()
	var h videoHandoff
	target := h.prime(now, 5*time.Second, 300*ms)
	still := target + 60*ms
	if _, hold, _ := h.align(now.Add(250*ms), 5250*ms, still, true); !hold {
		t.Fatal("expected a hold while the live source catches up")
	}
	if _, hold, ready := h.align(now.Add(360*ms), still, still, true); hold || ready {
		t.Fatal("must resume before handing off")
	}
	frozen := h
	if _, _, ready := frozen.align(now.Add(440*ms), still+18*ms, still, true); ready {
		t.Fatal("a stalled decoder was published just because time passed")
	}
	if seek, hold, ready := h.align(now.Add(385*ms), still+25*ms, still+60*ms, true); seek >= 0 || hold || ready {
		t.Fatal("a transient jump while resuming triggered another correction")
	}
	if _, _, ready := h.align(now.Add(400*ms), still+40*ms, still+40*ms, true); !ready {
		t.Fatal("aligned moving clocks paid an unnecessary fixed wait")
	}
}

func TestVideoSwitchRetriesOnlyOneContinuousStall(t *testing.T) {
	t.Parallel()
	now := time.Now()
	next := &videoSession{retryURL: "loopback"}
	poll := func(s int, advancing bool, pos time.Duration) string {
		return next.stalledSource(now.Add(time.Duration(s)*time.Second), advancing, pos)
	}
	if poll(0, true, 0) != "" || poll(4, true, 0) != "" {
		t.Fatal("initial load mistaken for a stalled seek")
	}
	next.readyAt = now.Add(5 * time.Second)
	if poll(6, true, 0) != "" || poll(7, false, 0) != "" || poll(9, true, 0) != "" || poll(11, true, time.Second) != "" {
		t.Fatal("pause or clock progress counted as a stall")
	}
	next.handoff.waiting = true
	if poll(14, true, time.Second) != "" {
		t.Fatal("intentional alignment hold mistaken for a stalled seek")
	}
	next.handoff.waiting = false
	if poll(15, true, time.Second) != "" || poll(18, true, time.Second) != "loopback" || poll(21, true, time.Second) != "" {
		t.Fatal("stalled seek must replace the decoder exactly once")
	}
}

func TestLateFirstPictureDoesNotRepeatColdStartBudget(t *testing.T) {
	t.Parallel()
	now := time.Now()
	var h videoHandoff
	target := h.prime(now, 5*time.Second, 550*time.Millisecond)
	live := 5800 * time.Millisecond
	seek, _, ready := h.align(now.Add(800*time.Millisecond), live, target+60*time.Millisecond, true)
	if ready || seek <= live || seek-live >= target-5*time.Second {
		t.Fatalf("warm correction after slow startup: seek=%v, live=%v", seek, live)
	}
	// A second miss really is a slow seek; allow more headroom.
	again, _, _ := h.align(now.Add(1400*time.Millisecond), 6400*time.Millisecond, seek+60*time.Millisecond, true)
	if again-6400*time.Millisecond <= seek-live {
		t.Fatalf("did not back off after a second miss: %v", again)
	}
}

type testVideoFrames struct{}

func (testVideoFrames) Next() (ui.VideoFrame, error) {
	return ui.VideoFrame{Image: image.NewGray(image.Rect(0, 0, 4, 4)), Duration: time.Second}, nil
}
func (testVideoFrames) Rewind() error { return nil }

func TestStandbyVideoOwnership(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := appui.NewPlayback(false)
	a := &App{log: slog.Default(), view: &appui.App{Player: p}, headless: newHeadlessLoop(640, 360, 1)}
	track := listening.Track{ID: "42", IsVideo: true}
	p.Begin([]listening.Track{track}, listening.Start{})
	a.player.mixed = &mixedQueue{tracks: []listening.Track{track}}
	defer a.stopVideoSessionOnly()
	policy := true
	source := func(q string) *videoSession {
		vp, err := ui.NewVideoPlayer(testVideoFrames{})
		if err != nil {
			t.Fatal(err)
		}
		vp.SetVolume(0)
		ctx, cancel := context.WithCancel(t.Context())
		v := &videoSession{ctx: ctx, cancel: cancel, track: track, player: vp, wantPlaying: true,
			resolved: listening.ResolvedVideo{Protocol: "hls", Quality: q, CanResume: func() bool { return policy }}}
		t.Cleanup(v.close)
		return v
	}
	original := source("1080p")
	a.player.video = original
	park := func() *videoSession {
		t.Helper()
		v := source("480p")
		a.player.nextVideo = v
		a.commitVideoSwitch(a.player.mixed, true)
		a.switchVideoQuality("1080p")
		if a.player.standbyVideo != v || v.tickStop != nil || v.player.Playing() || v.audio != nil || a.player.video != original {
			t.Fatal("silent decoder not parked independently")
		}
		return v
	}
	v := park()
	a.switchVideoQuality("480p")
	if a.player.nextVideo != v || a.player.standbyVideo != nil || !v.player.Playing() || v.player.Volume() != 0 || !p.VideoSwitching.Peek() {
		t.Fatal("resume skipped silent preroll")
	}
	a.switchVideoQuality("1080p")
	if v.ctx.Err() == nil || original.ctx.Err() != nil || p.VideoSwitching.Peek() {
		t.Fatal("cancellation retired the wrong player")
	}
	v = park()
	v.deadline = time.Now().Add(-time.Second)
	a.pollVideoSession(original, a.player.mixed)
	if v.ctx.Err() == nil || a.player.standbyVideo != nil {
		t.Fatal("expired standby leaked")
	}
	v = park()
	policy = false
	a.switchVideoQuality("480p")
	if v.ctx.Err() == nil || a.player.nextVideo != nil {
		t.Fatal("stale policy was reused")
	}
	policy = true
	v = park()
	a.handleMixedCommand("pause", 0)
	if v.ctx.Err() == nil || a.player.standbyVideo != nil {
		t.Fatal("transport discontinuity retained standby")
	}
}

func TestVideoQualityKeepsOneAudioClockUntilTransportChange(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := appui.NewPlayback(false)
	a := &App{log: slog.Default(), view: &appui.App{Player: p}, headless: newHeadlessLoop(1280, 800, 1)}
	track := listening.Track{ID: "42", IsVideo: true}
	p.Begin([]listening.Track{track}, listening.Start{})
	a.player.volume = .6
	newSource := func(quality string) *videoSession {
		vp, err := ui.NewVideoPlayer(testVideoFrames{})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		t.Cleanup(vp.Close)
		vp.SetVolume(0)
		return &videoSession{player: vp, track: track, ctx: ctx, cancel: cancel, wantPlaying: true,
			resolved: listening.ResolvedVideo{Protocol: "hls", Quality: quality}}
	}
	original := newSource("1080p")
	original.player.SetVolume(.6)
	a.player.video = original
	defer a.stopVideoSessionOnly()
	for _, q := range []string{"720p", "480p", "2160p"} {
		old := a.player.video
		next := newSource(q)
		a.player.nextVideo = next
		a.commitVideoSwitch(nil, true)
		if a.player.video != next || next.audio != original || original.audio != nil || original.ctx.Err() != nil ||
			next.player.Volume() != 0 || original.player.Volume() != .6 {
			t.Fatalf("lost the original audio clock switching to %s", q)
		}
		if old != original && old.ctx.Err() == nil {
			t.Fatal("intermediate decoder leaked")
		}
	}
	a.handleMixedCommand("volume", .3)
	if original.player.Volume() != .3 || a.player.video.player.Volume() != 0 {
		t.Fatal("gain applied to wrong source")
	}
	a.player.mixed = &mixedQueue{tracks: []listening.Track{track}}
	active := a.player.video
	a.switchVideoQuality("1080p")
	if a.player.video != original || original.ctx.Err() != nil || active.ctx.Err() == nil || a.player.nextVideo != nil || original.player.Volume() != .3 {
		t.Fatal("returning to the audio clock should not open a third decoder")
	}
	a.player.nextVideo = newSource("720p")
	a.commitVideoSwitch(a.player.mixed, true)
	a.handleMixedCommand("pause", 0)
	if original.ctx.Err() == nil || a.player.video.audio != nil || a.player.video.player.Playing() || a.player.video.player.Volume() != .3 {
		t.Fatal("pause did not consolidate playback onto the selected source")
	}
}

// This test publishes to the process-wide Now Playing module.
func TestNowPlayingLastTrackGainsNextWithoutMoving(t *testing.T) {
	defer mygo.NowPlaying.Clear()
	p := appui.NewPlayback(true)
	p.Begin([]listening.Track{{ID: "1", Title: "One"}, {ID: "2", Title: "Two"}}, listening.Start{Index: 1})
	st := listening.Status{ID: "2", Index: 1, Duration: time.Minute, Playing: true}
	before := p.State.Peek()
	p.Update(st)
	updateMedia(p, before, st)
	if info, ok := mygo.NowPlaying.Info(); !ok || info.Commands&mygo.MediaNext != 0 {
		t.Fatal("next must be disabled on the last track")
	}
	before = st
	st.Repeat = 2
	p.Update(st)
	updateMedia(p, before, st)
	if info, ok := mygo.NowPlaying.Info(); !ok || info.Commands&mygo.MediaNext == 0 {
		t.Fatal("repeat all did not enable the system Next command")
	}
}

func TestPlaybackCommandsSurviveDiagnosticsExport(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	path := filepath.Join(t.TempDir(), "desktop.jsonl")
	logs := newClientLogging(path)
	a := &App{clientLogs: logs, log: logs.Logger, view: &appui.App{Player: appui.NewPlayback(true)}}
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.player.session = &session{commands: make(chan listening.Command, 8), volume: make(chan float64, 1), cancel: cancel}
	a.view.Player.Send = a.sendPlayer
	a.view.Player.Begin([]listening.Track{{ID: "123456789", Title: "Private title", Cover: "https://invalid.example/private"}}, listening.Start{})
	st := listening.Status{ID: "123456789", Playing: true, Codec: "https://invalid.example/private"}
	a.logPlayback(listening.Status{}, st)
	next := st
	next.Position = time.Second
	a.logPlayback(st, next)
	a.mediaCommand(mygo.MediaPause, 0)
	a.mediaCommand(mygo.MediaNext, 0)
	a.mediaCommand(mygo.MediaSeek, 12*time.Second)
	a.sendPlayer("volume", .43)
	st.Failure = "/private/untrusted"
	a.logPlayback(next, st)
	a.sendPlayer("stop", 0)
	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	a.clientLogs = newClientLogging(path)
	defer a.clientLogs.Close()
	raw, err := buildLocalFallbackZip("", a.formatDesktopLog(""), "", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	trace := readZipEntries(t, raw)["desktop.log"]
	for _, action := range []string{"pause", "seek", "next", "stop", "player remote", "player volume", "failed", "unknown"} {
		if !strings.Contains(trace, action) {
			t.Errorf("missing %s after restart and export: %s", action, trace)
		}
	}
	if strings.Count(trace, "player state") != 2 {
		t.Errorf("expected two transitions, no progress ticks: %s", trace)
	}
	for _, private := range []string{"123456789", "Private title", "invalid.example", "untrusted"} {
		if strings.Contains(trace, private) {
			t.Fatalf("private player data in export: %s", trace)
		}
	}
}

func TestPlayerVolumeDragCannotStarveTransport(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	logs := newClientLogging(filepath.Join(t.TempDir(), "desktop.jsonl"))
	defer logs.Close()
	p := appui.NewPlayback(true)
	a := &App{view: &appui.App{Player: p}, log: logs.Logger}
	s := &session{commands: make(chan listening.Command, 1), volume: make(chan float64, 1), preferences: make(chan playeripc.AudioPreferences, 1)}
	a.player.session = s
	p.Begin([]listening.Track{{ID: "1"}}, listening.Start{})
	for i := range 101 {
		a.sendPlayer("volume", float64(i)/100)
		a.configurePlayer(playeripc.AudioPreferences{SoundCheck: i == 100})
		if i == 50 {
			a.mediaCommand(mygo.MediaNext, 0)
		}
	}
	select {
	case c := <-s.commands:
		if c.Action != "next" {
			t.Fatalf("drag displaced Next with %v", c)
		}
	default:
		t.Fatal("lost Next")
	}
	select {
	case got := <-s.preferences:
		if !got.SoundCheck {
			t.Error("sent an obsolete configuration after a burst of edits")
		}
	default:
		t.Fatal("lost the last configuration")
	}
	select {
	case got := <-s.volume:
		if got != 1 {
			t.Errorf("last level %v", got)
		}
	default:
		t.Fatal("lost the last volume")
	}
}

// This test publishes to the process-wide Now Playing module.
func TestRemoteToggleDuringLoad(t *testing.T) {
	defer mygo.NowPlaying.Clear()
	logs := newClientLogging(filepath.Join(t.TempDir(), "desktop.jsonl"))
	defer logs.Close()
	p := appui.NewPlayback(true)
	a := &App{view: &appui.App{Player: p}, log: logs.Logger}
	a.player.session = &session{commands: make(chan listening.Command, 2)}
	a.player.off = mygo.NowPlaying.OnCommand(a.mediaCommand)
	defer a.player.off()
	p.Send = a.sendPlayer
	p.Begin([]listening.Track{{ID: "1", Title: "First", Duration: time.Minute}, {ID: "2"}}, listening.Start{})
	updateMedia(p, listening.Status{}, p.State.Peek())
	check := func(want mygo.PlaybackState) {
		t.Helper()
		info, ok := mygo.NowPlaying.Info()
		if !ok || info.State != want || info.Duration != time.Minute || info.Commands&mygo.MediaNext == 0 {
			t.Fatalf("Now Playing while loading = %+v, want state %v with duration and Next", info, want)
		}
	}
	check(mygo.PlaybackPlaying)
	a.mediaCommand(mygo.MediaPause, 0)
	check(mygo.PlaybackPaused)
	a.mediaCommand(mygo.MediaPlay, 0)
	check(mygo.PlaybackPlaying)
}
