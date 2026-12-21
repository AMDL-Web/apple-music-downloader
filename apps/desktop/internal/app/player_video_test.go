//go:build !js

package app

import (
	"context"
	"errors"
	"image"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/queue"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/mvstream"
	"amdl/internal/server"
)

func TestSwitchVideoKeepsActiveSessionUntilReplacement(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := appui.NewPlayback()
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
	p := appui.NewPlayback()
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
	p := appui.NewPlayback()
	a := &App{log: slog.Default(), view: &appui.App{Player: p}, headless: newHeadlessLoop(1280, 800, 1)}
	track := listening.Track{ID: "42", IsVideo: true}
	p.Begin([]listening.Track{track}, listening.Start{})
	a.setPlayerVolume(.6)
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

func TestNativeMVPlaybackForwardsTrackAccount(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := appui.NewPlayback()
	p.Available.Set(true)
	a := &App{
		log:      slog.New(slog.DiscardHandler),
		view:     &appui.App{Player: p},
		headless: newHeadlessLoop(1280, 800, 1),
	}
	reqCh := make(chan mvstream.Request, 1)
	var lib listening.Library
	detach := lib.Attach(server.LocalLibrary{
		ResolveVideo: func(_ context.Context, req mvstream.Request) (mvstream.Result, error) {
			reqCh <- req
			return mvstream.Result{}, errors.New("stop after capture")
		},
	})
	defer detach()
	a.player.library = &lib

	track := listening.Track{
		ID:         "1800447875",
		Account:    " jp-secondary ",
		Storefront: "jp",
		IsVideo:    true,
	}
	a.playMixedQueue([]listening.Track{track}, listening.Start{Index: 0})
	defer a.stopVideoSessionOnly()

	select {
	case req := <-reqCh:
		if req.Account != "jp-secondary" || req.Storefront != "jp" || req.VideoID != "1800447875" {
			t.Fatalf("ResolveVideo request = %+v, want Account=%q Storefront=%q VideoID=%q", req, "jp-secondary", "jp", "1800447875")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("native MV playback did not invoke ResolveVideo")
	}
}

type finiteVideoFrames struct {
	idx, total int
	frameDur   time.Duration
}

func (f *finiteVideoFrames) Duration() time.Duration {
	return time.Duration(f.total) * f.frameDur
}

func (f *finiteVideoFrames) Next() (ui.VideoFrame, error) {
	if f.idx >= f.total {
		return ui.VideoFrame{}, io.EOF
	}
	f.idx++
	return ui.VideoFrame{Image: image.NewGray(image.Rect(0, 0, 4, 4)), Duration: f.frameDur}, nil
}

func (f *finiteVideoFrames) Rewind() error {
	f.idx = 0
	return nil
}

func TestNativeMVNaturalEndPropagatesEndedAndResetsSnapshotPosition(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	for _, tc := range []struct {
		name   string
		tracks []listening.Track
		index  int
	}{
		{
			name: "single MV",
			tracks: []listening.Track{
				{ID: "901", Title: "Solo MV", Storefront: "jp", Duration: 3 * time.Second, IsVideo: true},
			},
			index: 0,
		},
		{
			name: "last MV in mixed queue",
			tracks: []listening.Track{
				{ID: "101", Title: "Song 1", Storefront: "jp", Duration: 3 * time.Minute},
				{ID: "902", Title: "Final MV", Storefront: "jp", Duration: 3 * time.Second, IsVideo: true},
			},
			index: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			a := newStatefulTestApp(dataDir)
			a.bindPlayer(&listening.Library{}, nil, false)
			p := a.view.Player

			vp, err := ui.NewVideoPlayer(&finiteVideoFrames{total: 3, frameDur: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			defer vp.Close()

			order := make([]int, len(tc.tracks))
			for i := range order {
				order[i] = i
			}
			mq := &mixedQueue{
				tracks:       tc.tracks,
				order:        queue.Order{Order: order, Repeat: queue.RepeatOff},
				displayIndex: tc.index,
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			vs := &videoSession{
				ctx:          ctx,
				cancel:       cancel,
				track:        tc.tracks[tc.index],
				displayIndex: tc.index,
				player:       vp,
				wantPlaying:  true,
				resolved:     listening.ResolvedVideo{Protocol: "hls", Quality: "1080p", Duration: 3 * time.Second},
			}
			a.player.mixed = mq
			a.player.video = vs
			p.Begin(tc.tracks, listening.Start{Index: tc.index, Order: order, Volume: 0.65})

			// Mid-playback status records a non-zero position and Ended=false.
			vp.Seek(1 * time.Second)
			a.pollVideoSession(vs, mq)
			if mid := p.State.Peek(); mid.Ended || mid.Position < time.Second {
				t.Fatalf("mid-playback state = %+v, want Ended=false Position>=1s", mid)
			}

			// Natural end sets Ended=true on published Status and resets persisted snapshot position to 0.
			vp.Seek(5 * time.Second)
			if !vp.Ended() {
				t.Fatal("expected finite video player to report Ended() after seeking past EOF")
			}
			a.pollVideoSession(vs, mq)
			ended := p.State.Peek()
			if !ended.Ended || ended.Playing {
				t.Fatalf("natural end status = %+v, want Ended=true Playing=false", ended)
			}
			if snap := p.Snapshot(0.65); snap.PositionMS != 0 {
				t.Fatalf("in-memory snapshot PositionMS after natural end = %d, want 0", snap.PositionMS)
			}

			a.quit()
			raw := loadPlayerStateRaw(dataDir)
			persisted, ok := listening.UnmarshalSnapshot(raw)
			if !ok || persisted.PositionMS != 0 {
				t.Fatalf("persisted snapshot after natural end = ok:%v posMS:%d, want ok:true posMS:0", ok, persisted.PositionMS)
			}
		})
	}

	t.Run("repeat one rewinds without leaving Ended true", func(t *testing.T) {
		dataDir := t.TempDir()
		a := newStatefulTestApp(dataDir)
		defer a.quit()
		a.bindPlayer(&listening.Library{}, nil, false)
		p := a.view.Player

		vp, err := ui.NewVideoPlayer(&finiteVideoFrames{total: 3, frameDur: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer vp.Close()

		track := listening.Track{ID: "903", Title: "Loop MV", Storefront: "jp", Duration: 3 * time.Second, IsVideo: true}
		mq := &mixedQueue{
			tracks:       []listening.Track{track},
			order:        queue.Order{Order: []int{0}, Repeat: queue.RepeatOne},
			displayIndex: 0,
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		vs := &videoSession{
			ctx:          ctx,
			cancel:       cancel,
			track:        track,
			displayIndex: 0,
			player:       vp,
			wantPlaying:  true,
			resolved:     listening.ResolvedVideo{Protocol: "hls", Quality: "1080p", Duration: 3 * time.Second},
		}
		a.player.mixed = mq
		a.player.video = vs
		p.Begin([]listening.Track{track}, listening.Start{Index: 0, Order: []int{0}, Repeat: queue.RepeatOne, Volume: 0.65})

		vp.Seek(5 * time.Second)
		a.pollVideoSession(vs, mq)
		if st := p.State.Peek(); st.Ended || vs.endedHandled {
			t.Fatalf("repeat-one natural end left Ended=%v endedHandled=%v", st.Ended, vs.endedHandled)
		}
	})
}

// This test publishes to the process-wide Now Playing module.
