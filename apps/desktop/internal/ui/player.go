//go:build !js

package ui

import (
	"context"
	"runtime"
	"slices"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// Playback lives on the UI thread. Player ticks update only the transport;
// track lists subscribe to the selected song and play/pause, not position.
type Playback struct {
	Installed, Outdated, Available, Busy, InstallError *ui.Signal[bool]
	State                                              *ui.Signal[listening.Status]
	Lines                                              *ui.Signal[[]listening.Line]
	current                                            *ui.Signal[listening.Track]
	playing, expanded, present                         *ui.Signal[bool]
	pane                                               *ui.Signal[playerPane]
	origin                                             ui.Element
	beforeMute                                         float64
	order                                              *ui.Signal[[]listening.Track]
	original                                           []listening.Track
	Play                                               func([]listening.Track, listening.Start)
	SongMotion                                         func(ctx context.Context, storefront, songID string) string
	Send                                               func(string, float64)
	Manage                                             func(remove bool)
}

func NewPlayback(installed bool) *Playback {
	return &Playback{
		Installed: ui.NewSignal(installed), Outdated: ui.NewSignal(false), Available: ui.NewSignal(false), Busy: ui.NewSignal(false), InstallError: ui.NewSignal(false),
		State: ui.NewSignalFunc(listening.Status{}, nil), current: ui.NewSignal(listening.Track{}),
		playing: ui.NewSignal(false), expanded: ui.NewSignal(false), present: ui.NewSignal(false), pane: ui.NewSignal(lyricsPane),
		Lines: ui.NewSignalFunc([]listening.Line(nil), nil), order: ui.NewSignalFunc([]listening.Track(nil), slices.Equal),
	}
}

func (p *Playback) Enabled() bool { return p.Installed.Get() && p.Available.Get() && !p.Busy.Get() }

// Playing includes the pending transport intent during a track change.
func (p *Playback) Playing() bool            { return p.playing.Get() }
func (p *Playback) Current() listening.Track { return p.current.Get() }

func (p *Playback) Begin(q []listening.Track, start listening.Start) {
	p.original = q
	p.order.Set(q)
	p.Lines.Set(nil)
	p.playing.Set(true)
	p.Update(listening.Status{ID: q[start.Index].ID, Index: start.Index, Loading: true, Volume: start.Volume, Shuffle: start.Shuffle, Repeat: start.Repeat})
}

func (p *Playback) Update(st listening.Status) {
	prev := p.State.Peek()
	if st.ID != prev.ID {
		p.Lines.Set(nil)
	}
	// A loading decoder reports Playing=false even when it will start
	// automatically. Preserve Pause/Resume until this selection is ready.
	if st.Loading && st.Failure == "" {
		if !prev.Loading || prev.ID != st.ID || (st.Order == nil && prev.Index != st.Index) {
			p.playing.Set(true)
		}
	} else {
		p.playing.Set(st.Playing && st.Failure == "")
	}
	if st.Order != nil {
		q := p.original
		if st.Shuffle {
			q = shuffledTracks(q, st.Order, prev.Index)
		}
		p.order.Set(q)
		st.Order = nil
	}
	var track listening.Track
	if q := p.order.Peek(); st.Index >= 0 && st.Index < len(q) && q[st.Index].ID == st.ID {
		track = q[st.Index]
	}
	p.current.Set(track)
	p.State.Set(st)
}

// Shuffle pins the active occurrence to slot zero. The wire order has
// catalog IDs only, so consume remaining copies in their source order.
func shuffledTracks(original []listening.Track, ids []string, current int) []listening.Track {
	occurrences := make(map[string][]int, len(original))
	if current >= 0 && current < len(original) {
		occurrences[original[current].ID] = []int{current}
	}
	for i, t := range original {
		if i != current {
			occurrences[t.ID] = append(occurrences[t.ID], i)
		}
	}
	q := make([]listening.Track, len(ids))
	for i, id := range ids {
		if group := occurrences[id]; len(group) != 0 {
			q[i] = original[group[0]]
			occurrences[id] = group[1:]
		}
	}
	return q
}

func (p *Playback) Clear() {
	p.original = nil
	p.order.Set(nil)
	p.expanded.Set(false)
	p.pane.Set(lyricsPane)
	p.Update(listening.Status{})
}

func (p *Playback) HasNext() bool {
	st := p.State.Get()
	return st.Repeat == 2 || st.Index+1 < len(p.order.Get())
}

func (p *Playback) Previous() {
	p.Send("previous", 0)
}

func (p *Playback) play(q []listening.Track, index int) {
	if index >= 0 {
		st := p.State.Peek()
		p.Play(q, listening.Start{Index: index, Shuffle: st.Shuffle, Repeat: st.Repeat})
	}
}

// Play All starts in display order, even after shuffling or looping one
// song in a different queue. Repeat All still applies to the new list.
func (p *Playback) playAll(q []listening.Track, index int) {
	if index >= 0 {
		start := listening.Start{Index: index}
		if p.State.Peek().Repeat == 2 {
			start.Repeat = 2
		}
		p.Play(q, start)
	}
}

func (p *Playback) playFrom(i int) {
	if q := p.order.Peek(); i >= 0 && i < len(q) {
		switch p.State.Peek().Failure {
		case "account", "component", "version":
			// The old process or its account binding cannot be reused.
			p.play(q, i)
		default:
			p.Send("playAt", float64(i))
		}
	}
}

func (p *Playback) Resume() {
	st := p.State.Peek()
	if st.Failure != "" {
		p.playFrom(st.Index)
	} else {
		if st.Loading {
			p.playing.Set(true)
		}
		p.Send("resume", 0)
	}
}

func (p *Playback) Pause() {
	if p.State.Peek().Loading {
		p.playing.Set(false)
	}
	p.Send("pause", 0)
}

func (p *Playback) toggle() {
	if p.playing.Peek() {
		p.Pause()
	} else {
		p.Resume()
	}
}

func (a *App) playerSettings() {
	p := a.Player
	ui.Row().Style(s.Height(38), s.Gap(12), s.Align(s.Center)).Children(func() {
		ui.Text(func() string {
			switch {
			case p.InstallError.Get():
				return locales.PlayerInstallError()
			case !p.Available.Get():
				return locales.PlayerLocalOnly()
			default:
				return locales.PlayerHelp()
			}
		}).Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"), s.FontSize(13),
			s.TextColor(adaptiveInk.Muted), s.When(p.InstallError.Get, s.TextColor(adaptiveInk.Bad)))
		ui.Show(p.Outdated.Get, func() {
			button(buttonPlain, locales.PlayerRemove(), nil).Disabled(p.Busy.Get).OnClick(func() { p.Manage(true) })
		})
		type action struct{ busy, remove, update, available bool }
		ui.DynamicOn(func() action {
			return action{p.Busy.Get(), p.Installed.Get(), p.Outdated.Get(), p.Available.Get()}
		}, func(act action) {
			label := locales.PlayerInstall()
			switch {
			case act.busy:
				label = locales.PlayerBusy()
			case act.remove:
				label = locales.PlayerRemove()
			case act.update:
				label = locales.PlayerUpdate()
			}
			buttonRooms(buttonPlain, label, nil, act.busy || !act.remove && !act.available,
				locales.PlayerInstall(), locales.PlayerRemove(), locales.PlayerBusy(), locales.PlayerUpdate()).
				Key("player-install").OnClick(func() { p.Manage(act.remove) })
		})
	})
	ui.Show(p.Installed.Get, func() {
		ui.Column().Style(s.Gap(10), a.revealMotion()).Children(func() {
			check := ui.NewSignal(a.Settings.SoundCheck)
			settingRow("player-soundcheck", check, locales.PlayerSoundCheck(), "").OnChange(func() {
				next := a.Settings
				next.SoundCheck = check.Peek()
				a.set.draft.SoundCheck = next.SoundCheck
				a.Act.ApplySettings(next)
				p.Send("soundCheck", onValue(next.SoundCheck))
			})
			if runtime.GOOS == "darwin" {
				match := ui.NewSignal(a.Settings.MatchRate)
				settingRow("player-rate", match, locales.PlayerMatchRate(), "").OnChange(func() {
					next := a.Settings
					next.MatchRate = match.Peek()
					a.set.draft.MatchRate = next.MatchRate
					a.Act.ApplySettings(next)
					p.Send("matchRate", onValue(next.MatchRate))
				})
			}
		})
	})
}

