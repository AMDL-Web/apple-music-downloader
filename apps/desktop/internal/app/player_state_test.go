//go:build !js

package app

import (
	"context"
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
	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/internal/store"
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

func TestPlayerDormantFailedAndThreeLocalCopies(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	t.Run("dormant_switch_waits_for_resume_and_persists", func(t *testing.T) {
		dataDir := t.TempDir()
		tracks := []listening.Track{
			{Entry: "e0", ID: "11", Title: "One", Duration: 3 * time.Minute},
			{Entry: "e1", ID: "22", Title: "Two", Duration: 3 * time.Minute},
		}
		snap := listening.BuildSnapshot(tracks, []int{1, 0}, 0, listening.Status{
			ID: "22", Index: 0, Shuffle: true, Position: 45 * time.Second, Duration: 3 * time.Minute, Volume: 0.6,
		}, 0, "lyrics")
		raw, err := snap.MarshalBounded(0)
		if err != nil {
			t.Fatal(err)
		}
		if err := savePlayerStateRaw(dataDir, raw); err != nil {
			t.Fatal(err)
		}

		// Disabled player backend: remembers and persists without starting audio.
		aDetached := newStatefulTestApp(dataDir)
		aDetached.bindPlayer(&listening.Library{}, nil, false)
		aDetached.view.Player.Available.Set(false)
		target := playerstate.StreamSwitch{Slot: playerstate.SlotLocal, LocalIndex: 2}
		aDetached.view.Player.SwitchStream(target)
		if aDetached.player.session != nil || aDetached.view.Player.PreferredStream() != target || aDetached.view.Player.StreamOverrides()[1] != target {
			t.Fatalf("detached dormant switch: session=%v pref=%+v ov=%+v", aDetached.player.session, aDetached.view.Player.PreferredStream(), aDetached.view.Player.StreamOverrides())
		}
		aDetached.quit()
		persisted, ok := listening.UnmarshalSnapshot(loadPlayerStateRaw(dataDir))
		if !ok || persisted.PreferredStream != target || persisted.Tracks[1].StreamOverride != target {
			t.Fatalf("detached dormant switch did not persist LocalIndex=2: ok=%v snap=%+v", ok, persisted)
		}

		// Changing quality on a paused queue must wait for an explicit resume.
		a := newStatefulTestApp(dataDir)
		a.bindPlayer(&listening.Library{}, nil, false)
		p := a.view.Player
		if a.player.session != nil || p.Current().ID != "22" {
			t.Fatalf("expected dormant restored track 22: session=%v cur=%+v", a.player.session, p.Current())
		}
		nextTarget := playerstate.StreamSwitch{Slot: playerstate.SlotLocal, LocalIndex: 1}
		p.SwitchStream(nextTarget)
		if a.player.session != nil || p.State.Peek().Playing || p.State.Peek().Loading || p.State.Peek().Position != 45*time.Second || p.PreferredStream() != nextTarget || p.StreamOverrides()[1] != nextTarget {
			t.Fatalf("unexpected state after switching quality while paused: session=%v state=%+v", a.player.session != nil, p.State.Peek())
		}
		p.Resume()
		if a.player.session == nil || !p.State.Peek().Loading || p.State.Peek().Position != 45*time.Second ||
			p.PreferredStream() != nextTarget || p.StreamOverrides()[1] != nextTarget {
			t.Fatalf("resume after quality change did not materialize: session=%v st=%+v pref=%+v ov=%+v", a.player.session, p.State.Peek(), p.PreferredStream(), p.StreamOverrides())
		}
		a.quit()
	})

	// 2. Failed session (session == nil, badge still visible) switching stream reopens
	// live playback with the newly chosen Slot+LocalIndex.
	t.Run("failed_session_switch_reopens", func(t *testing.T) {
		a := newStatefulTestApp(t.TempDir())
		a.bindPlayer(&listening.Library{}, nil, false)
		p := a.view.Player
		p.Begin([]listening.Track{{ID: "11", Title: "Song", Duration: 3 * time.Minute}}, listening.Start{Volume: 0.7})
		p.Update(listening.Status{ID: "11", Playing: true, Local: true, Codec: "flac", Position: 32 * time.Second, Duration: 3 * time.Minute, Signal: playerstate.Signal{LocalIndex: 0, BitDepth: 24, SampleRate: 96000}})
		a.failPlayback(context.Canceled)
		if a.player.session != nil || p.State.Peek().Failure != "session" {
			t.Fatalf("expected failed session: session=%v st=%+v", a.player.session, p.State.Peek())
		}
		target := playerstate.StreamSwitch{Slot: playerstate.SlotLocal, LocalIndex: 1}
		p.SwitchStream(target)
		if a.player.session == nil || !p.State.Peek().Loading || p.State.Peek().Position != 32*time.Second || p.PreferredStream() != target {
			t.Fatalf("failed-session switch did not reopen: session=%v st=%+v pref=%+v", a.player.session, p.State.Peek(), p.PreferredStream())
		}
		a.quit()
	})

	// 3. Three local copies on a live session: spinner targets only clicked LocalIndex,
	// failed switch preserves progress & active copy without remembering failed copy,
	// successful retry remembers LocalIndex=2 across session failure + Resume.
	t.Run("three_local_copies_spinner_progress_and_retry", func(t *testing.T) {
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
		p.TrackStreams = func(context.Context, listening.Track) ([]playerstate.TrackStream, error) {
			return []playerstate.TrackStream{
				{Slot: playerstate.SlotLocal, LocalIndex: 0, Codec: "flac", BitDepth: 24, SampleRate: 96000, Quality: "local"},
				{Slot: playerstate.SlotLocal, LocalIndex: 1, Codec: "alac", BitDepth: 16, SampleRate: 44100, Quality: "local"},
				{Slot: playerstate.SlotLocal, LocalIndex: 2, Codec: "aac", BitRate: 256000, Quality: "local"},
			}, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sess := &session{cancel: cancel, done: make(chan struct{}), commands: make(chan listening.Command, 8), volume: make(chan float64, 1)}
		a.player.session = sess
		_ = ctx

		tracks := []listening.Track{{ID: "11", Title: "Song", Duration: 3 * time.Minute}}
		p.Begin(tracks, listening.Start{Volume: 0.7})
		p.Update(listening.Status{
			ID: "11", Playing: true, Local: true, Codec: "flac",
			Position: 45 * time.Second, Duration: 3 * time.Minute, Volume: 0.7,
			Signal: playerstate.Signal{LocalIndex: 0, BitDepth: 24, SampleRate: 96000, Quality: "local"},
		})
		p.Expand()

		tt := ui.NewTester(a.view.View, 1280, 840)
		defer tt.Close()
		tt.SetScale(1)
		tt.Advance(500 * time.Millisecond)
		if err := tt.Click("FLAC 24-bit · 96 kHz"); err != nil {
			t.Fatalf("open quality badge: %v", err)
		}
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			tt.Frame()
			if _, ok := tt.Find("AAC 256 kbps"); ok {
				break
			}
			time.Sleep(time.Millisecond)
		}
		_, ok1 := tt.Find("ALAC 16-bit · 44.1 kHz")
		row2, ok2 := tt.Find("AAC 256 kbps")
		if !ok1 || !ok2 {
			t.Fatalf("missing local copy rows: ok1=%v ok2=%v texts=%v", ok1, ok2, tt.Texts())
		}
		// Click local copy #2; verify command carries LocalIndex=2 and only this copy indicates progress.
		tt.ClickAt(row2.Center())
		tt.Frame()
		var cmd listening.Command
		select {
		case cmd = <-sess.commands:
		default:
			t.Fatal("expected switchStream command")
		}
		if cmd.Action != "switchStream" || cmd.StreamSwitch == nil || cmd.StreamSwitch.Slot != playerstate.SlotLocal || cmd.StreamSwitch.LocalIndex != 2 {
			t.Fatalf("unexpected switch command: %+v", cmd)
		}
		if p.SwitchingStream.Peek() != (playerstate.StreamSwitch{Slot: playerstate.SlotLocal, LocalIndex: 2}) {
			t.Fatalf("switching indicator = %+v, want (local, 2)", p.SwitchingStream.Peek())
		}

		// Switch failure: keeps active copy #0 and progress 47s, clears spinner, does not remember #2.
		a.commitAudioStatus(sess, listening.Status{
			ID: "11", Playing: true, Local: true, Codec: "flac",
			Position: 47 * time.Second, Duration: 3 * time.Minute, Volume: 0.7,
			SwitchID: cmd.SwitchID, SwitchFailure: "play",
			Signal: playerstate.Signal{LocalIndex: 0, BitDepth: 24, SampleRate: 96000, Quality: "local"},
		})
		if p.SwitchingStream.Peek() != (playerstate.StreamSwitch{}) || p.PreferredStream().Slot != "" || p.State.Peek().Position != 47*time.Second || p.State.Peek().Signal.LocalIndex != 0 {
			t.Fatalf("after failed switch: switching=%+v pref=%+v st=%+v", p.SwitchingStream.Peek(), p.PreferredStream(), p.State.Peek())
		}

		// Retry local copy #2 succeeds: remembers LocalIndex=2, preserves 49s, survives failPlayback + Resume.
		p.SwitchStream(playerstate.StreamSwitch{Slot: playerstate.SlotLocal, LocalIndex: 2})
		var cmd2 listening.Command
		select {
		case cmd2 = <-sess.commands:
		default:
			t.Fatal("retry did not issue a stream switch")
		}
		a.commitAudioStatus(sess, listening.Status{
			ID: "11", Playing: true, Local: true, Codec: "aac",
			Position: 49 * time.Second, Duration: 3 * time.Minute, Volume: 0.7,
			SwitchID: cmd2.SwitchID,
			Signal:   playerstate.Signal{LocalIndex: 2, Bitrate: 256000, Quality: "local"},
		})
		want := playerstate.StreamSwitch{Slot: playerstate.SlotLocal, LocalIndex: 2}
		if p.SwitchingStream.Peek() != (playerstate.StreamSwitch{}) || p.PreferredStream() != want || p.StreamOverrides()[0] != want || p.State.Peek().Position != 49*time.Second {
			t.Fatalf("after successful retry: switching=%+v pref=%+v ov=%+v st=%+v", p.SwitchingStream.Peek(), p.PreferredStream(), p.StreamOverrides(), p.State.Peek())
		}
		a.failPlayback(context.Canceled)
		p.Resume()
		if a.player.session == nil || p.PreferredStream() != want || p.StreamOverrides()[0] != want {
			t.Fatalf("retry after session exit lost LocalIndex=2: session=%v pref=%+v ov=%+v", a.player.session, p.PreferredStream(), p.StreamOverrides())
		}
		a.quit()
	})
}
