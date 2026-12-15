//go:build !js

package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestPlaybackRequiresComponentAndOwnedLibrary(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, albums := searchApp(t)
	p := NewPlayback(false)
	a.Player = p
	var queue []listening.Track
	p.Play = func(tracks []listening.Track, index int) {
		queue = tracks
		p.Begin(tracks, listening.Start{Index: index})
	}
	var command listening.Command
	p.Send = func(action string, value float64) {
		command = listening.Command{Action: action, Value: value}
	}
	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	a.OpenAlbum(albums[0])
	page := &a.Store.Search.Album
	page.Status = store.SearchReady
	page.Album = client.Album{ID: albums[0].ID, Title: albums[0].Name, TrackCount: 3, DiscCount: 1, Tracks: []client.AlbumTrack{
		{ID: "101", TrackNumber: 1, DiscNumber: 1, Name: "First track"},
		{ID: "i.library", TrackNumber: 2, DiscNumber: 1, Name: "Not in the catalog"},
		{ID: "102", TrackNumber: 3, DiscNumber: 1, Name: "Second track"},
	}}
	a.Sync()
	for range 45 {
		tt.Frame()
	}
	r, ok := tt.Find("First track")
	if !ok {
		t.Fatalf("missing album: %v", tt.Texts())
	}
	tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	for _, state := range []struct{ installed, available bool }{{false, true}, {true, false}, {true, true}} {
		p.Installed.Set(state.installed)
		p.Available.Set(state.available)
		tt.Frame()
		if _, ok := tt.Find(locales.PlayerPlay()); ok != (state.installed && state.available) {
			t.Fatalf("play visible=%v for %+v", ok, state)
		}
		if after, ok := tt.Find("First track"); !ok || after != r {
			t.Fatalf("adding the control shifted the title: %v -> %v", r, after)
		}
	}
	if err := tt.Click(locales.PlayerPlay()); err != nil {
		t.Fatal(err)
	}
	if len(queue) != 2 || queue[0].ID != "101" || queue[1].ID != "102" {
		t.Fatalf("album queue: %v", queue)
	}
	p.Update(listening.Status{ID: "101", Playing: true, Duration: 100 * time.Second})
	tt.Frame()
	if err := tt.Click(locales.PlayerPause()); err != nil || command.Action != "pause" {
		t.Fatalf("pause: %v, %v", command, err)
	}
	seek, ok := tt.Find(locales.PlayerSeek())
	if !ok {
		t.Fatal("missing timeline")
	}
	tt.ClickAt(ui.Point{X: seek.X + seek.W/2, Y: seek.Y + seek.H/2})
	if command.Action != "seek" || command.Value < 49 || command.Value > 51 {
		t.Fatalf("seek halfway: %v", command)
	}
	if err := tt.Click(locales.PlayerQueue()); err != nil || !p.expanded.Peek() {
		t.Fatalf("open queue: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	if p.expanded.Peek() || a.Screen != ScreenAlbum {
		t.Fatal("Escape should collapse, not leave the album")
	}
	p.Clear()
	tt.Frame()
	if _, ok := tt.Find(locales.PlayerSeek()); ok {
		t.Fatal("timeline survived stop")
	}
	a.playAlbum(2)
	if len(queue) != 2 || p.Current().ID != "102" || p.State.Peek().Index != 1 {
		t.Fatalf("starting after an unavailable track lost the beginning: %v, %+v", queue, p.State.Peek())
	}
}

// Starting a song from the last visible row used to push that very row out
// of the viewport. The connection and any active download must stay put too.
func TestPlaybackPreservesBrowserGeometry(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	a.Store.Server.Accounts = []client.Account{{Enabled: true, AppleLibrary: true}}
	a.Store.Upgrades.Tools = []client.UpgradeTool{{State: client.UpgradeStateRunning}}
	a.Updater = &updater.Updater{State: updater.PhaseReadyToRestart, Installed: "2.5.4"}
	p := NewPlayback(true)
	a.Player = p
	p.Available.Set(true)
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
		Downloads:    []domain.Job{{ID: "j", Title: "Still downloading", Type: "album", Status: domain.JobRunning, TotalItems: 2}},
	})
	tt := stillTester(a.View, 1280, 560)
	defer tt.Close()
	tt.Frame()
	tt.Advance(sidebarSlide)
	find := func(label string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing %q", label)
		}
		return r
	}
	bounds := a.sig.mainSize.Peek()
	server, job := find(locales.SidebarConnectionSettings()), find(locales.SidebarDownloadingNow())
	p.Begin([]listening.Track{{ID: "101", Title: "Track"}}, listening.Start{})
	tt.Frame()
	dock, settings := find(locales.PlayerNow()), find(locales.NavSettings())
	if dock.X+dock.W > sidebarWidth || dock.Y+dock.H > job.Y || dock.Y < settings.Y+settings.H {
		t.Errorf("mini player outside the free space in the sidebar: %v, download %v", dock, job)
	}
	for _, st := range []listening.Status{
		{ID: "101", Playing: true, Duration: time.Minute}, {ID: "101", Failure: "account"}, {ID: "101", Duration: time.Minute},
	} {
		p.Update(st)
		tt.Frame()
		if got := a.sig.mainSize.Peek(); got != bounds || server != find(locales.SidebarConnectionSettings()) || job != find(locales.SidebarDownloadingNow()) || dock != find(locales.PlayerNow()) {
			t.Fatalf("playback moved browser or sidebar: %v -> %v, connection %v -> %v", bounds, got, server, find(locales.SidebarConnectionSettings()))
		}
	}
	tt.Resize(820, 560)
	tt.Frame()
	tt.Advance(sidebarSlide)
	if a.SidebarShown() || a.sig.mainSize.Peek().Height != 560 {
		t.Errorf("narrow window lost content: %v", a.sig.mainSize.Peek())
	}
	var action string
	p.Send = func(cmd string, _ float64) { action = cmd }
	if err := tt.Click(locales.PlayerPlay()); err != nil || action != "resume" {
		t.Fatalf("no control with sidebar hidden: %v, %s", err, action)
	}
	if err := tt.Click(locales.PlayerNow()); err != nil || !p.expanded.Peek() {
		t.Fatalf("cannot expand with sidebar hidden: %v", err)
	}
	tt.Key(0, ui.KeyEscape)
	p.Clear()
	tt.Frame()
	if _, ok := tt.Find(locales.PlayerNow()); ok {
		t.Fatal("mini player survived stop")
	}
}