func onValue(on bool) float64 {
	if on {
		return 1
	}
	return 0
}

// The primary queue is the track list on screen. A job can be visible
// while catalog metadata loads and may contain only part of the album.
func (a *App) firstPlayable() (index int, item string) {
	page := &a.Store.Search.Album
	if page.ID != "" && page.Status == store.SearchReady {
		for i, t := range page.Album.Tracks {
			if ampapi.IsCatalogID(t.ID) {
				return i, ""
			}
		}
	} else if job := a.Store.Detail(); job != nil {
		for _, t := range a.Store.JobItems(job.ID) {
			if ampapi.IsCatalogID(t.AdamID) {
				return -1, t.ID
			}
		}
	}
	return -1, ""
}

func (a *App) playerCollection(live bool) {
	if a.Player == nil {
		return
	}
	ui.Show(func() bool {
		if !a.Player.Enabled() {
			return false
		}
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobStatus.Get()
		index, id := a.firstPlayable()
		return index >= 0 || id != ""
	}, func() {
		button(buttonOnArt, locales.PlayerPlayAll(), icPlayerPlay).Key("play-all").OnClick(func() {
			if !live || !a.Player.Enabled() {
				return
			}
			if index, item := a.firstPlayable(); index >= 0 {
				a.Player.playAll(a.albumQueue(index))
			} else if item != "" {
				a.Player.playAll(a.jobQueue(item))
			}
		})
	})
}

