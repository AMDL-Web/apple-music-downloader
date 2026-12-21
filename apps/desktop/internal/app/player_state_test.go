//go:build !js

package app

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/client"
	"amdl/internal/playerrpc"
)

func newStatefulTestApp(dataDir string) *App {
	a := &App{
		dirs:     mode.Dirs{Data: dataDir},
		view:     &appui.App{},
		headless: newHeadlessLoop(1, 1, 1),
		log:      slog.New(slog.DiscardHandler),
	}
	a.initPlayer()
	return a
}

func TestPlayerStatePersistsAcrossRestartAndResumesAtSavedPosition(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	tracks := []listening.Track{
		{Entry: "e0", ID: "101", Title: "One", Artist: "Art", Album: "Alb", Duration: 3 * time.Minute, Storefront: "jp"},
		{Entry: "e1", ID: "202", Title: "Two", Artist: "Art", Album: "Alb", Duration: 4 * time.Minute, Storefront: "jp"},
		{Entry: "e2", ID: "303", Title: "Three", Artist: "Art", Album: "Alb", Duration: 5 * time.Minute, Storefront: "jp"},
	}

	// Session 1: play, advance into shuffled queue, adjust volume & pane, then quit.
	a1 := newStatefulTestApp(dataDir)
	a1.bindPlayer(&listening.Library{}, nil, false)
	p1 := a1.view.Player
	p1.Begin(tracks, listening.Start{Index: 0, Volume: 0.65, Shuffle: true, Repeat: 2})
	p1.Update(listening.Status{
		ID: "202", Index: 1, Order: []int{2, 1, 0},
		Playing: true, Position: 75 * time.Second, Duration: 4 * time.Minute,
		Volume: 0.65, Shuffle: true, Repeat: 2,
	})
	a1.sendPlayer("volume", 0.35)
	if p1.OnPaneChange != nil {
		p1.OnPaneChange("queue")
	}
	a1.quit()

	if _, err := os.Stat(filepath.Join(dataDir, playerStateFile)); err != nil {
		t.Fatalf("player_state.json missing after quit: %v", err)
	}

	// Session 2: cold restart. Replicate startup sequence where connect() runs
	// disconnectPlayer() before the backend binds via bindPlayer().
	a2 := newStatefulTestApp(dataDir)
	if got := a2.playerVolume(); got != 0.35 {
		t.Fatalf("restored volume = %v, want 0.35", got)
	}
	a2.disconnectPlayer()
	a2.bindPlayer(&listening.Library{}, nil, false)
	p2 := a2.view.Player
	if a2.player.session != nil {
		t.Fatal("restore must stay dormant without opening a live playback session")
	}
	st := p2.State.Peek()
	// flushPlayerStateNow advances playing position by min(time.Since(at), 500ms)
	// on quit, so allow up to 500ms of wall-clock drift while waiting for the
	// async writer goroutine to drain under CI load.
	if p2.Current().ID != "202" || p2.Playing() || st.Loading || st.Index != 1 ||
		st.Position < 75*time.Second || st.Position > 75*time.Second+500*time.Millisecond ||
		st.Duration != 4*time.Minute ||
		st.Volume != 0.35 || !st.Shuffle || st.Repeat != 2 {
		t.Fatalf("restored dormant state = track:%+v status:%+v", p2.Current(), st)
	}

	// Dormant controls mutate state and persist without starting audio.
	p2.Send("seek", 90)
	if a2.player.session != nil || p2.State.Peek().Position != 90*time.Second {
		t.Fatalf("dormant seek = session:%v pos:%v", a2.player.session, p2.State.Peek().Position)
	}
	p2.Send("repeat", 1)
	p2.Send("volume", 0.5)
	if p2.State.Peek().Repeat != 1 || p2.State.Peek().Volume != 0.5 || a2.player.session != nil {
		t.Fatalf("dormant repeat/volume = %+v", p2.State.Peek())
	}

	// Clicking Resume materializes the live session at the scrubbed position
	// and keeps the restored shuffled order.
	p2.Resume()
	if a2.player.session == nil {
		t.Fatal("Resume on dormant player did not start a live session")
	}
	if cur := p2.State.Peek(); !cur.Loading || cur.ID != "202" || cur.Index != 1 ||
		cur.Position != 90*time.Second || cur.Duration != 4*time.Minute ||
		!cur.Shuffle || cur.Repeat != 1 || cur.Volume != 0.5 {
		t.Fatalf("materialized live state = %+v", cur)
	}
	if gotOrder := p2.Snapshot(0.5).Order; !slices.Equal(gotOrder, []int{2, 1, 0}) {
		t.Fatalf("materialized shuffle order = %v, want [2 1 0]", gotOrder)
	}

	// Explicit Stop clears the saved queue while retaining Volume.
	p2.Send("stop", 0)
	a2.quit()

	// Session 3: stays closed after explicit Stop, still remembers Volume.
	a3 := newStatefulTestApp(dataDir)
	a3.bindPlayer(&listening.Library{}, nil, false)
	if a3.view.Player.Current().ID != "" || a3.playerVolume() != 0.5 {
		t.Fatalf("after explicit stop: current=%+v volume=%v", a3.view.Player.Current(), a3.playerVolume())
	}
	a3.quit()
}

