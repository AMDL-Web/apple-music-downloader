//go:build js

package app

import (
	"context"
	"errors"
	"image"
	"io"
	"net/http"
	"syscall/js"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/queue"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/client"
)

type browserPlayerTransport func(*http.Request) (*http.Response, error)

func (f browserPlayerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	return f(r)
}

// Quit closes the process-wide browser audio output.
func TestBrowserPlayerRebindAndQuitDoNotWaitForRPC(t *testing.T) {
	ui.TakeTurn(t)
	a := &App{view: &appui.App{}}
	a.initPlayer()
	p := a.view.Player
	for _, quit := range []bool{false, true} {
		// Simulate a browser fetch whose cancellation cannot finish until
		// the current JS callback returns to the event loop.
		started, release := make(chan struct{}), make(chan struct{})
		c, err := client.NewWith("https://example.test", browserPlayerTransport(func(r *http.Request) (*http.Response, error) {
			close(started)
			<-r.Context().Done()
			<-release
			return nil, r.Context().Err()
		}))
		if err != nil {
			t.Fatal(err)
		}
		a.attachRemotePlayer(c, true)
		old := a.player.library
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = p.TrackStreams(t.Context(), listening.Track{ID: "123"})
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("remote lookup never reached the transport")
		}
		returned := make(chan struct{})
		go func() {
			if quit {
				a.quit()
			} else {
				a.attachRemotePlayer(c, true)
			}
			close(returned)
		}()
		select {
		case <-returned:
			close(release)
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatalf("UI waited for fetch cancellation (quit=%v)", quit)
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("old binding did not cancel the pending lookup")
		}
		if a.player.library == old || p.Enabled() == quit || p.RemoteSource.Peek() == quit {
			t.Fatalf("stale remote binding after disconnect (quit=%v)", quit)
		}
	}
}

func TestBrowserPlayerOutputWithoutDiskCache(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := &App{view: &appui.App{}}
	a.dirs.Cache = "/amdl/cache" // browser standalone, not a native filesystem
	a.setPlayerVolume(0)
	a.initPlayer()
	p := a.view.Player
	p.HideOutputDevice = false
	s := &session{preferences: make(chan playerstate.AudioPreferences, 1)}
	a.player.session = s
	p.Configure(playerstate.AudioPreferences{CacheMiB: 1024, DeviceID: "speaker"})
	got := <-s.preferences
	if got.DeviceID != "speaker" || got.CacheBytes() != 0 || a.playerCache() != "" || a.playerVolume() != 0 {
		t.Fatalf("browser lost sink/mute or enabled disk cache: %+v", got)
	}
	p.HideOutputDevice = true
	p.Configure(got)
	if (<-s.preferences).DeviceID != "" {
		t.Fatal("tried to select a sink on a host without device selection")
	}
}