func (a *App) playAlbum(index int) { a.Player.play(a.albumQueue(index)) }
func (a *App) playJob(item string) { a.Player.play(a.jobQueue(item)) }

func (a *App) albumQueue(index int) ([]listening.Track, int) {
	page := &a.Store.Search.Album
	tracks := page.Album.Tracks
	if index < 0 || index >= len(tracks) {
		return nil, -1
	}
	album := albumOf(page)
	bg := firstNonEmptyStr(page.Album.ArtworkBgColor, page.Hit.ArtworkBgColor)
	var songStorefront string
	// A playlist's title and curator are not a song's album and artist.
	if page.Kind() == domain.ResourcePlaylist {
		album.title, album.artist, album.motion = "", "", ""
		songStorefront = firstNonEmptyStr(page.Album.Storefront, page.Storefront)
	}
	q := make([]listening.Track, 0, len(tracks))
	start := -1
	for i, t := range tracks {
		if ampapi.IsCatalogID(t.ID) {
			if i == index {
				start = len(q)
			}
			art, color := t.ArtworkURL, t.ArtworkBgColor
			if art == "" {
				art, color = album.artwork, bg
			}
			q = append(q, listening.Track{
				ID: t.ID, Title: t.Name, Artist: firstNonEmptyStr(t.ArtistName, album.artist),
				Album: firstNonEmptyStr(t.AlbumName, album.title), Cover: art, Background: color, Motion: album.motion, SongStorefront: songStorefront,
				Duration: time.Duration(t.DurationMS) * time.Millisecond,
			})
		}
	}
	return q, start
}