func TestNowPlayingBlocksInputToTheCoveredWindow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenHome
	p := NewPlayback(true)
	a.Player = p
	p.Available.Set(true)
	p.Begin([]listening.Track{{ID: "101", Title: "Track"}}, listening.Start{})
	p.Update(listening.Status{ID: "101", Playing: true, Duration: time.Minute})
	var sends []string
	p.Send = func(cmd string, _ float64) { sends = append(sends, cmd) }
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	settings, ok := tt.Find(locales.NavSettings())
	if !ok {
		t.Fatal("no sidebar")
	}
	if err := tt.Click(locales.PlayerNow()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.ClickAt(ui.Point{X: settings.X + 6, Y: settings.Y + settings.H/2})
	if a.Screen != ScreenHome {
		t.Error("pointer hit Settings through Now Playing")
	}
	for _, n := range tt.Access().Nodes {
		if n.Label == locales.NavSettings() {
			t.Error("covered navigation still exposed to assistive technology")
		}
	}
	tt.Key(0, ui.KeySpace)
	if len(sends) != 1 || sends[0] != "pause" || !p.expanded.Peek() {
		t.Fatalf("Space while expanded: %v", sends)
	}
	tt.Key(0, ui.KeyEscape)
	if p.expanded.Peek() || a.Screen != ScreenHome {
		t.Fatal("Escape did not return to the original view")
	}
	a.FocusField()
	tt.Frame()
	tt.Key(0, ui.KeySpace)
	if len(sends) != 1 || !tt.Focused(fieldLabel) {
		t.Fatalf("player stole typing from the search field: %v", sends)
	}
}

