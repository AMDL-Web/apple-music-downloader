//go:build !js

package ui

import (
	"runtime"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// Playback lives on the UI thread. Player ticks update only the transport;
// track lists subscribe to the selected song and play/pause, not position.
type Playback struct {
	Installed, Outdated, Available, Busy, InstallError *ui.Signal[bool]
	State                                              *ui.Signal[listening.Status]
	Lines                                              *ui.Signal[[]listening.Line]
	current                                            *ui.Signal[listening.Track]
	playing, expanded, queueVisible                    *ui.Signal[bool]
	order                                              *ui.Signal[[]listening.Track]
	byID                                               map[string]listening.Track
	Play                                               func([]listening.Track, int)
	Send                                               func(string, float64)
	Manage                                             func(remove bool)
}

func NewPlayback(installed bool) *Playback {
	return &Playback{
		Installed: ui.NewSignal(installed), Outdated: ui.NewSignal(false), Available: ui.NewSignal(false), Busy: ui.NewSignal(false), InstallError: ui.NewSignal(false),
		State: ui.NewSignalFunc(listening.Status{}, nil), current: ui.NewSignal(listening.Track{}),
		playing: ui.NewSignal(false), expanded: ui.NewSignal(false), queueVisible: ui.NewSignal(false),
		Lines: ui.NewSignalFunc([]listening.Line(nil), nil), order: ui.NewSignalFunc([]listening.Track(nil), slices.Equal),
	}
}

func (p *Playback) Enabled() bool            { return p.Installed.Get() && p.Available.Get() && !p.Busy.Get() }
func (p *Playback) Current() listening.Track { return p.current.Get() }

func (p *Playback) Begin(q []listening.Track, start listening.Start) {
	p.byID = make(map[string]listening.Track, len(q))
	for _, t := range q {
		p.byID[t.ID] = t
	}
	p.order.Set(q)
	p.Lines.Set(nil)
	p.Update(listening.Status{ID: q[start.Index].ID, Index: start.Index, Loading: true, Volume: start.Volume, Shuffle: start.Shuffle, Repeat: start.Repeat})
}

func (p *Playback) Update(st listening.Status) {
	if st.ID != p.current.Peek().ID {
		p.Lines.Set(nil)
	}
	if st.Order != nil {
		q := make([]listening.Track, len(st.Order))
		for i, id := range st.Order {
			q[i] = p.byID[id]
		}
		p.order.Set(q)
		st.Order = nil
	}
	p.current.Set(p.byID[st.ID])
	p.playing.Set(st.Playing)
	p.State.Set(st)
}

func (p *Playback) Clear() {
	p.byID = nil
	p.order.Set(nil)
	p.expanded.Set(false)
	p.queueVisible.Set(false)
	p.Update(listening.Status{})
}

func (p *Playback) HasNext() bool {
	st := p.State.Get()
	return st.Repeat == 2 || st.Index+1 < len(p.order.Get())
}

func (p *Playback) Previous() {
	p.Send("previous", 0)
}

func (p *Playback) playFrom(i int) {
	if q := p.order.Peek(); i >= 0 && i < len(q) {
		switch p.State.Peek().Failure {
		case "account", "component", "version":
			// The old process or its account binding cannot be reused.
			p.Play(q, i)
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
		p.Send("resume", 0)
	}
}

func (p *Playback) toggle() {
	if p.playing.Peek() {
		p.Send("pause", 0)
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

func (a *App) playAlbum(index int) {
	page := &a.Store.Search.Album
	tracks := page.Album.Tracks
	if index < 0 || index >= len(tracks) {
		return
	}
	album := albumOf(page)
	bg := firstNonEmptyStr(page.Album.ArtworkBgColor, page.Hit.ArtworkBgColor)
	q := make([]listening.Track, 0, len(tracks))
	start := -1
	for i, t := range tracks {
		if t.ID != "" {
			if i == index {
				start = len(q)
			}
			q = append(q, listening.Track{ID: t.ID, Title: t.Name, Artist: firstNonEmptyStr(t.ArtistName, album.artist), Album: album.title, Cover: album.artwork, Background: bg})
		}
	}
	if start >= 0 {
		a.Player.Play(q, start)
	}
}

func (a *App) playJob(item string) {
	j := a.Store.Detail()
	if j == nil {
		return
	}
	var q []listening.Track
	start := -1
	for _, t := range a.Store.JobItems(j.ID) {
		if t.AdamID == "" {
			continue
		}
		if t.ID == item {
			start = len(q)
		}
		q = append(q, listening.Track{ID: t.AdamID, Title: t.Title, Artist: t.Artist, Album: t.Album, Cover: firstNonEmptyStr(t.ArtworkURL, j.ArtworkURL), Background: j.ArtworkBgColor})
	}
	if start >= 0 {
		a.Player.Play(q, start)
	}
}

func (a *App) playerSearch(h client.SearchHit) {
	if a.Player == nil {
		return
	}
	ui.Show(a.Player.Enabled, func() {
		a.playerEntry(h.ID, false, func() {
			a.Player.Play([]listening.Track{{ID: h.ID, Title: h.Name, Artist: h.ArtistName, Album: h.AlbumName, Cover: h.ArtworkURL, Background: h.ArtworkBgColor}}, 0)
		})
	})
}

func (a *App) playerNumber(number ui.Element, id string, play func()) {
	p := a.Player
	if p == nil || id == "" {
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
	b := ui.ButtonBase().Key("play-" + id).Style(stMoreBtn)
	if overNumber {
		b.Style(s.Position(s.Absolute), s.Left(4), s.Top(trackPadY+2),
			s.Opacity(0), s.GroupHover(s.Opacity(1)), s.GroupFocusWithin(s.Opacity(1)), s.When(current, s.Opacity(1)))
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
		}).Style(s.FontSize(17), s.TextColor(adaptiveInk.Muted), s.When(current, s.TextColor(adaptiveInk.Accent)))
	})
}
