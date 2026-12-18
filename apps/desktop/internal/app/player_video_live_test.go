//go:build !js

package app

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/local"
)

// TestLiveVideoSwitch measures the native player's publish boundary, not
// just manifest resolution. Use an isolated copy of a test subscription.
func TestLiveVideoSwitch(t *testing.T) {
	account, id := os.Getenv("AMDL_PLAYER_ACCOUNT"), os.Getenv("AMDL_PLAYER_MV")
	if account == "" || id == "" {
		t.Skip("set AMDL_PLAYER_ACCOUNT and AMDL_PLAYER_MV")
	}
	ui.TakeTurn(t)
	root := t.TempDir()
	dirs := local.Dirs{Data: filepath.Join(root, "data"), Cache: filepath.Join(root, "cache"), Music: filepath.Join(root, "music")}
	dest := filepath.Join(dirs.AccountsDir(), "accounts", "test")
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"session.json", "device.json"} {
		raw, err := os.ReadFile(filepath.Join(account, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dest, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var lib listening.Library
	b, err := (local.Backend{Dirs: dirs, AttachLocal: lib.Attach}).Start()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Stop()
	measureNativeSwitch(t, &lib, id)
}

func measureNativeSwitch(t *testing.T, lib *listening.Library, id string) {
	t.Helper()
	p := appui.NewPlayback(false)
	a := &App{log: slog.New(slog.NewTextHandler(io.Discard, nil)), view: &appui.App{Player: p}, headless: newHeadlessLoop(640, 360, 1)}
	a.player.library = lib
	track := listening.Track{ID: id, Storefront: "jp", IsVideo: true}
	mq := &mixedQueue{tracks: []listening.Track{track}}
	a.player.mixed = mq
	p.Begin(mq.tracks, listening.Start{})
	defer a.stopVideoSessionOnly()
	tt := ui.NewTester(func() {
		render := func(vp *ui.VideoPlayer) {
			if vp != nil {
				ui.Video(vp).Style(s.Width(320), s.Height(180))
			}
		}
		ui.Box().Children(func() { ui.DynamicOn(p.Video.Get, render); ui.DynamicOn(p.NextVideo.Get, render) })
	}, 640, 360)
	defer tt.Close()
	tick := time.NewTicker(time.Second / 60)
	defer tick.Stop()
	wait := func(done func() bool) {
		t.Helper()
		timeout := time.After(35 * time.Second)
		for {
			select {
			case task := <-a.headless.queue:
				task.fn()
			case <-tick.C:
				tt.Advance(time.Second / 60)
				if p.VideoSwitchFailed.Peek() || a.player.video.failure != "" {
					t.Fatalf("BENCH failed: protocol=%s failure=%s", a.player.video.resolved.Protocol, a.player.video.failure)
				}
				if done() {
					return
				}
			case <-timeout:
				if vp := p.Video.Peek(); vp != nil {
					t.Logf("BENCH timeout ready=%t pos=%v playing=%t buff=%t", vp.Ready(), vp.Position(), vp.Playing(), vp.Buffering())
				}
				t.Fatalf("BENCH timeout %s", a.player.video.resolved.Protocol)
			}
		}
	}
	start := time.Now()
	a.startVideoTrack(mq, track, 0, "", 0, true)
	wait(func() bool { return p.Video.Peek() != nil && p.Video.Peek().Ready() && p.Video.Peek().Position() > 0 })
	src := a.player.video.resolved
	t.Logf("BENCH startup %s %s %v %dms", src.Protocol, src.Quality, src.Available, time.Since(start).Milliseconds())
	if len(src.Available) < 2 {
		t.Fatal("BENCH requires two tiers")
	}
	wait(func() bool { return p.Video.Peek().Position() > 3*time.Second })
	start = time.Now()
	a.loadVideoChoices()
	wait(func() bool { return !p.VideoChoicesLoading.Peek() })
	t.Logf("BENCH menu %dms", time.Since(start).Milliseconds())
	var samples []int64
	for i := range 10 {
		target := src.Available[len(src.Available)-1]
		if i%2 != 0 {
			target = src.Quality
			if os.Getenv("AMDL_PLAYER_MIDDLE") != "" && len(src.Available) > 2 {
				target = src.Available[1]
			}
		}
		old := a.player.video
		start = time.Now()
		a.switchVideoQuality(target)
		var open, ready time.Duration
		wait(func() bool {
			if vp := p.NextVideo.Peek(); vp != nil {
				if open == 0 {
					open = time.Since(start)
				}
				if ready == 0 && vp.Ready() && !vp.Buffering() {
					ready = time.Since(start)
				}
			}
			return a.player.video != old && p.Video.Peek() == a.player.video.player && p.Video.Peek().Ready() && !p.VideoSwitching.Peek()
		})
		total := time.Since(start).Milliseconds()
		got := a.player.video.resolved
		if got.Quality != target {
			t.Fatalf("BENCH wanted %s got %s", target, got.Quality)
		}
		t.Logf("BENCH %s %s open=%d ready=%d total=%dms seeks=%d", got.Protocol, target, open.Milliseconds(), ready.Milliseconds(), total, a.player.video.seeks)
		samples = append(samples, total)
	}
	slices.Sort(samples)
	t.Logf("BENCH p50=%d p95=%dms", samples[4], samples[9])
}