func TestPauseDuringPlaybackStartup(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := NewPlayback(true)
	var sends []string
	p.Send = func(cmd string, _ float64) { sends = append(sends, cmd) }
	p.Begin([]listening.Track{{ID: "101"}, {ID: "102"}}, listening.Start{})
	p.toggle()
	// Multiple decoder ticks arrive before the paused song is ready.
	for range 2 {
		p.Update(listening.Status{ID: "101", Loading: true})
	}
	if sends[0] != "pause" || p.playing.Peek() {
		t.Fatalf("startup pause was lost: %v", sends)
	}
	p.toggle()
	p.Update(listening.Status{ID: "101", Loading: true})
	if sends[1] != "resume" || !p.playing.Peek() {
		t.Fatalf("could not resume during startup: %v", sends)
	}
	p.toggle()
	p.Update(listening.Status{ID: "102", Index: 1, Loading: true})
	p.toggle()
	if sends[3] != "pause" {
		t.Fatalf("old pause followed a new selection: %v", sends)
	}
}

func TestPlaybackSearchCoverPreservesSongDetails(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	p := NewPlayback(false)
	p.Available.Set(true)
	a.Player = p
	h := client.SearchHit{Type: "song", ID: "101", Name: "An unusually long song name", ArtistName: "Artist", AlbumName: "Album"}
	a.Store.SetOmniText("song")
	a.Store.WantSearch("song")
	a.Store.Search.Result = &client.SearchResult{Songs: &client.HitGroup{Items: []client.SearchHit{h}}}
	a.Store.Search.Status = store.SearchReady
	var started string
	p.Play = func(q []listening.Track, i int) { started = q[i].ID }
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	open := a.tileActionLabel(tileLabelOpen, h.Name)
	before, ok := tt.Find(open)
	if !ok {
		t.Fatalf("no song result: %v", tt.Texts())
	}
	p.Installed.Set(true)
	tt.Frame()
	if after, ok := tt.Find(open); !ok || before != after {
		t.Errorf("adding playback displaced search details: %v -> %v", before, after)
	}
	cover := ui.Point{X: before.X + before.H/2, Y: before.Y + before.H/2}
	tt.MoveTo(cover)
	if btn, ok := tt.Find(locales.PlayerPlay()); !ok || btn.Center() != cover || btn.W != before.H || btn.H != before.H {
		t.Errorf("cover and hover target are misaligned: %v, %v", before, btn)
	}
	tt.ClickAt(cover)
	if started != h.ID {
		t.Fatal("clicking artwork did not play the song")
	}
}

func TestPlaybackDragSeeksOnceAndOnlyWithinTheSameSelection(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	p := NewPlayback(true)
	a.Player = p
	p.Begin([]listening.Track{{ID: "101"}, {ID: "102"}}, listening.Start{})
	st := listening.Status{ID: "101", Playing: true, Duration: 100 * time.Second}
	p.Update(st)
	var seeks []float64
	p.Send = func(cmd string, v float64) {
		if cmd == "seek" {
			seeks = append(seeks, v)
		}
	}
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	r, ok := tt.Find(locales.PlayerSeek())
	if !ok {
		t.Fatal("missing seek slider")
	}
	drag := func() {
		tt.PressButton(ui.Point{X: r.X + 10, Y: r.Center().Y}, 0, 1)
		tt.MoveTo(r.Center())
		st.Position += time.Second
		p.Update(st)
		tt.Frame()
	}
	drag()
	if len(seeks) != 0 {
		t.Fatalf("seek sent while dragging: %v", seeks)
	}
	tt.ReleaseButton(r.Center(), 0)
	if len(seeks) != 1 || seeks[0] < 49 || seeks[0] > 51 {
		t.Fatalf("decoder ticks displaced the thumb: %v", seeks)
	}

	drag()
	p.Update(listening.Status{ID: "102", Index: 1, Loading: true})
	tt.Frame()
	tt.ReleaseButton(r.Center(), 0)
	p.Update(listening.Status{ID: "102", Index: 1, Playing: true, Duration: time.Minute})
	tt.Frame()
	if len(seeks) != 1 {
		t.Fatalf("drag leaked into the following song: %v", seeks)
	}
	tt.ClickAt(r.Center())
	if len(seeks) != 2 || seeks[1] < 29 || seeks[1] > 31 {
		t.Fatalf("slider stayed captured after track change: %v", seeks)
	}
}

