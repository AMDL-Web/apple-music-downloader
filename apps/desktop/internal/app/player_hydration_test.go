//go:build !js

package app

import (
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shellcache"
	appui "amdl/apps/desktop/internal/ui"
)

func newScopedPlayerTestApp(dataDir string, m mode.Kind, remoteURL string, tempRemoteOverride string) *App {
	s := mode.DefaultSettings()
	s.Mode = m
	s.RemoteURL = remoteURL
	a := &App{
		opts:     Options{Remote: tempRemoteOverride},
		dirs:     mode.Dirs{Data: dataDir},
		settings: s,
		view:     &appui.App{Settings: s},
		headless: newHeadlessLoop(1, 1, 1),
		log:      slog.New(slog.DiscardHandler),
	}
	a.initShellCache()
	a.initPlayer()
	return a
}

func TestPlayerRestoresOnFrame0BeforeConnectAndConsumesPendingEarlyPlay(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	// Seed a persisted standalone queue.
	a1 := newScopedPlayerTestApp(dataDir, mode.Standalone, "", "")
	a1.bindPlayer(&listening.Library{}, nil, false)
	a1.view.Player.Begin([]listening.Track{
		{Entry: "e0", ID: "101", Title: "Song A", Duration: 3 * time.Minute},
		{Entry: "e1", ID: "202", Title: "Song B", Duration: 4 * time.Minute},
		{Entry: "e2", ID: "303", Title: "Song C", Duration: 5 * time.Minute},
	}, listening.Start{Index: 0, Volume: 0.7})
	a1.view.Player.Update(listening.Status{
		ID: "101", Index: 0, Playing: true, Position: 42 * time.Second, Duration: 3 * time.Minute, Volume: 0.7,
	})
	a1.quit()

	// Restart: initPlayer() restores dormant queue immediately before bindPlayer().
	a2 := newScopedPlayerTestApp(dataDir, mode.Standalone, "", "")
	p := a2.view.Player
	if !p.Active() || p.Current().ID != "101" || p.Playing() {
		t.Fatalf("frame-0 restore before bindPlayer failed: active=%v id=%q playing=%v", p.Active(), p.Current().ID, p.Playing())
	}

	// Real Toggle() before bindPlayer queues one pending intent and flips PlayingSignal;
	// a second Toggle() immediately cancels it cleanly.
	p.Toggle()
	if !a2.player.pendingDormant.active || !p.Playing() {
		t.Fatalf("first Toggle before bindPlayer did not arm pendingDormant: active=%v playing=%v", a2.player.pendingDormant.active, p.Playing())
	}
	if a2.player.session != nil {
		t.Fatal("session must not start before backend library binds")
	}
	p.Toggle()
	if a2.player.pendingDormant.active || p.Playing() {
		t.Fatalf("second Toggle did not cancel pendingDormant: active=%v playing=%v", a2.player.pendingDormant.active, p.Playing())
	}

	// Re-arming via Toggle(), then shuffling and seeking while still unbound,
	// must bind to the same track occurrence at the updated seek position.
	p.Toggle()
	p.Send("shuffle", 1)
	if !p.Playing() {
		t.Fatal("shuffle while pendingDormant is armed dropped playing intent")
	}
	p.Send("seek", 95)
	a2.bindPlayer(&listening.Library{}, nil, false)
	if a2.player.pendingDormant.active {
		t.Fatal("bindPlayer did not consume pendingDormant")
	}
	st := p.State.Peek()
	if a2.player.session == nil || !st.Loading || p.Current().ID != "101" || !st.Shuffle || st.Position != 95*time.Second {
		t.Fatalf("pending early play did not materialize with updated shuffle/seek: session=%v id=%q st=%+v", a2.player.session, p.Current().ID, st)
	}
	a2.quit()
}

