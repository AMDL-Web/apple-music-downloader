//go:build !js

package app

import (
	"log/slog"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shellcache"
	appui "amdl/apps/desktop/internal/ui"
)

func newScopedPlayerTestApp(dataDir string, m mode.Kind, remoteURL string) *App {
	s := mode.DefaultSettings()
	s.Mode = m
	s.RemoteURL = remoteURL
	a := &App{
		dirs:     mode.Dirs{Data: dataDir},
		settings: s,
		view:     &appui.App{Settings: s},
		headless: newHeadlessLoop(1, 1, 1),
		log:      slog.New(slog.DiscardHandler),
	}
	a.initPlayer()
	return a
}

func TestPlayerRestoresOnFrame0BeforeConnectAndConsumesPendingEarlyPlay(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	// Seed a persisted standalone queue.
	a1 := newScopedPlayerTestApp(dataDir, mode.Standalone, "")
	a1.bindPlayer(&listening.Library{}, nil, false)
	a1.view.Player.Begin([]listening.Track{
		{Entry: "e0", ID: "101", Title: "Song A", Duration: 3 * time.Minute},
		{Entry: "e1", ID: "202", Title: "Song B", Duration: 4 * time.Minute},
	}, listening.Start{Index: 0, Volume: 0.7})
	a1.view.Player.Update(listening.Status{
		ID: "101", Index: 0, Playing: true, Position: 42 * time.Second, Duration: 3 * time.Minute, Volume: 0.7,
	})
	a1.quit()

	// Restart: initPlayer() restores dormant queue immediately before bindPlayer().
	a2 := newScopedPlayerTestApp(dataDir, mode.Standalone, "")
	p := a2.view.Player
	if !p.Active() || p.Current().ID != "101" || p.Playing() {
		t.Fatalf("frame-0 restore before bindPlayer failed: active=%v id=%q playing=%v", p.Active(), p.Current().ID, p.Playing())
	}

	// Early play click before backend binds queues one pending intent.
	p.Send("resume", 0)
	if !a2.player.pendingDormant.active {
		t.Fatal("early resume before bindPlayer did not queue pendingDormant")
	}
	if a2.player.session != nil {
		t.Fatal("session must not start before backend library binds")
	}

	// Explicit pause cancels the pending early play intent.
	p.Send("pause", 0)
	if a2.player.pendingDormant.active {
		t.Fatal("pause did not cancel pendingDormant")
	}

	// Re-clicking resume before bindPlayer materializes automatically once bound.
	p.Send("resume", 0)
	a2.bindPlayer(&listening.Library{}, nil, false)
	if a2.player.pendingDormant.active {
		t.Fatal("bindPlayer did not consume pendingDormant")
	}
	if a2.player.session == nil || !p.State.Peek().Loading || p.Current().ID != "101" {
		t.Fatalf("pending early play did not materialize on bindPlayer: session=%v st=%+v", a2.player.session, p.State.Peek())
	}
	a2.quit()
}

func TestPlayerScopedIsolationPreventsCrossBackendQueueLeak(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	// Persist an unscoped legacy file first to ensure target switching never adopts it.
	legacySnap := listening.BuildSnapshot([]listening.Track{
		{ID: "999", Title: "Legacy", Duration: 2 * time.Minute},
	}, []int{0}, 0, listening.Status{ID: "999", Volume: 0.5}, 0, "lyrics")
	rawLegacy, err := legacySnap.MarshalBounded(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePlayerStateRaw(dataDir, rawLegacy); err != nil {
		t.Fatal(err)
	}

	// Start in Remote A: adopts legacy on cold launch, then plays queue A.
	a := newScopedPlayerTestApp(dataDir, mode.Remote, "http://server-a.local:8080")
	a.bindPlayer(&listening.Library{}, nil, false)
	a.view.Player.Begin([]listening.Track{
		{Entry: "a0", ID: "501", Title: "Server A Track", Duration: 3 * time.Minute},
	}, listening.Start{Index: 0, Volume: 0.6})
	a.view.Player.Update(listening.Status{
		ID: "501", Index: 0, Playing: true, Position: 15 * time.Second, Duration: 3 * time.Minute, Volume: 0.6,
	})
	a.syncPlayerSnapshot(true)

	// Switch to Remote B: must NOT leak Server A's queue or the legacy file.
	scopeB := shellcache.ScopeKey(mode.Remote, "http://server-b.local:8080", false)
	a.disconnectPlayer()
	a.switchPlayerScope(scopeB)
	a.bindPlayer(&listening.Library{}, nil, false)
	if a.view.Player.Current().ID != "" {
		t.Fatalf("cross-backend switch leaked queue track %q into server B", a.view.Player.Current().ID)
	}

	// Switch back to Remote A: Server A's saved queue restores cleanly.
	scopeA := shellcache.ScopeKey(mode.Remote, "http://server-a.local:8080", false)
	a.disconnectPlayer()
	a.switchPlayerScope(scopeA)
	a.bindPlayer(&listening.Library{}, nil, false)
	if a.view.Player.Current().ID != "501" {
		t.Fatalf("switching back to server A lost queue: got %q, want 501", a.view.Player.Current().ID)
	}
	a.quit()
}

func TestPlayerRebindDisconnectKeepsDormantMiniPlayerMounted(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	a := newScopedPlayerTestApp(dataDir, mode.Standalone, "")
	a.bindPlayer(&listening.Library{}, nil, false)
	p := a.view.Player
	p.Begin([]listening.Track{
		{Entry: "e0", ID: "777", Title: "Keep Me", Duration: 3 * time.Minute},
	}, listening.Start{Index: 0, Volume: 0.65})
	p.Update(listening.Status{
		ID: "777", Index: 0, Playing: true, Position: 33 * time.Second, Duration: 3 * time.Minute, Volume: 0.65,
	})

	a.rebindDisconnectPlayer()
	if a.player.session != nil {
		t.Fatal("rebindDisconnectPlayer left live session open")
	}
	if !p.Active() || p.Current().ID != "777" || p.Playing() || p.State.Peek().Loading {
		t.Fatalf("rebindDisconnectPlayer did not normalize to paused dormant: active=%v id=%q st=%+v", p.Active(), p.Current().ID, p.State.Peek())
	}
	a.quit()
}