func TestPlaybackControlsStayPutAndSpaceDoesNotRepeatSkip(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = true
	p := NewPlayback(true)
	a.Player = p
	var sends []string
	p.Send = func(cmd string, _ float64) { sends = append(sends, cmd) }
	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	tt.Advance(sidebarSlide)
	p.Begin([]listening.Track{
		{ID: "101", Title: "Interlude", Artist: "Artist"},
		{ID: "102", Title: "セブンティーン", Artist: "歌手"}, {ID: "103"},
	}, listening.Start{})
	tt.Frame()
	tt.Advance(100 * time.Millisecond)
	during, ok := tt.Find(locales.PlayerNext())
	if !ok {
		t.Fatal("no Next during startup")
	}
	tt.Advance(revealInDuration)
	if settled, _ := tt.Find(locales.PlayerNext()); settled != during {
		t.Errorf("button moved under pointer: %v -> %v", during, settled)
	}
	for _, width := range []float32{1280, 820} {
		tt.Resize(width, 560)
		tt.Frame()
		tt.Advance(sidebarSlide + revealInDuration)
		sends = nil
		p.Update(listening.Status{ID: "101", Playing: true})
		tt.Frame()
		identity, _ := tt.Find(locales.PlayerNow())
		if err := tt.Click(locales.PlayerNext()); err != nil {
			t.Fatal(err)
		}
		p.Update(listening.Status{ID: "102", Index: 1, Playing: true})
		tt.Frame()
		if got, _ := tt.Find(locales.PlayerNow()); got != identity {
			t.Errorf("different scripts shifted the mini player: %v -> %v", identity, got)
		}
		tt.Key(0, ui.KeySpace)
		if len(sends) != 2 || sends[0] != "next" || sends[1] != "pause" {
			t.Errorf("at %v DIP, Space repeated the focused button: %v", width, sends)
		}
	}
	if err := tt.Click(locales.PlayerNow()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	before, ok := tt.Find(locales.PlayerSeek())
	if !ok {
		t.Fatal("no timeline")
	}
	p.Update(listening.Status{ID: "101", Playing: true})
	tt.Frame()
	if after, _ := tt.Find(locales.PlayerSeek()); before != after {
		t.Errorf("different scripts shifted the timeline: %v -> %v", before, after)
	}
	tt.Resize(1920, 900)
	tt.Advance(sidebarSlide)
	volume, _ := tt.Find(locales.PlayerVolume())
	assertWithinWindow(t, volume, "volume in a wide window", 1920, 900)
}

func TestNowPlayingQueuePositionAndEmptyLyrics(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenHome
	p := NewPlayback(true)
	a.Player = p
	q := make([]listening.Track, 40)
	for i := range q {
		q[i] = listening.Track{ID: "101", Title: "Repeated song", Album: "Album"}
	}
	q[38].ID, q[38].Title = "102", "Instrumental"
	q[39].Title = "Last occurrence"
	p.Begin(q, listening.Start{Index: 38})
	p.Update(listening.Status{ID: "102", Index: 38, Playing: true})
	p.Lines.Set([]listening.Line{})
	var command listening.Command
	p.Send = func(cmd string, value float64) { command = listening.Command{Action: cmd, Value: value} }
	tt := stillTester(a.View, 820, 560)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click(locales.PlayerNow()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if msg, ok := tt.Find(locales.PlayerNoLyrics()); !ok || msg.Center().Y < 560*.4 || msg.Center().Y > 560*.65 {
		t.Errorf("missing or misplaced empty state: %v", msg)
	}
	if err := tt.Click(locales.PlayerQueue()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if err := tt.Click(q[39].Title); err != nil {
		t.Fatal(err)
	}
	if command.Action != "playAt" || command.Value != 39 {
		t.Errorf("opening a long queue did not reveal the selected occurrence and its neighbor: %v", command)
	}
}
