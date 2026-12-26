//go:build !js

package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
)

// BenchmarkPausedPlayerState500Tracks measures the per-tick cost of periodic
// paused-playback status ticks on a 500-track queue once playerStateSaveInterval
// (5s) has elapsed since the initial write.
func BenchmarkPausedPlayerState500Tracks(b *testing.B) {
	ui.TakeTurn(b)
	dataDir := b.TempDir()
	a := newStatefulTestApp(dataDir)
	defer a.quit()
	a.bindPlayer(&listening.Library{}, nil, false)
	p := a.view.Player

	tracks := make([]listening.Track, 500)
	for i := range tracks {
		tracks[i] = listening.Track{
			Entry:      fmt.Sprintf("e-%03d", i),
			ID:         fmt.Sprintf("%d", 1000000+i),
			Title:      fmt.Sprintf("Track Title %03d", i),
			Artist:     "Sample Artist Name",
			Album:      "Sample Album Name",
			Cover:      fmt.Sprintf("https://example.invalid/cover/%03d.jpg", i),
			Duration:   4 * time.Minute,
			Storefront: "jp",
		}
	}
	p.Begin(tracks, listening.Start{Index: 0, Volume: 0.7})
	paused := listening.Status{
		ID:       "1000000",
		Index:    0,
		Playing:  false,
		Loading:  false,
		Position: 45 * time.Second,
		Duration: 4 * time.Minute,
		Volume:   0.7,
	}
	p.Update(paused)
	a.syncPlayerSnapshot(true)
	a.stopPlayerStateTimers()
	a.flushPlayerStateNow()

	a.player.state.mu.Lock()
	if got := len(a.player.state.latest.Tracks); got != 500 {
		a.player.state.mu.Unlock()
		b.Fatalf("latest.Tracks = %d, want 500", got)
	}
	a.player.state.mu.Unlock()

	// Intercept writerWake synchronously on the benchmark goroutine so both
	// UI-thread Snapshot() deep-cloning and writer-thread MarshalBounded()
	// are accounted for deterministically per tick.
	wake := make(chan struct{}, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	close(done)
	a.player.state.mu.Lock()
	a.player.state.stopped = false
	a.player.state.writerOn = true
	a.player.state.writerWake = wake
	a.player.state.writerStop = stop
	a.player.state.writerDone = done
	a.player.state.lastWrite = time.Now().Add(-10 * time.Second)
	a.player.state.mu.Unlock()

	var flushes int64
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		a.syncPlayerSnapshot(false)
		select {
		case <-wake:
			flushes++
			a.flushPlayerStateNow()
		default:
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(flushes)/float64(b.N), "flushes/op")
}

// TestPlayerStatePausedSkipsRemarshalAndUpdatesLastWrite guards both halves of
// the paused-playback 4 Hz storm regression:
//  1. Unchanged periodic ticks while paused skip p.Snapshot() deep-cloning and
//     background MarshalBounded even after playerStateSaveInterval (5s) elapses.
//  2. When flushPlayerStateNow encodes identical JSON (encoded == lastSaved),
//     it refreshes lastWrite so subsequent ticks never see due==true forever.
func TestPlayerStatePausedSkipsRemarshalAndUpdatesLastWrite(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()
	a := newStatefulTestApp(dataDir)
	defer a.quit()
	a.bindPlayer(&listening.Library{}, nil, false)
	p := a.view.Player

	tracks := make([]listening.Track, 50)
	for i := range tracks {
		tracks[i] = listening.Track{
			ID:       fmt.Sprintf("%d", 2000000+i),
			Title:    fmt.Sprintf("Track %d", i),
			Duration: 3 * time.Minute,
		}
	}
	p.Begin(tracks, listening.Start{Index: 0, Volume: 0.7})
	p.Update(listening.Status{
		ID:       "2000000",
		Index:    0,
		Playing:  false,
		Loading:  false,
		Position: 30 * time.Second,
		Duration: 3 * time.Minute,
		Volume:   0.7,
	})
	a.syncPlayerSnapshot(true)
	a.stopPlayerStateTimers()
	a.flushPlayerStateNow()

	wake := make(chan struct{}, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	close(done)
	stale := time.Now().Add(-10 * time.Second)
	a.player.state.mu.Lock()
	a.player.state.stopped = false
	a.player.state.writerOn = true
	a.player.state.writerWake = wake
	a.player.state.writerStop = stop
	a.player.state.writerDone = done
	a.player.state.lastWrite = stale
	origPtr := &a.player.state.latest.Tracks[0]
	a.player.state.mu.Unlock()

	// 1. Periodic paused tick past 5s must neither clone Tracks nor queue a save.
	a.syncPlayerSnapshot(false)
	select {
	case <-wake:
		t.Fatal("unchanged paused tick queued a redundant background state save")
	default:
	}
	a.player.state.mu.Lock()
	afterPtr := &a.player.state.latest.Tracks[0]
	refreshedWrite := a.player.state.lastWrite
	a.player.state.mu.Unlock()
	if afterPtr != origPtr {
		t.Fatal("unchanged paused tick cloned queue Tracks slice")
	}
	if !refreshedWrite.After(stale) {
		t.Fatalf("lastWrite did not refresh on paused no-op tick: %v <= %v", refreshedWrite, stale)
	}

	// 2. Direct flushPlayerStateNow with unchanged encoded JSON must still
	// refresh lastWrite so due does not stay permanently true.
	a.player.state.mu.Lock()
	a.player.state.lastWrite = stale
	a.player.state.mu.Unlock()
	a.flushPlayerStateNow()
	a.player.state.mu.Lock()
	afterEqualFlush := a.player.state.lastWrite
	a.player.state.mu.Unlock()
	if !afterEqualFlush.After(stale) {
		t.Fatalf("flushPlayerStateNow(encoded == lastSaved) left lastWrite stale: %v <= %v", afterEqualFlush, stale)
	}
}

// TestPlayerStateMuteWhilePausedPersistsBeforeMute verifies that muting via
// the player controls while paused updates BeforeMute on the fast volume-save
// path without cloning the queue, so a cold restart still remembers the
// pre-mute volume.
func TestPlayerStateMuteWhilePausedPersistsBeforeMute(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()
	a := newStatefulTestApp(dataDir)
	settings := mode.DefaultSettings()
	settings.Mode = mode.Standalone
	a.view = &appui.App{
		Store:        store.New(func(fn func()) { fn() }, nil),
		Settings:     settings,
		Act:          shotActions{},
		NoMotion:     true,
		FlatBackdrop: true,
	}
	a.initPlayer()
	a.bindPlayer(&listening.Library{}, nil, false)
	p := a.view.Player

	p.Begin([]listening.Track{{ID: "3000001", Title: "Paused Song", Artist: "Art", Duration: 3 * time.Minute}}, listening.Start{Index: 0, Volume: 0.72})
	a.setPlayerVolume(0.72)
	p.Update(listening.Status{
		ID:       "3000001",
		Index:    0,
		Playing:  false,
		Loading:  false,
		Position: 20 * time.Second,
		Duration: 3 * time.Minute,
		Volume:   0.72,
	})
	a.syncPlayerSnapshot(true)
	a.flushPlayerStateNow()
	p.Expand()

	tt := ui.NewTester(a.view.View, 1280, 840)
	defer tt.Close()
	tt.Advance(500 * time.Millisecond)
	if err := tt.Click(locales.PlayerMute()); err != nil {
		t.Fatalf("click Mute while paused: %v", err)
	}
	tt.Frame()

	// Periodic paused tick after muting must preserve BeforeMute and persist it.
	a.syncPlayerSnapshot(false)
	a.quit()

	persisted, ok := listening.UnmarshalSnapshot(loadPlayerStateRaw(dataDir))
	if !ok {
		t.Fatal("failed to unmarshal persisted player_state.json")
	}
	if persisted.Volume == nil || *persisted.Volume != 0 {
		t.Fatalf("persisted Volume = %v, want 0", persisted.Volume)
	}
	if persisted.BeforeMute != 0.72 {
		t.Fatalf("persisted BeforeMute = %v, want 0.72", persisted.BeforeMute)
	}
}
