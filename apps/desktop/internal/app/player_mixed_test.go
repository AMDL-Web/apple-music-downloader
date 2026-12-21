//go:build !js

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/queue"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/listening"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/client"
	"amdl/internal/playerrpc"
)

// This test publishes to the process-wide Now Playing module.
func TestMixedQueueHeartbeatsDoNotSpamMediaAndIncludeArtwork(t *testing.T) {
	defer mygo.NowPlaying.Clear()
	ui.TakeTurn(t)

	jpegStub := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0xff, 0xd9}
	cover := "https://is1-ssl.mzstatic.com/image/thumb/Video/cover/{w}x{h}bb.jpg"
	art := artwork.NewWith(func(fn func()) { fn() }, staticTransport{body: jpegStub})
	if _, err := art.FetchBytes(t.Context(), cover, 256); err != nil {
		t.Fatal(err)
	}

	tracks := []listening.Track{
		{ID: "101", Title: "Song One", Artist: "Artist", Cover: cover, Duration: 3 * time.Minute},
		{ID: "202", Title: "MV Two", Artist: "Artist", Cover: cover, Duration: 4 * time.Minute, IsVideo: true},
	}
	a := &App{
		view:     &appui.App{Art: art},
		headless: newHeadlessLoop(1, 1, 1),
		log:      slog.New(slog.DiscardHandler),
	}
	a.initPlayer()
	p := a.view.Player
	a.player.off = func() {}
	defer func() { a.player.off = nil }()

	mq := &mixedQueue{
		tracks:       tracks,
		order:        queue.Order{Order: []int{0, 1}, Repeat: queue.RepeatOff},
		displayIndex: 1,
	}
	a.player.mixed = mq
	p.Begin(tracks, listening.Start{Index: 1, Order: []int{0, 1}, Volume: 0.65})

	// Initial playing status updates Now Playing once and includes artwork bytes.
	a.pushMixedStatus(mq, listening.Status{
		ID: "202", Index: 1, Playing: true, Loading: false,
		Position: 100 * time.Millisecond, Duration: 4 * time.Minute, Volume: 0.65,
	})
	if a.player.mediaUpdates != 1 {
		t.Fatalf("initial mediaUpdates = %d, want 1", a.player.mediaUpdates)
	}
	info, ok := mygo.NowPlaying.Info()
	if !ok || !bytes.Equal(info.Artwork, jpegStub) {
		t.Fatalf("NowPlaying artwork missing on mixed/MV status: ok=%v art=%x", ok, info.Artwork)
	}

	// 20 consecutive 50ms heartbeats (total +1s in 50ms steps) must not spam Now Playing.
	for i := 1; i <= 20; i++ {
		a.pushMixedStatus(mq, listening.Status{
			ID: "202", Index: 1, Playing: true, Loading: false,
			Position: time.Duration(100+i*50) * time.Millisecond, Duration: 4 * time.Minute, Volume: 0.65,
		})
	}
	if a.player.mediaUpdates != 1 {
		t.Fatalf("heartbeats spammed Now Playing: mediaUpdates = %d, want 1", a.player.mediaUpdates)
	}

	// A real order change (shuffle) emits Order once, then subsequent ticks stay silent.
	a.handleMixedCommand("shuffle", 1)
	afterShuffle := a.player.mediaUpdates
	if afterShuffle != 2 {
		t.Fatalf("shuffle did not emit one media update: mediaUpdates = %d, want 2", afterShuffle)
	}
	curIdx := mq.displayIndex
	for i := 1; i <= 10; i++ {
		a.pushMixedStatus(mq, listening.Status{
			ID: "202", Index: curIdx, Playing: true, Loading: false,
			Shuffle: true, Position: time.Duration(1100+i*50) * time.Millisecond,
			Duration: 4 * time.Minute, Volume: 0.65,
		})
	}
	if a.player.mediaUpdates != afterShuffle {
		t.Fatalf("post-shuffle heartbeats spammed Now Playing: mediaUpdates = %d, want %d", a.player.mediaUpdates, afterShuffle)
	}
}