func TestPlayerStateDormantNavigationAndShuffle(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	snap := listening.BuildSnapshot([]listening.Track{
		{ID: "11", Title: "First", Duration: 2 * time.Minute},
		{ID: "22", Title: "Second", Duration: 3 * time.Minute},
		{ID: "33", Title: "Third", Duration: 4 * time.Minute},
	}, []int{0, 1, 2}, 0, listening.Status{
		ID: "11", Index: 0, Position: 30 * time.Second, Duration: 2 * time.Minute, Volume: 0.6,
	}, 0, "lyrics")
	raw, err := snap.MarshalBounded(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePlayerStateRaw(dataDir, raw); err != nil {
		t.Fatal(err)
	}

	// Previous at track 0 seeks to 0 without starting playback.
	a := newStatefulTestApp(dataDir)
	a.bindPlayer(&listening.Library{}, nil, false)
	p := a.view.Player
	p.Send("previous", 0)
	if a.player.session != nil || p.State.Peek().Position != 0 {
		t.Fatalf("dormant previous at index 0: session=%v pos=%v", a.player.session, p.State.Peek().Position)
	}

	// Dormant shuffle pins current track at index 0 without starting audio.
	p.Send("shuffle", 1)
	if a.player.session != nil || !p.State.Peek().Shuffle || p.Current().ID != "11" {
		t.Fatalf("dormant shuffle: session=%v st=%+v", a.player.session, p.State.Peek())
	}

	// Dormant playAt materializes a live session at the chosen display index.
	p.Send("playAt", 2)
	if a.player.session == nil || !p.State.Peek().Loading || p.State.Peek().Index != 2 || p.State.Peek().Position != 0 {
		t.Fatalf("dormant playAt: session=%v st=%+v", a.player.session, p.State.Peek())
	}
	a.quit()
}

func TestPlayerStateIgnoredInShotsMode(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()
	snap := listening.BuildSnapshot([]listening.Track{{ID: "11", Title: "Saved"}}, []int{0}, 0,
		listening.Status{ID: "11", Volume: 0.2}, 0, "lyrics")
	raw, err := snap.MarshalBounded(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePlayerStateRaw(dataDir, raw); err != nil {
		t.Fatal(err)
	}
	a := &App{
		opts:     Options{Shots: t.TempDir()},
		dirs:     mode.Dirs{Data: dataDir},
		view:     &appui.App{},
		headless: newHeadlessLoop(1, 1, 1),
		log:      slog.New(slog.DiscardHandler),
	}
	a.initPlayer()
	a.bindPlayer(&listening.Library{}, nil, false)
	if a.view.Player.Current().ID != "" || a.playerVolume() != listening.DefaultVolume {
		t.Fatalf("shots mode restored persisted state: current=%+v vol=%v", a.view.Player.Current(), a.playerVolume())
	}
	a.sendPlayer("stop", 0)
	if after := loadPlayerStateRaw(dataDir); string(after) != string(raw) {
		t.Fatal("shots mode modified persisted player_state.json")
	}
}

func TestPlayerStateDormantExpandLoadsLyrics(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()
	snap := listening.BuildSnapshot([]listening.Track{{ID: "101", Title: "Song", Storefront: "jp"}}, []int{0}, 0,
		listening.Status{ID: "101", Position: 10 * time.Second, Volume: 0.65}, 0, "lyrics")
	raw, err := snap.MarshalBounded(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePlayerStateRaw(dataDir, raw); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(playerrpc.Reply[[]listening.Line]{
			Method: string(playerrpc.Lyrics),
			Result: []listening.Line{{Text: "Restored verse"}},
		})
	}))
	defer srv.Close()
	c, err := client.NewWith(srv.URL, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	a := newStatefulTestApp(dataDir)
	a.attachRemotePlayer(c, true)
	p := a.view.Player
	if p.Current().ID != "101" || p.Lines.Peek() != nil {
		t.Fatalf("expected dormant restored track without preloaded lyrics: %+v", p.Current())
	}
	p.OnExpand()
	select {
	case task := <-a.headless.queue:
		task.fn()
	case <-time.After(2 * time.Second):
		t.Fatal("dormant expand did not deliver lyrics")
	}
	if lines := p.Lines.Peek(); len(lines) != 1 || lines[0].Text != "Restored verse" {
		t.Fatalf("dormant lyrics = %+v", lines)
	}
	a.quit()
}

func TestPlayerStateFastTickSkipsQueueCloneAndDrainsAsyncWriter(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	a := newStatefulTestApp(dataDir)
	a.bindPlayer(&listening.Library{}, nil, false)
	p := a.view.Player
	tracks := []listening.Track{
		{ID: "101", Title: "One", Duration: 3 * time.Minute},
		{ID: "202", Title: "Two", Duration: 4 * time.Minute},
	}
	p.Begin(tracks, listening.Start{Index: 0, Volume: 0.7})
	p.Update(listening.Status{
		ID: "101", Index: 0, Playing: true,
		Position: 10 * time.Second, Duration: 3 * time.Minute,
		Volume: 0.7,
	})
	a.syncPlayerSnapshot(true)

	// Wait until the initial async save completes so subsequent ticks are non-due.
	deadline := time.Now().Add(2 * time.Second)
	for {
		a.player.state.mu.Lock()
		written := !a.player.state.lastWrite.IsZero()
		a.player.state.mu.Unlock()
		if written {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background writer did not flush initial snapshot")
		}
		time.Sleep(5 * time.Millisecond)
	}

	a.player.state.mu.Lock()
	origPtr := &a.player.state.latest.Tracks[0]
	a.player.state.mu.Unlock()

	// Non-due periodic ticks update scalar position in place without cloning Tracks.
	p.Update(listening.Status{
		ID: "101", Index: 0, Playing: true,
		Position: 25 * time.Second, Duration: 3 * time.Minute,
		Volume: 0.7,
	})
	a.syncPlayerSnapshot(false)

	a.player.state.mu.Lock()
	afterPtr := &a.player.state.latest.Tracks[0]
	afterPos := a.player.state.latest.PositionMS
	a.player.state.mu.Unlock()
	if afterPtr != origPtr {
		t.Fatal("non-due periodic tick cloned queue Tracks slice")
	}
	if afterPos != 25000 {
		t.Fatalf("non-due tick PositionMS = %d, want 25000", afterPos)
	}

	// Seek uses fast path and coalesced background writer; quit drains cleanly.
	a.syncPlayerSeekSnapshot(42.5)
	a.player.state.mu.Lock()
	seekPtr := &a.player.state.latest.Tracks[0]
	seekPos := a.player.state.latest.PositionMS
	a.player.state.mu.Unlock()
	if seekPtr != origPtr || seekPos != 42500 {
		t.Fatalf("seek fast path: sameSlice=%v pos=%d", seekPtr == origPtr, seekPos)
	}

	// Track change triggers a fresh snapshot.
	p.Update(listening.Status{
		ID: "202", Index: 1, Playing: true,
		Position: 0, Duration: 4 * time.Minute,
		Volume: 0.7,
	})
	a.syncPlayerSnapshot(false)
	a.player.state.mu.Lock()
	changedPtr := &a.player.state.latest.Tracks[0]
	a.player.state.mu.Unlock()
	if changedPtr == origPtr {
		t.Fatal("track change unexpectedly reused old snapshot slice")
	}

	a.quit()
	raw := loadPlayerStateRaw(dataDir)
	snap, ok := listening.UnmarshalSnapshot(raw)
	if !ok || snap.Index != 1 {
		t.Fatalf("persisted snapshot after quit drain = ok:%v index:%d", ok, snap.Index)
	}
}