func TestPlayerScopedIsolationPreventsCrossBackendQueueLeak(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	// Persist an unscoped legacy file first.
	legacySnap := listening.BuildSnapshot([]listening.Track{
		{ID: "999", Title: "Legacy", Duration: 2 * time.Minute},
	}, []int{0}, 0, listening.Status{ID: "999", Volume: 0.45}, 0, "lyrics")
	rawLegacy, err := legacySnap.MarshalBounded(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePlayerStateRaw(dataDir, rawLegacy); err != nil {
		t.Fatal(err)
	}

	// 1. A temporary -remote CLI override must NOT claim the legacy queue (only volume),
	// and must leave legacy migration available for the configured target.
	aTemp := newScopedPlayerTestApp(dataDir, mode.Remote, "http://temp-override.local:8080", "http://temp-override.local:8080")
	if aTemp.view.Player.Current().ID != "" {
		t.Fatalf("temporary -remote override claimed legacy queue %q", aTemp.view.Player.Current().ID)
	}
	if aTemp.playerVolume() != 0.45 {
		t.Fatalf("temporary -remote override volume = %v, want inherited 0.45", aTemp.playerVolume())
	}
	aTemp.quit()

	// 2. Configured Remote A cold launch adopts the legacy queue ONCE and marks migration done.
	a := newScopedPlayerTestApp(dataDir, mode.Remote, "http://server-a.local:8080", "")
	if a.view.Player.Current().ID != "999" {
		t.Fatalf("configured Remote A failed one-time legacy migration: got %q", a.view.Player.Current().ID)
	}
	a.bindPlayer(&listening.Library{}, nil, false)
	a.view.Player.Begin([]listening.Track{
		{Entry: "a0", ID: "501", Title: "Server A Track", Duration: 3 * time.Minute},
	}, listening.Start{Index: 0, Volume: 0.6})
	a.view.Player.Update(listening.Status{
		ID: "501", Index: 0, Playing: true, Position: 15 * time.Second, Duration: 3 * time.Minute, Volume: 0.6,
	})
	a.syncPlayerSnapshot(true)

	// 3. In-process switch to Remote B must NOT leak Server A's queue or the legacy file.
	scopeB := shellcache.ScopeKey(mode.Remote, "http://server-b.local:8080", false)
	a.disconnectPlayer()
	a.switchPlayerScope(scopeB)
	a.bindPlayer(&listening.Library{}, nil, false)
	if a.view.Player.Current().ID != "" {
		t.Fatalf("cross-backend switch leaked queue track %q into server B", a.view.Player.Current().ID)
	}

	// 4. Switch back to Remote A: Server A's saved queue restores cleanly.
	scopeA := shellcache.ScopeKey(mode.Remote, "http://server-a.local:8080", false)
	a.disconnectPlayer()
	a.switchPlayerScope(scopeA)
	a.bindPlayer(&listening.Library{}, nil, false)
	if a.view.Player.Current().ID != "501" {
		t.Fatalf("switching back to server A lost queue: got %q, want 501", a.view.Player.Current().ID)
	}
	a.quit()

	// 5. Cold restart on a brand-new Remote C must NOT claim the still-existing unscoped legacy file!
	aC := newScopedPlayerTestApp(dataDir, mode.Remote, "http://server-c.local:8080", "")
	if aC.view.Player.Current().ID != "" {
		t.Fatalf("cold restart on Remote C re-claimed legacy queue %q", aC.view.Player.Current().ID)
	}
	aC.quit()

	// 6. A scoped file whose internal Scope disagrees with the requested scope is rejected.
	scopeD := shellcache.ScopeKey(mode.Remote, "http://server-d.local:8080", false)
	mismatched := listening.BuildSnapshot([]listening.Track{
		{ID: "888", Title: "Wrong Scope", Duration: time.Minute},
	}, []int{0}, 0, listening.Status{ID: "888", Volume: 0.5}, 0, "lyrics")
	mismatched.Scope = scopeA
	rawMismatch, err := mismatched.MarshalBounded(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePlayerStateFile(scopedPlayerStatePath(dataDir, scopeD), rawMismatch); err != nil {
		t.Fatal(err)
	}
	aD := newScopedPlayerTestApp(dataDir, mode.Remote, "http://server-d.local:8080", "")
	if aD.view.Player.Current().ID != "" {
		t.Fatalf("mismatched scoped file was accepted: got %q", aD.view.Player.Current().ID)
	}
	aD.quit()
}

func TestPlayerRebindDisconnectKeepsDormantMiniPlayerMounted(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	a := newScopedPlayerTestApp(dataDir, mode.Standalone, "", "")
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

func TestFreshInstallEmptyModeScopesStandaloneAndSealsLegacyMigration(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	// Empty-scope direct helpers must never read or write legacy unscoped files.
	if raw := loadScopedPlayerStateRaw(dataDir, ""); raw != nil {
		t.Fatalf("empty scope read returned %d bytes, want nil", len(raw))
	}
	if err := saveScopedPlayerStateRaw(dataDir, "", []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, playerStateFile)); !os.IsNotExist(err) {
		t.Fatalf("empty scope save wrote legacy player_state.json: err=%v", err)
	}

	// Simulate fresh install (missing settings file -> settings.Mode == "") before applyInitialScreen().
	a1 := newScopedPlayerTestApp(dataDir, "", "", "")
	if got := a1.currentShellScope(); got != "standalone" {
		t.Fatalf("fresh install currentShellScope() = %q, want standalone", got)
	}
	a1.bindPlayer(&listening.Library{}, nil, false)
	a1.view.Player.Begin([]listening.Track{
		{Entry: "f0", ID: "301", Title: "Fresh Standalone Track", Duration: 3 * time.Minute},
	}, listening.Start{Index: 0, Volume: 0.7})
	a1.view.Player.Update(listening.Status{
		ID: "301", Index: 0, Playing: true, Position: 12 * time.Second, Duration: 3 * time.Minute, Volume: 0.7,
	})
	a1.quit()

	// Even if shell_state.json is deleted/corrupted before switching to Remote B,
	// player_state.json is stamped with Scope="standalone" so Remote B never claims it.
	_ = os.Remove(filepath.Join(dataDir, "shell_state.json"))
	aRemote := newScopedPlayerTestApp(dataDir, mode.Remote, "http://server-b.local:8080", "")
	if aRemote.view.Player.Current().ID != "" {
		t.Fatalf("Remote B claimed fresh-install standalone queue %q after shell_state removal", aRemote.view.Player.Current().ID)
	}
	aRemote.quit()

	// Also verify one-time legacy migration stamps ownership onto legacy file itself so
	// deleting shell_state.json afterwards still prevents Remote C from re-claiming it.
	migDir := t.TempDir()
	legacySnap := listening.BuildSnapshot([]listening.Track{
		{ID: "991", Title: "Pre-SWR Legacy", Duration: 2 * time.Minute},
	}, []int{0}, 0, listening.Status{ID: "991", Volume: 0.5}, 0, "lyrics")
	rawLegacy, err := legacySnap.MarshalBounded(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePlayerStateRaw(migDir, rawLegacy); err != nil {
		t.Fatal(err)
	}
	aMigA := newScopedPlayerTestApp(migDir, mode.Remote, "http://server-a.local:8080", "")
	if aMigA.view.Player.Current().ID != "991" {
		t.Fatalf("Remote A did not migrate legacy file once: got %q", aMigA.view.Player.Current().ID)
	}
	aMigA.quit()
	_ = os.Remove(filepath.Join(migDir, "shell_state.json"))
	aMigC := newScopedPlayerTestApp(migDir, mode.Remote, "http://server-c.local:8080", "")
	if aMigC.view.Player.Current().ID != "" {
		t.Fatalf("Remote C claimed migrated legacy queue %q after shell_state deletion", aMigC.view.Player.Current().ID)
	}
	aMigC.quit()

	// Deterministic migration failure 1: a regular file named "player_states"
	// blocks scoped subdirectory creation; ownership is still atomically sealed
	// onto player_state.json first so Remote B can never re-claim the queue.
	blkDir := t.TempDir()
	if err := savePlayerStateRaw(blkDir, rawLegacy); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blkDir, playerStatesSubdir), []byte("file-blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	aBlkA := newScopedPlayerTestApp(blkDir, mode.Remote, "http://server-a.local:8080", "")
	if aBlkA.view.Player.Current().ID != "991" {
		t.Fatalf("Remote A with sealed legacy ownership got %q, want 991", aBlkA.view.Player.Current().ID)
	}
	aBlkA.quit()
	aBlkB := newScopedPlayerTestApp(blkDir, mode.Remote, "http://server-b.local:8080", "")
	if aBlkB.view.Player.Current().ID != "" {
		t.Fatalf("Remote B re-claimed legacy queue %q when player_states subdir creation failed", aBlkB.view.Player.Current().ID)
	}
	aBlkB.quit()

	// Deterministic migration failure 2: read-only dataDir makes sealing
	// ownership on player_state.json fail; neither Remote A nor Remote B claims
	// the queue, and both still inherit non-queue volume preference safely.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		roDir := t.TempDir()
		if err := savePlayerStateRaw(roDir, rawLegacy); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(roDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })
		aRoA := newScopedPlayerTestApp(roDir, mode.Remote, "http://server-a.local:8080", "")
		if aRoA.view.Player.Current().ID != "" {
			t.Fatalf("read-only dir allowed Remote A to claim unsealed legacy queue %q", aRoA.view.Player.Current().ID)
		}
		if aRoA.playerVolume() != 0.5 {
			t.Fatalf("read-only dir Remote A volume = %v, want inherited 0.5", aRoA.playerVolume())
		}
		aRoA.quit()
		aRoB := newScopedPlayerTestApp(roDir, mode.Remote, "http://server-b.local:8080", "")
		if aRoB.view.Player.Current().ID != "" {
			t.Fatalf("read-only dir allowed Remote B to claim unsealed legacy queue %q", aRoB.view.Player.Current().ID)
		}
		aRoB.quit()
	}
}