func TestMixedQueueAndMVPersistAndResumeAcrossRestart(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	tracks := []listening.Track{
		{Entry: "e0", ID: "101", Title: "Song One", Artist: "Art", Duration: 3 * time.Minute, Storefront: "jp"},
		{Entry: "e1", ID: "202", Title: "MV Two", Artist: "Art", Duration: 4 * time.Minute, Storefront: "jp", IsVideo: true},
		{Entry: "e2", ID: "303", Title: "Song Three", Artist: "Art", Duration: 5 * time.Minute, Storefront: "jp"},
	}

	// Session 1: active MV inside a shuffled mixed queue, seek to 62s, set volume, quit.
	a1 := newStatefulTestApp(dataDir)
	a1.bindPlayer(&listening.Library{}, nil, false)
	p1 := a1.view.Player
	mq1 := &mixedQueue{
		tracks:       tracks,
		order:        queue.Order{Order: []int{2, 1, 0}, Shuffle: true, Repeat: queue.RepeatAll},
		displayIndex: 1,
	}
	ctx1, cancel1 := context.WithCancel(t.Context())
	defer cancel1()
	vs1 := &videoSession{
		ctx:          ctx1,
		cancel:       cancel1,
		track:        tracks[1],
		displayIndex: 1,
		wantPlaying:  true,
		pendingSeek:  48 * time.Second,
	}
	a1.player.mixed = mq1
	a1.player.video = vs1
	p1.Begin(tracks, listening.Start{
		Index: 1, Order: []int{2, 1, 0}, Shuffle: true, Repeat: queue.RepeatAll, Volume: 0.65, Position: 48 * time.Second,
	})
	a1.pushVideoStatus(vs1, mq1)
	a1.sendPlayer("seek", 62)
	a1.sendPlayer("volume", 0.42)
	a1.quit()

	// Session 2: cold restart must restore the MV queue dormant at 62s with order [2 1 0] and volume 0.42.
	a2 := newStatefulTestApp(dataDir)
	a2.disconnectPlayer()
	a2.bindPlayer(&listening.Library{}, nil, false)
	p2 := a2.view.Player
	if a2.hasActivePlayerSession() {
		t.Fatal("cold restart must stay dormant without starting playback")
	}
	st := p2.State.Peek()
	if !p2.Current().IsVideo || p2.Current().ID != "202" || st.Index != 1 ||
		st.Position != 62*time.Second || st.Volume != 0.42 || !st.Shuffle || st.Repeat != queue.RepeatAll {
		t.Fatalf("restored MV dormant state = track:%+v status:%+v", p2.Current(), st)
	}
	if gotOrder := p2.Snapshot(0.42).Order; !slices.Equal(gotOrder, []int{2, 1, 0}) {
		t.Fatalf("restored MV shuffle order = %v, want [2 1 0]", gotOrder)
	}

	// Resuming materializes the mixed queue preserving order and pending seek position.
	p2.Resume()
	if a2.player.mixed == nil || a2.player.video == nil {
		t.Fatalf("Resume on dormant MV did not start mixed video session: mixed=%v video=%v", a2.player.mixed, a2.player.video)
	}
	if !slices.Equal(a2.player.mixed.order.Order, []int{2, 1, 0}) || a2.player.mixed.displayIndex != 1 {
		t.Fatalf("materialized mixed order = %v idx=%d, want [2 1 0] idx=1", a2.player.mixed.order.Order, a2.player.mixed.displayIndex)
	}
	if a2.player.video.pendingSeek != 62*time.Second || p2.State.Peek().Position != 62*time.Second {
		t.Fatalf("materialized MV lost saved resume position: pendingSeek=%v statePos=%v", a2.player.video.pendingSeek, p2.State.Peek().Position)
	}
	a2.quit()
}

