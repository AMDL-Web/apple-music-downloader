//go:build !js

package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	appui "amdl/apps/desktop/internal/ui"
)

func TestQueueClickPrecedesDecoderAndRetiresWithPage(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := &App{view: &appui.App{}, log: slog.New(slog.DiscardHandler)}
	a.initPlayer()
	p := a.view.Player
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &session{cancel: cancel, commands: make(chan listening.Command, 2), done: make(chan struct{})}
	a.player.session, a.player.lastDone = s, s.done
	tracks := []listening.Track{{ID: "1", Cover: "a"}, {ID: "2", Cover: "b"}, {ID: "1", Cover: "c"}}
	p.Begin(tracks, listening.Start{})
	old := listening.Status{ID: "1", Playing: true, Position: time.Minute}
	p.Update(old)
	for _, i := range []int{1, 2} {
		p.Send("playAt", float64(i))
		if !p.Current().Equal(tracks[i]) || !p.State.Peek().Loading || p.State.Peek().Position != 0 {
			t.Fatalf("waiting for the decoder to select occurrence %d: %+v", i, p.Current())
		}
	}
	p.Update(old)
	if !p.Current().Equal(tracks[2]) {
		t.Fatal("a queued tick restored the previous occurrence")
	}
	first, last := <-s.commands, <-s.commands
	p.Update(listening.Status{SelectionID: first.SelectionID, ID: "2", Index: 1, Playing: true})
	if !p.Current().Equal(tracks[2]) {
		t.Fatal("a superseded jump's reply replaced the last click")
	}
	p.Update(listening.Status{SelectionID: last.SelectionID, ID: "1", Index: 2, Playing: true, Repeat: 2})
	if p.State.Peek().Loading || !p.Playing() {
		t.Fatal("the selected occurrence did not accept its own decoder result")
	}
	a.mediaCommand(mygo.MediaNext, 0)
	if !p.Current().Equal(tracks[0]) {
		t.Fatal("media next did not immediately wrap to the first occurrence")
	}
	a.mediaCommand(mygo.MediaPrevious, 0)
	if !p.Current().Equal(tracks[2]) {
		t.Fatal("media previous did not immediately wrap back")
	}
	p.Send("playAt", 1)
	if !p.Current().Equal(tracks[2]) {
		t.Fatal("a rejected jump changed the cover while the command queue was full")
	}
	if _, err := p.PreparePage(); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil || a.player.session != nil || a.player.lastDone != s.done {
		t.Fatal("page read must cancel and unbind the old session, retaining only its teardown barrier")
	}
}

func TestSeekReleaseKeepsActivationOrCancelsWhenBusy(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := &App{view: &appui.App{}, log: slog.New(slog.DiscardHandler)}
	a.initPlayer()
	p := a.view.Player
	s := &session{commands: make(chan listening.Command, 1)}
	a.player.session = s
	var hints []time.Duration
	target := &playerstate.SeekTarget{Token: 7, Prepare: func(pos time.Duration) {
		hints = append(hints, pos)
	}}
	p.Update(listening.Status{ID: "1", Duration: time.Minute, SeekTarget: target})
	p.Send("seek", 12)
	if len(hints) != 0 || len(s.commands) != 1 {
		t.Fatal("accepted seek canceled its own hint or missed the transport queue")
	}
	p.Send("seek", 20)
	if cmd := <-s.commands; cmd.SeekToken != 7 || cmd.Value != 12 || len(hints) != 1 || hints[0] >= 0 {
		t.Fatalf("busy queue must keep the first seek and withdraw the second hint: cmd=%+v hints=%v", cmd, hints)
	}
}

func TestNewPlaybackReplacesAudioBeforeWaitingForTeardown(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := &App{view: &appui.App{}, headless: newHeadlessLoop(1, 1, 1), log: slog.New(slog.DiscardHandler)}
	a.initPlayer()
	a.bindPlayer(&listening.Library{}, nil, false)
	p := a.view.Player
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	old := &session{cancel: cancel, done: make(chan struct{})}
	a.player.session, a.player.lastDone = old, old.done
	p.Begin([]listening.Track{{ID: "1", Cover: "old"}}, listening.Start{})
	p.Update(listening.Status{ID: "1", Playing: true, Position: time.Minute})
	for _, cover := range []string{"second", "third"} {
		p.Play([]listening.Track{{ID: "2", Cover: cover}}, listening.Start{})
		if ctx.Err() == nil || p.Current().Cover != cover || !p.State.Peek().Loading || p.State.Peek().Position != 0 {
			t.Errorf("new selection waited behind teardown: %+v", p.Current())
		}
	}
	p.Send("stop", 0)
	close(old.done)
	select {
	case <-a.player.lastDone:
	case <-time.After(2 * time.Second):
		t.Fatal("superseded starts did not retire")
	}
	if p.Current().ID != "" || len(a.headless.queue) != 0 {
		t.Fatal("stopped start published after teardown")
	}
}