func TestBrowserPlayerStatePersistsAcrossRefresh(t *testing.T) {
	ui.TakeTurn(t)
	clearStorage := func() {
		defer func() { _ = recover() }()
		if st := js.Global().Get("localStorage"); !st.IsUndefined() && !st.IsNull() {
			st.Call("removeItem", browserPlayerStateKey)
		}
	}
	clearStorage()
	t.Cleanup(clearStorage)

	c, err := client.NewWith("https://example.test", browserPlayerTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	a1 := &App{view: &appui.App{}}
	a1.initPlayer()
	a1.attachRemotePlayer(c, true)
	p1 := a1.view.Player
	tracks := []listening.Track{
		{ID: "101", Title: "Alpha", Duration: 3 * time.Minute},
		{ID: "202", Title: "Beta", Duration: 4 * time.Minute},
	}
	p1.Begin(tracks, listening.Start{Index: 0, Volume: 0.65, Repeat: 2})
	p1.Update(listening.Status{
		ID: "202", Index: 1, Playing: true,
		Position: 42 * time.Second, Duration: 4 * time.Minute,
		Volume: 0.4, Repeat: 2,
	})
	a1.setPlayerVolume(0.4)
	a1.syncPlayerSnapshot(false)
	// Simulate browser refresh: pagehide flushes immediately without waiting for throttle.
	a1.flushPlayerStateNow()
	a1.stopPlayerStateTimers()

	a2 := &App{view: &appui.App{}}
	a2.initPlayer()
	a2.attachRemotePlayer(c, true)
	p2 := a2.view.Player
	if st := p2.State.Peek(); p2.Current().ID != "202" || p2.Playing() || st.Position < 42*time.Second ||
		st.Volume != 0.4 || st.Repeat != 2 {
		t.Fatalf("browser refresh lost player state: track=%+v status=%+v", p2.Current(), st)
	}
	p2.Send("stop", 0)
	a2.stopPlayerStateTimers()

	a3 := &App{view: &appui.App{}}
	a3.initPlayer()
	a3.attachRemotePlayer(c, true)
	if a3.view.Player.Current().ID != "" || a3.playerVolume() != 0.4 {
		t.Fatalf("after stop on refresh: track=%+v vol=%v", a3.view.Player.Current(), a3.playerVolume())
	}
	a3.stopPlayerStateTimers()
}

type jsFiniteVideoFrames struct {
	idx, total int
	frameDur   time.Duration
}

func (f *jsFiniteVideoFrames) Duration() time.Duration {
	return time.Duration(f.total) * f.frameDur
}

func (f *jsFiniteVideoFrames) Next() (ui.VideoFrame, error) {
	if f.idx >= f.total {
		return ui.VideoFrame{}, io.EOF
	}
	f.idx++
	return ui.VideoFrame{Image: image.NewGray(image.Rect(0, 0, 4, 4)), Duration: f.frameDur}, nil
}

func (f *jsFiniteVideoFrames) Rewind() error {
	f.idx = 0
	return nil
}

func TestWebVideoSwitchFailureAndCancelKeepTickerAlive(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	drainUntil := func(t *testing.T, h *headlessLoop, cond func() bool, msg string) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for !cond() {
			select {
			case task := <-h.queue:
				task.fn()
			case <-deadline:
				t.Fatalf("timed out waiting for: %s", msg)
			}
		}
	}

	setup := func(t *testing.T, rt func(*http.Request) (*http.Response, error)) (*App, *webVideoPlayer) {
		t.Helper()
		c, err := client.NewWith("https://example.test", browserPlayerTransport(rt))
		if err != nil {
			t.Fatal(err)
		}
		a := &App{view: &appui.App{}, headless: newHeadlessLoop(1280, 800, 1)}
		a.opts.Preview = "test"
		a.initPlayer()
		a.attachRemotePlayer(c, true)
		t.Cleanup(func() {
			a.stopVideoSessionOnly()
			a.stopPlayerStateTimers()
		})

		vp, err := ui.NewVideoPlayer(&jsFiniteVideoFrames{total: 6, frameDur: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(vp.Close)
		vp.Pause()

		track := listening.Track{ID: "1800447875", Title: "MV", Storefront: "jp", Duration: 6 * time.Second, IsVideo: true}
		mq := &mixedQueue{
			tracks:       []listening.Track{track},
			order:        queue.Order{Order: []int{0}, Repeat: queue.RepeatOff},
			displayIndex: 0,
		}
		p := a.view.Player
		p.Begin([]listening.Track{track}, listening.Start{Index: 0, Order: []int{0}, Volume: 0.65})
		// Enable subtitle cadence so ticker polls every 50ms.
		p.VideoSubtitleID.Set("cc:CC1")

		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		a.player.mixed = mq
		a.player.videoSeq = 1
		wvp := &webVideoPlayer{
			seq:          1,
			ctx:          ctx,
			cancel:       cancel,
			track:        track,
			displayIndex: 0,
			vp:           vp,
			resolved: listening.ResolvedVideo{
				Protocol:   "hls",
				Quality:    "1080p",
				StreamID:   "hls:1080",
				AudioGroup: "audio-aac",
				Duration:   6 * time.Second,
			},
		}
		a.player.webVideo = wvp
		a.startWebVideoTicker(wvp.seq)
		return a, wvp
	}

	t.Run("quality switch failure restarts ticker", func(t *testing.T) {
		a, wvp := setup(t, func(*http.Request) (*http.Response, error) {
			return nil, errors.New("network boom")
		})
		p := a.view.Player

		a.switchVideoQuality("hls:2160")
		drainUntil(t, a.headless, func() bool {
			return !p.VideoSwitching.Peek() && p.VideoSwitchFailed.Peek()
		}, "quality switch failure rollback")

		if wvp.seq != a.player.videoSeq {
			t.Fatalf("restored player seq = %d, want %d", wvp.seq, a.player.videoSeq)
		}
		wvp.vp.Seek(2 * time.Second)
		drainUntil(t, a.headless, func() bool {
			return p.State.Peek().Position >= 2*time.Second
		}, "ticker polling position after failed quality switch")

		wvp.vp.Seek(10 * time.Second)
		drainUntil(t, a.headless, func() bool {
			return p.State.Peek().Ended
		}, "ticker detecting natural end after failed quality switch")
	})

	t.Run("audio switch failure restarts ticker", func(t *testing.T) {
		a, wvp := setup(t, func(*http.Request) (*http.Response, error) {
			return nil, errors.New("audio track switch failed")
		})
		p := a.view.Player

		a.switchVideoAudio("audio-atmos")
		drainUntil(t, a.headless, func() bool {
			return !p.VideoSwitching.Peek() && p.VideoSwitchFailed.Peek()
		}, "audio switch failure rollback")

		if wvp.seq != a.player.videoSeq {
			t.Fatalf("restored player seq = %d, want %d", wvp.seq, a.player.videoSeq)
		}
		wvp.vp.Seek(2 * time.Second)
		drainUntil(t, a.headless, func() bool {
			return p.State.Peek().Position >= 2*time.Second
		}, "ticker polling position after failed audio switch")
	})

	t.Run("quality switch cancel restarts ticker", func(t *testing.T) {
		started := make(chan struct{}, 1)
		a, wvp := setup(t, func(r *http.Request) (*http.Response, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		p := a.view.Player

		a.switchVideoQuality("hls:2160")
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("quality switch never issued ResolveVideo")
		}
		a.switchVideoQuality("hls:1080")
		if p.VideoSwitching.Peek() {
			t.Fatal("reselecting current stream did not cancel switch")
		}
		wvp.vp.Seek(2 * time.Second)
		drainUntil(t, a.headless, func() bool {
			return p.State.Peek().Position >= 2*time.Second
		}, "ticker polling position after canceled quality switch")
	})

	t.Run("audio switch cancel restarts ticker", func(t *testing.T) {
		started := make(chan struct{}, 1)
		a, wvp := setup(t, func(r *http.Request) (*http.Response, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		p := a.view.Player

		a.switchVideoAudio("audio-atmos")
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("audio switch never issued ResolveVideo")
		}
		a.switchVideoAudio("audio-aac")
		if p.VideoSwitching.Peek() {
			t.Fatal("reselecting current audio group did not cancel switch")
		}
		wvp.vp.Seek(3 * time.Second)
		drainUntil(t, a.headless, func() bool {
			return p.State.Peek().Position >= 3*time.Second
		}, "ticker polling position after canceled audio switch")
	})
}