func TestVideoVolumePersistsOnNativeAndDoesNotDoubleFireWhileLoading(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	a := newStatefulTestApp(dataDir)
	a.bindPlayer(&listening.Library{}, nil, false)
	p := a.view.Player
	track := listening.Track{ID: "42", Title: "Loading MV", Duration: 3 * time.Minute, IsVideo: true}
	p.Begin([]listening.Track{track}, listening.Start{Index: 0, Volume: 0.65})
	mq := &mixedQueue{tracks: []listening.Track{track}, order: queue.Order{Order: []int{0}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Video session is still resolving (player == nil).
	vs := &videoSession{ctx: ctx, cancel: cancel, track: track, displayIndex: 0, wantPlaying: true}
	a.player.mixed = mq
	a.player.video = vs

	// Verify volume updates once via handleVideoCommand without double-firing
	// into sendPlayer's audio/dormant fallback while loading.
	a.player.session = &session{volume: make(chan float64, 1)}
	a.sendPlayer("volume", 0.37)

	// Audio session channel must NOT receive a second volume write.
	select {
	case v := <-a.player.session.volume:
		t.Fatalf("loading video volume double-fired into audio session volume channel: %v", v)
	default:
	}
	if got := a.playerVolume(); got != 0.37 {
		t.Fatalf("playerVolume = %v, want 0.37", got)
	}
	if got := p.State.Peek().Volume; got != 0.37 {
		t.Fatalf("UI state volume = %v, want 0.37", got)
	}
	a.player.session = nil
	a.quit()

	// Verify volume persisted to player_state.json on native desktop.
	raw := loadPlayerStateRaw(dataDir)
	snap, ok := listening.UnmarshalSnapshot(raw)
	if !ok || snap.Volume == nil || *snap.Volume != 0.37 {
		t.Fatalf("persisted snapshot volume = ok:%v vol:%v, want 0.37", ok, snap.Volume)
	}
}

func TestExpandMVSkipsDormantLyricsRequest(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dataDir := t.TempDir()

	var lyricsCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&call)
		if call.Method == string(playerrpc.Lyrics) {
			lyricsCalls.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(playerrpc.Reply[[]listening.Line]{
			Method: string(playerrpc.Lyrics),
			Result: []listening.Line{{Text: "Should not load"}},
		})
	}))
	defer srv.Close()

	snap := listening.BuildSnapshot(
		[]listening.Track{{ID: "909", Title: "Music Video", Storefront: "jp", IsVideo: true}},
		[]int{0}, 0,
		listening.Status{ID: "909", Position: 10 * time.Second, Volume: 0.65}, 0, "lyrics",
	)
	raw, err := snap.MarshalBounded(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePlayerStateRaw(dataDir, raw); err != nil {
		t.Fatal(err)
	}

	c, err := client.NewWith(srv.URL, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	a := newStatefulTestApp(dataDir)
	a.attachRemotePlayer(c, true)
	p := a.view.Player

	// 1. Expanding a restored dormant MV must not request lyrics.
	p.OnExpand()
	// 2. Expanding a live playing MV (where a.player.session == nil) must not request lyrics.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.player.video = &videoSession{ctx: ctx, cancel: cancel, track: p.Current()}
	p.OnExpand()

	time.Sleep(50 * time.Millisecond)
	if got := lyricsCalls.Load(); got != 0 {
		t.Fatalf("expanding MV sent %d lyrics requests, want 0", got)
	}
	a.player.video = nil
	a.quit()
}

func TestMixedQueueAudioPreviousOver3SecondsRestartsTrackAndKeepsAudioRun(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	tracks := []listening.Track{
		{ID: "101", Title: "Song 1", Duration: 3 * time.Minute},
		{ID: "202", Title: "Song 2", Duration: 3 * time.Minute},
		{ID: "303", Title: "MV 3", Duration: 4 * time.Minute, IsVideo: true},
		{ID: "404", Title: "Song 4", Duration: 3 * time.Minute},
		{ID: "505", Title: "Song 5", Duration: 3 * time.Minute},
	}
	mq := &mixedQueue{
		tracks:        tracks,
		order:         queue.Order{Order: []int{0, 1, 2, 3, 4}, Repeat: queue.RepeatOff},
		displayIndex:  1,
		audioRunStart: 0,
		audioRunEnd:   2,
	}

	// Verify contiguous audio run bounds around the MV boundary.
	if s, e := mq.audioRunBounds(0); s != 0 || e != 2 {
		t.Fatalf("audioRunBounds(0) = (%d, %d), want (0, 2)", s, e)
	}
	if s, e := mq.audioRunBounds(2); s != 0 || e != 0 {
		t.Fatalf("audioRunBounds(2/MV) = (%d, %d), want (0, 0)", s, e)
	}
	if s, e := mq.audioRunBounds(3); s != 3 || e != 5 {
		t.Fatalf("audioRunBounds(3) = (%d, %d), want (3, 5)", s, e)
	}

	a := &App{
		view:     &appui.App{},
		headless: newHeadlessLoop(1, 1, 1),
		log:      slog.New(slog.DiscardHandler),
	}
	a.initPlayer()
	p := a.view.Player
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &session{cancel: cancel, commands: make(chan listening.Command, 8), done: make(chan struct{})}
	a.player.session = s
	a.player.mixed = mq

	p.Begin(tracks, listening.Start{Index: 1, Order: []int{0, 1, 2, 3, 4}})
	p.Update(listening.Status{ID: "202", Index: 1, Playing: true, Position: 10 * time.Second, Duration: 3 * time.Minute})

	// Playing > 3s: Previous seeks back to 0 of the current song instead of skipping to index 0.
	a.sendPlayer("previous", 0)
	select {
	case cmd := <-s.commands:
		if cmd.Action != "seek" || cmd.Value != 0 {
			t.Fatalf("previous >3s command = %+v, want seek 0", cmd)
		}
	default:
		t.Fatal("previous >3s did not send seek 0 to active audio session")
	}
	if mq.displayIndex != 1 {
		t.Fatalf("previous >3s changed displayIndex to %d, want 1", mq.displayIndex)
	}

	// Playing <= 3s: Previous jumps to index 0 inside the active audio run without restarting the session.
	p.Update(listening.Status{ID: "202", Index: 1, Playing: true, Position: 1500 * time.Millisecond, Duration: 3 * time.Minute})
	a.sendPlayer("previous", 0)
	select {
	case cmd := <-s.commands:
		if cmd.Action != "playAt" || cmd.Value != 0 || cmd.SelectionID == 0 {
			t.Fatalf("previous <=3s in-run command = %+v, want playAt 0 with SelectionID", cmd)
		}
	default:
		t.Fatal("previous <=3s did not jump within active audio run")
	}
	if a.player.session != s || mq.displayIndex != 0 {
		t.Fatalf("previous <=3s restarted session or wrong index: sameSession=%v idx=%d", a.player.session == s, mq.displayIndex)
	}

	// At index 0 with RepeatOff and <= 3s: Previous seeks back to 0.
	p.Update(listening.Status{SelectionID: p.State.Peek().SelectionID, ID: "101", Index: 0, Playing: true, Position: time.Second, Duration: 3 * time.Minute})
	a.sendPlayer("previous", 0)
	select {
	case cmd := <-s.commands:
		if cmd.Action != "seek" || cmd.Value != 0 {
			t.Fatalf("previous at index 0 command = %+v, want seek 0", cmd)
		}
	default:
		t.Fatal("previous at index 0 did not send seek 0")
	}

	// Toggling shuffle mid-audio-run marks the run invalidated without killing the live audio session.
	a.sendPlayer("shuffle", 1)
	if a.player.session != s || !mq.audioRunInvalidated {
		t.Fatalf("shuffle invalidated audio run: sameSession=%v invalidated=%v", a.player.session == s, mq.audioRunInvalidated)
	}
}