func TestPlayerRetryAfterSessionExit(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := &App{view: &appui.App{}, headless: newHeadlessLoop(1, 1, 1), log: slog.New(slog.DiscardHandler)}
	a.setPlayerVolume(.42)
	a.initPlayer()
	// The library lost its backend before Play could acquire it. Use the
	// real Play return path, but dispatch its UI callback under test control.
	a.bindPlayer(&listening.Library{}, nil, false)
	p := a.view.Player
	awaitExit := func() func() {
		t.Helper()
		select {
		case <-a.player.lastDone:
		case <-time.After(2 * time.Second):
			t.Fatal("session did not exit")
		}
		select {
		case task := <-a.headless.queue:
			return task.fn
		default:
			t.Fatal("no exit notification")
			return nil
		}
	}
	tracks := []listening.Track{{ID: "11", Entry: "a"}, {ID: "11", Entry: "b"}, {ID: "22"}}
	p.Play(tracks, listening.Start{Index: 1})
	p.SwitchStream(playerstate.StreamSwitch{Slot: playerstate.SlotHiRes})
	p.Inspect("inspect")
	first := a.player.session
	report := awaitExit()
	report()
	if a.player.session != nil || p.State.Peek().Failure == "" || p.SwitchingStream.Peek().Slot != "" || p.Inspecting.Peek() {
		t.Fatal("failed session left live controls or a pending operation")
	}
	p.Resume()
	if a.player.session == nil || a.player.session == first || !p.State.Peek().Loading ||
		!p.Current().Equal(tracks[1]) || !p.HasNext() || p.State.Peek().Volume != .42 {
		t.Fatalf("retry did not reopen the selected occurrence: %+v", p.State.Peek())
	}
	late := awaitExit()
	p.Send("stop", 0)
	late()
	if p.State.Peek().Failure != "" || p.Current().ID != "" {
		t.Fatal("stale session exit revived a stopped queue")
	}
}

// This test publishes to the process-wide Now Playing module.
func TestNowPlayingLastTrackGainsNextWithoutMoving(t *testing.T) {
	defer mygo.NowPlaying.Clear()
	ui.TakeTurn(t)
	p := appui.NewPlayback()
	a := &App{view: &appui.App{Player: p}, log: slog.New(slog.DiscardHandler)}
	p.Begin([]listening.Track{{ID: "1", Title: "One"}, {ID: "2", Title: "Two"}}, listening.Start{Index: 1})
	st := listening.Status{ID: "2", Index: 1, Duration: time.Minute, Playing: true}
	before := p.State.Peek()
	p.Update(st)
	a.updateMedia(before, st)
	if info, ok := mygo.NowPlaying.Info(); !ok || info.Commands&mygo.MediaNext != 0 {
		t.Fatal("next must be disabled on the last track")
	}
	before = st
	st.Repeat = 2
	p.Update(st)
	a.updateMedia(before, st)
	if info, ok := mygo.NowPlaying.Info(); !ok || info.Commands&mygo.MediaNext == 0 {
		t.Fatal("repeat all did not enable the system Next command")
	}
}

