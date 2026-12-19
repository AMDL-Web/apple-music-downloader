//go:build js

package app

import (
	"net/http"
	"testing"
	"time"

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