func (a *App) jobQueue(item string) ([]listening.Track, int) {
	j := a.Store.Detail()
	if j == nil {
		return nil, -1
	}
	var q []listening.Track
	var master, songStorefront string
	if j.ResourceKind == domain.ResourceAlbum {
		master = j.MotionArtworkURL
	} else {
		songStorefront = j.Storefront
	}
	start := -1
	for _, t := range a.Store.JobItems(j.ID) {
		if !ampapi.IsCatalogID(t.AdamID) {
			continue
		}
		if t.ID == item {
			start = len(q)
		}
		art := firstNonEmptyStr(t.ArtworkURL, j.ArtworkURL)
		var bg string
		if art == j.ArtworkURL {
			bg = j.ArtworkBgColor
		}
		q = append(q, listening.Track{ID: t.AdamID, Title: t.Title, Artist: t.Artist, Album: t.Album, Cover: art, Background: bg, Motion: master, SongStorefront: songStorefront, Duration: time.Duration(t.DurationMS) * time.Millisecond})
	}
	return q, start
}

func (a *App) playerSearch(h client.SearchHit) {
	if a.Player == nil || !ampapi.IsCatalogID(h.ID) {
		return
	}
	ui.Show(a.Player.Enabled, func() {
		a.playerEntry(h.ID, false, func() {
			a.Player.play([]listening.Track{{ID: h.ID, Title: h.Name, Artist: h.ArtistName, Album: h.AlbumName, Cover: h.ArtworkURL, Background: h.ArtworkBgColor, SongStorefront: firstNonEmptyStr(store.LinkStorefront(h.URL), a.Store.SearchRegion()), Duration: time.Duration(h.DurationMS) * time.Millisecond}}, 0)
		})
	})
}

func (a *App) playerNumber(number ui.Element, id string, play func()) {
	p := a.Player
	if p == nil || !ampapi.IsCatalogID(id) {
		return
	}
	number.Style(s.When(p.Enabled, s.GroupHover(s.Opacity(0)), s.GroupFocusWithin(s.Opacity(0))),
		s.When(func() bool { return p.Enabled() && p.Current().ID == id }, s.Opacity(0)))
	ui.Show(p.Enabled, func() { a.playerEntry(id, true, play) })
}

func (a *App) playerEntry(id string, overNumber bool, play func()) {
	p := a.Player
	current := func() bool { return p.Current().ID == id }
	playing := func() bool { return current() && p.playing.Get() }
	b := ui.ButtonBase().Key("play-"+id).Style(stMoreBtn, s.Position(s.Absolute),
		s.Opacity(0), s.GroupHover(s.Opacity(1)), s.GroupFocusWithin(s.Opacity(1)), s.When(current, s.Opacity(1)))
	ink, highlight := adaptiveInk.Muted, adaptiveInk.Accent
	if overNumber {
		// The number sits flush right. Center on its last digit.
		b.Style(s.Left(trackNumber-trackControl/2), s.Top(trackPadY+(trackNamesHeight-trackControl)*.5))
	} else {
		const size = songHeight - 2*padTile
		// The row centers the cover vertically inside its one-DIP border.
		b.Style(s.Left(padTile), s.Top(padTile-1), s.Width(size), s.Height(size), s.Radius(radiusControl),
			s.Background(s.RGBA(0, 0, 0, .48)), s.Hover(s.Background(s.RGBA(0, 0, 0, .60))))
		ink = s.RGB(255, 255, 255)
		highlight = ink
	}
	label := func() string {
		if playing() {
			return locales.PlayerPause()
		}
		return locales.PlayerPlay()
	}
	b.Label(label).Tooltip(label).OnClick(func() {
		if current() {
			p.toggle()
		} else {
			play()
		}
	})
	b.Children(func() {
		ui.Icon(func() *ui.SVG {
			if playing() {
				return icPlayerPause
			}
			return icPlayerPlay
		}).Style(s.FontSize(17), s.TextColor(ink), s.When(current, s.TextColor(highlight)))
	})
}