func TestPlaybackCommandsSurviveDiagnosticsExport(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	path := filepath.Join(t.TempDir(), "desktop.jsonl")
	logs := newClientLogging(path)
	a := &App{clientLogs: logs, log: logs.Logger, view: &appui.App{Player: appui.NewPlayback()}}
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.player.session = &session{commands: make(chan listening.Command, 8), volume: make(chan float64, 1), cancel: cancel}
	a.view.Player.Send = a.sendPlayer
	a.view.Player.Begin([]listening.Track{{ID: "123456789", Title: "Private title", Cover: "https://invalid.example/private"}}, listening.Start{})
	st := listening.Status{ID: "123456789", Playing: true, Codec: "https://invalid.example/private"}
	a.logPlayback(listening.Status{}, st)
	next := st
	next.Position = time.Second
	a.logPlayback(st, next)
	a.mediaCommand(mygo.MediaPause, 0)
	a.mediaCommand(mygo.MediaNext, 0)
	a.mediaCommand(mygo.MediaSeek, 12*time.Second)
	a.sendPlayer("volume", .43)
	st.Failure = "/private/untrusted"
	a.logPlayback(next, st)
	a.sendPlayer("stop", 0)
	if err := logs.Close(); err != nil {
		t.Fatal(err)
	}
	a.clientLogs = newClientLogging(path)
	defer a.clientLogs.Close()
	raw, err := buildLocalFallbackZip("", a.formatDesktopLog(""), "", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	trace := readZipEntries(t, raw)["desktop.log"]
	for _, action := range []string{"pause", "seek", "next", "stop", "player remote", "player volume", "failed", "unknown"} {
		if !strings.Contains(trace, action) {
			t.Errorf("missing %s after restart and export: %s", action, trace)
		}
	}
	if strings.Count(trace, "player state") != 2 {
		t.Errorf("expected two transitions, no progress ticks: %s", trace)
	}
	for _, private := range []string{"123456789", "Private title", "invalid.example", "untrusted"} {
		if strings.Contains(trace, private) {
			t.Fatalf("private player data in export: %s", trace)
		}
	}
}

func TestPlaybackLogDistinguishesBufferingAndSanitizesFormat(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	logs := newClientLogging("")
	defer logs.Close()
	a := &App{clientLogs: logs, log: logs.Logger}

	opening := listening.Status{ID: "987654321", Loading: true}
	playing := listening.Status{
		ID: "987654321", Playing: true, Codec: "alac", Buffered: 0.12,
		Signal: playerstate.Signal{Quality: "hires", Fallback: "unavailable", SampleRate: 96000, BitDepth: 24, Cached: false},
	}
	starved := playing
	starved.Loading = true
	starved.Starved = true
	starved.Signal.Quality = "https://secret.example/bad"
	starved.Signal.Fallback = "secret-reason"
	spatialFail := listening.Status{ID: "987654321", Failure: "play", FailureDetail: "spatial_invalid"}
	untrustedFail := listening.Status{ID: "987654321", Failure: "device", FailureDetail: "/private/leak"}

	a.logPlayback(listening.Status{}, opening)
	a.logPlayback(opening, playing)
	a.logPlayback(playing, starved)
	a.logPlayback(starved, spatialFail)
	a.logPlayback(spatialFail, untrustedFail)

	trace := a.formatDesktopLog("")
	for _, want := range []string{
		"state=loading",
		"state=playing",
		"state=buffering",
		"quality=hires",
		"fallback=unavailable",
		"sample_rate=96000",
		"bit_depth=24",
		"buffered_pct=12",
		"quality=other",
		"fallback=other",
		"detail=spatial_invalid",
		"reason=play",
		"detail=other",
		"reason=device",
	} {
		if !strings.Contains(trace, want) {
			t.Errorf("missing %q in desktop.log:\n%s", want, trace)
		}
	}
	for _, secret := range []string{"987654321", "secret.example", "secret-reason", "/private/leak"} {
		if strings.Contains(trace, secret) {
			t.Fatalf("leaked %q in desktop.log:\n%s", secret, trace)
		}
	}
}

func TestPlayerVolumeDragCannotStarveTransport(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	logs := newClientLogging(filepath.Join(t.TempDir(), "desktop.jsonl"))
	defer logs.Close()
	p := appui.NewPlayback()
	a := &App{view: &appui.App{Player: p}, log: logs.Logger}
	s := &session{commands: make(chan listening.Command, 1), volume: make(chan float64, 1), preferences: make(chan playerstate.AudioPreferences, 1)}
	a.player.session = s
	p.Begin([]listening.Track{{ID: "1"}}, listening.Start{})
	for i := range 101 {
		a.sendPlayer("volume", float64(i)/100)
		a.configurePlayer(playerstate.AudioPreferences{SoundCheck: i == 100})
		if i == 50 {
			a.mediaCommand(mygo.MediaNext, 0)
		}
	}
	select {
	case c := <-s.commands:
		if c.Action != "next" {
			t.Fatalf("drag displaced Next with %v", c)
		}
	default:
		t.Fatal("lost Next")
	}
	select {
	case got := <-s.preferences:
		if !got.SoundCheck {
			t.Error("sent an obsolete configuration after a burst of edits")
		}
	default:
		t.Fatal("lost the last configuration")
	}
	select {
	case got := <-s.volume:
		if got != 1 {
			t.Errorf("last level %v", got)
		}
	default:
		t.Fatal("lost the last volume")
	}
}

// This test publishes to the process-wide Now Playing module.
func TestRemoteToggleDuringLoad(t *testing.T) {
	defer mygo.NowPlaying.Clear()
	ui.TakeTurn(t)
	logs := newClientLogging(filepath.Join(t.TempDir(), "desktop.jsonl"))
	defer logs.Close()
	p := appui.NewPlayback()
	a := &App{view: &appui.App{Player: p}, log: logs.Logger}
	a.player.session = &session{commands: make(chan listening.Command, 2)}
	a.player.off = mygo.NowPlaying.OnCommand(a.mediaCommand)
	defer a.player.off()
	p.Send = a.sendPlayer
	p.Begin([]listening.Track{{ID: "1", Title: "First", Duration: time.Minute}, {ID: "2"}}, listening.Start{})
	a.updateMedia(listening.Status{}, p.State.Peek())
	check := func(want mygo.PlaybackState) {
		t.Helper()
		info, ok := mygo.NowPlaying.Info()
		if !ok || info.State != want || info.Duration != time.Minute || info.Commands&mygo.MediaNext == 0 {
			t.Fatalf("Now Playing while loading = %+v, want state %v with duration and Next", info, want)
		}
	}
	check(mygo.PlaybackPlaying)
	a.mediaCommand(mygo.MediaPause, 0)
	check(mygo.PlaybackPaused)
	a.mediaCommand(mygo.MediaPlay, 0)
	check(mygo.PlaybackPlaying)
}

func TestBrowserMediaArtworkURLs(t *testing.T) {
	t.Parallel()
	tmpl := "https://is1-ssl.mzstatic.com/image/thumb/Music221/v4/aa/bb/cover.jpg/{w}x{h}bb.jpg"
	got := browserMediaArtwork(tmpl)
	want := []mediaArtworkItem{
		{Src: "https://is1-ssl.mzstatic.com/image/thumb/Music221/v4/aa/bb/cover.jpg/256x256bb.jpg", Sizes: "256x256", Type: "image/jpeg"},
		{Src: "https://is1-ssl.mzstatic.com/image/thumb/Music221/v4/aa/bb/cover.jpg/512x512bb.jpg", Sizes: "512x512", Type: "image/jpeg"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("template artwork = %+v, want %+v", got, want)
	}

	fixed := "https://is1-ssl.mzstatic.com/image/thumb/cover.png?l=zh-Hans"
	if got := browserMediaArtwork(fixed); !slices.Equal(got, []mediaArtworkItem{{Src: fixed, Type: "image/png"}}) {
		t.Fatalf("fixed artwork = %+v", got)
	}

	for _, bad := range []string{"", "blob:https://demo.amdl.dev/123", "/local/cover.jpg", "data:image/png;base64,AAAA"} {
		if got := browserMediaArtwork(bad); len(got) != 0 {
			t.Errorf("browserMediaArtwork(%q) = %+v, want nil", bad, got)
		}
	}
}

type staticTransport struct{ body []byte }

func (s staticTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
		Body:       io.NopCloser(bytes.NewReader(s.body)),
	}, nil
}

// This test publishes to the process-wide Now Playing module.
func TestNowPlayingIncludesArtworkBytes(t *testing.T) {
	defer mygo.NowPlaying.Clear()
	ui.TakeTurn(t)
	jpegStub := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0xff, 0xd9}
	cover := "https://is1-ssl.mzstatic.com/image/thumb/Music/cover/{w}x{h}bb.jpg"
	art := artwork.NewWith(func(fn func()) { fn() }, staticTransport{body: jpegStub})
	if _, err := art.FetchBytes(t.Context(), cover, 256); err != nil {
		t.Fatal(err)
	}
	p := appui.NewPlayback()
	a := &App{view: &appui.App{Player: p, Art: art}, log: slog.New(slog.DiscardHandler)}
	p.Begin([]listening.Track{{ID: "1", Title: "Hitoshizuku", Artist: "MyGO!!!!!", Album: "Meisekiha", Cover: cover, Duration: 3 * time.Minute}}, listening.Start{})
	a.updateMedia(listening.Status{}, p.State.Peek())
	info, ok := mygo.NowPlaying.Info()
	if !ok {
		t.Fatal("NowPlaying not active")
	}
	if !bytes.Equal(info.Artwork, jpegStub) {
		t.Fatalf("NowPlaying.Artwork = %x, want %x", info.Artwork, jpegStub)
	}
}
