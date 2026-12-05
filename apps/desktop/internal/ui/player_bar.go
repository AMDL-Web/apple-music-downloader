package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/player"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// playerBarHeight is the height of the docked bottom player bar when optional
// playback is enabled.
const playerBarHeight = 80

// Now Playing panes.
const (
	npPaneLyrics = iota
	npPaneUpNext
)

// scrubState tracks a scrubber's dragged value independently of the live clock.
type scrubState struct {
	v      float64
	held   bool
	active bool
}

func (st *scrubState) at(pl *player.Player) time.Duration {
	if st.active {
		return secsDuration(min(st.v, pl.Duration().Seconds()))
	}
	return pl.Position()
}

func secsDuration(s float64) time.Duration {
	return time.Duration(s * float64(time.Second))
}

// playbackUI holds frame-to-frame UI state for the optional player bar and
// fullscreen Now Playing overlay.
type playbackUI struct {
	nowPlaying   bool
	npPane       int
	npT          float32
	barScrub     scrubState
	npScrub      scrubState
	volumeOpen   bool
	mutedFrom    float64
	queueList    ui.ListState
	queueAt      int
	lyricsScroll ui.ScrollState
	lyricActive  int
	lyricTrack   string
	cacheBytes   int64
	cacheAt      time.Time
}

// PlaybackOn reports whether optional built-in playback is currently enabled.
func (a *App) PlaybackOn() bool {
	return a.Settings.Playback && a.Player != nil && player.Supported()
}

// OpenNowPlaying opens the fullscreen Now Playing overlay on pane (npPaneLyrics
// or npPaneUpNext) when a track is loaded.
func (a *App) OpenNowPlaying(pane int) {
	if !a.PlaybackOn() || a.Player.Current() == nil {
		return
	}
	a.pb.nowPlaying = true
	a.pb.npPane = pane
}

// CloseNowPlaying closes the fullscreen Now Playing overlay.
func (a *App) CloseNowPlaying() {
	a.pb.nowPlaying = false
}

// tickPlayback schedules a redraw at the next whole second while playing so
// elapsed/remaining clocks stay smooth without burning frames while paused.
func (a *App) tickPlayback(c *ui.Context) {
	pl := a.Player
	if pl != nil && pl.Playing() && pl.Ready() {
		pos := pl.Position()
		c.After(time.Second - pos%time.Second + 15*time.Millisecond)
	}
}

func formatClock(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d / time.Second)
	mins := total / 60
	secs := total % 60
	if mins >= 60 {
		return fmt.Sprintf("%d:%02d:%02d", mins/60, mins%60, secs)
	}
	return fmt.Sprintf("%d:%02d", mins, secs)
}

func streamBadgeLabel(st *player.Stream) (label string, hi bool) {
	if st == nil {
		return "", false
	}
	switch {
	case player.IsAtmos(st.Quality):
		return "Dolby Atmos", false
	case player.IsLossless(st.Quality):
		if st.SampleRate > 48000 || st.BitDepth >= 24 && st.SampleRate > 48000 {
			return "Hi-Res", true
		}
		return "Lossless", st.BitDepth >= 24
	case st.Quality == "efficient":
		return "HE-AAC", false
	case st.Quality != "":
		return "AAC", false
	}
	return "", false
}

func streamSpecTooltip(st *player.Stream) string {
	if st == nil {
		return ""
	}
	src := locales.PlaybackSourceOnline()
	if st.Source == "local" {
		src = locales.PlaybackSourceLocal()
	}
	var detail string
	switch {
	case player.IsAtmos(st.Quality):
		if st.BitRate > 0 {
			detail = fmt.Sprintf("Dolby Atmos · AAC %d kbps", st.BitRate/1000)
		} else {
			detail = "Dolby Atmos · AAC"
		}
	case player.IsLossless(st.Quality) && st.SampleRate > 0 && st.BitDepth > 0:
		khz := strconv.FormatFloat(float64(st.SampleRate)/1000, 'f', -1, 64)
		detail = fmt.Sprintf("%d-bit/%s kHz ALAC", st.BitDepth, khz)
	case st.BitRate > 0:
		codec := strings.ToUpper(st.Codec)
		if codec == "" {
			codec = "AAC"
		}
		detail = fmt.Sprintf("%s %d kbps", codec, st.BitRate/1000)
	case st.Codec != "":
		detail = strings.ToUpper(st.Codec)
	}
	if detail == "" {
		return src
	}
	return src + " · " + detail
}

// playerBar draws the docked bottom playback bar when optional playback is on.
func (a *App) playerBar(c *ui.Context, k *Tokens, pageWidth float32) {
	pl := a.Player
	if pl == nil {
		return
	}
	tr := pl.Current()
	a.tickPlayback(c)

	compactBar := pageWidth < 740
	sideW := float32(260)
	midW := float32(420)
	if compactBar {
		sideW = max(170, (pageWidth-300)*0.45)
		midW = min(320, max(210, pageWidth-sideW-150))
	} else if rem := pageWidth - midW - 2*20 - 2*16; rem/2 > sideW {
		sideW = min(340, rem/2)
	}

	ui.Row(c.Key("player-bar")).Height(playerBarHeight).FillWidth().PaddingX(20).Gap(16).AlignItems(ui.Center).
		Background(k.Raise).BorderWidth(1, 0, 0, 0).BorderColor(k.Line).Children(func() {
		// Left: current track & Now Playing trigger.
		ui.Row(c).Width(sideW).Shrink(0).AlignItems(ui.Center).Children(func() {
			if tr == nil {
				ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Size(46, 46).Radius(radiusControl).Background(k.Raise2).Border(1, k.Line).Center().Children(func() {
						ui.Icon(c, icNote).FontSize(17).TextColor(k.Faint)
					})
					ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(c, locales.PlaybackNotPlaying()).FontSize(13).FontWeight(600).TextColor(k.Muted).SingleLine()
						if !compactBar {
							ui.Text(c, locales.PlaybackNotPlayingSub()).FontSize(11).TextColor(k.Faint).SingleLine().Ellipsis("…")
						}
					})
				})
				return
			}
			info := ui.ButtonBase(c.Key("pb-info")).Grow(1).Shrink(1).MinWidth(0).Gap(12).AlignItems(ui.Center).Justify(ui.Start).
				Label(locales.PlaybackOpenNowPlaying()).Tooltip(locales.PlaybackOpenNowPlaying()).Cursor(ui.CursorPointer)
			hovered := info.Hovered()
			if info.Clicked() {
				a.pb.nowPlaying = true
			}
			info.Children(func() {
				ph := k.Raise2
				if tr.ArtworkBg != "" {
					ph = ui.Hex(tr.ArtworkBg)
				}
				ui.Box(c).Size(46, 46).Shrink(0).Children(func() {
					widgets.Cover{Image: a.Art.Get(tr.ArtworkURL, 120), Placeholder: ph, Size: 46, Radius: radiusControl, Color: 1}.Show(c)
					if hovered {
						ui.Box(c).Absolute().Top(0).Left(0).Right(0).Bottom(0).Radius(radiusControl).Center().PassThrough().
							Background(ui.RGBA(0, 0, 0, 0.42)).Children(func() {
							ui.Icon(c, icChevronUp).FontSize(16).TextColor(ui.RGB(255, 255, 255))
						})
					}
				})
				ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(3).Children(func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).MinWidth(0).Children(func() {
						ui.Text(c, tr.Name).FontSize(13).FontWeight(600).SingleLine().Ellipsis("…").Shrink(1)
						if st := pl.Stream(); st != nil && !compactBar {
							a.streamSourcePill(c, k, st, false)
						}
					})
					sub, col := tr.Artist, k.Muted
					switch {
					case pl.Loading():
						sub, col = locales.PlaybackBuffering(), k.Accent
					case pl.Err() != "":
						sub, col = pl.Err(), k.Bad
					}
					ui.Text(c, sub).FontSize(11.5).TextColor(col).SingleLine().Ellipsis("…")
				})
			})
		})

		// Center: transport controls over scrubber.
		ui.Row(c).Grow(1).Justify(ui.Center).Children(func() {
			ui.Column(c).Width(midW).Shrink(1).MinWidth(180).Gap(2).AlignItems(ui.Stretch).Children(func() {
				a.transportControls(c, k, false)
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					at := a.pb.barScrub.at(pl)
					mono(c, formatClock(at), 10.5).TextColor(k.Faint).Width(36).TextAlign(ui.End)
					a.playbackScrubber(c.Key("bar-scrub"), &a.pb.barScrub, k.Track, k.Fg.Alpha(0.75), k.Accent, 4, 6, 14).Grow(1)
					mono(c, formatClock(pl.Duration()), 10.5).TextColor(k.Faint).Width(36)
				})
			})
		})

		// Right: lyrics, Up Next queue, and volume popover.
		ui.Row(c).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Gap(4).Children(func() {
			lyricsCol := k.Muted
			if a.pb.nowPlaying && a.pb.npPane == npPaneLyrics {
				lyricsCol = k.Accent
			}
			lb := pbIconButton(c.Key("pb-lyrics"), k, icLyrics, 15, lyricsCol, locales.PlaybackTabLyrics(), tr == nil)
			if lb.Clicked() && tr != nil {
				a.OpenNowPlaying(npPaneLyrics)
			}
			queueCol := k.Muted
			if a.pb.nowPlaying && a.pb.npPane == npPaneUpNext {
				queueCol = k.Accent
			}
			qb := pbIconButton(c.Key("pb-queue"), k, icUpNext, 15, queueCol, locales.PlaybackTabUpNext(), tr == nil)
			if qb.Clicked() && tr != nil {
				a.OpenNowPlaying(npPaneUpNext)
			}
			a.volumeButton(c, k)
		})
	})
}

func (a *App) streamSourcePill(c *ui.Context, k *Tokens, st *player.Stream, onDark bool) {
	if st == nil {
		return
	}
	lbl, hi := streamBadgeLabel(st)
	if lbl == "" {
		return
	}
	fg := k.Muted
	if onDark {
		fg = ui.RGB(255, 255, 255).Alpha(0.82)
	}
	if st.Source == "local" {
		lbl = locales.PlaybackSourceLocal() + " · " + lbl
	}
	tag(c, k, lbl, hi, fg).Shrink(0).Tooltip(streamSpecTooltip(st))
}

func (a *App) transportControls(c *ui.Context, k *Tokens, full bool) {
	pl := a.Player
	hasQueue := len(pl.Queue()) > 0
	fg, muted, accent := k.Fg, k.Muted, k.Accent
	playBg, playFg := k.Pill, k.PillInk
	playSize, btnSize, gap := float32(30), float32(28), float32(10)
	if full {
		fg = ui.RGB(255, 255, 255)
		muted = ui.RGBA(255, 255, 255, 0.62)
		accent = ui.RGB(255, 255, 255)
		playBg = ui.RGB(255, 255, 255)
		playFg = ui.Hex("#111219")
		playSize, btnSize, gap = 46, 36, 18
	}

	row := ui.Row(c).Gap(gap).AlignItems(ui.Center).Justify(ui.Center)
	if full {
		row.FillWidth().Justify(ui.SpaceBetween)
	}
	row.Children(func() {
		shCol := muted
		if pl.Shuffle() {
			shCol = accent
		}
		sh := pbTransportButton(c.Key("pb-shuffle"), k, icShuffle, 14, btnSize, shCol, locales.PlaybackShuffle(), full, !hasQueue)
		if sh.Clicked() {
			pl.ToggleShuffle()
		}

		prev := pbTransportButton(c.Key("pb-prev"), k, icPrev, 15, btnSize, fg, locales.PlaybackPrev(), full, !hasQueue)
		if prev.Clicked() {
			pl.Prev()
		}

		playIc, playLbl := icPlay, locales.PlaybackPlay()
		if pl.Playing() {
			playIc, playLbl = icPauseFill, locales.PlaybackPause()
		}
		pb := ui.ButtonBase(c.Key("pb-play")).Size(playSize, playSize).Radius(radiusFull).Center().
			Background(playBg).Label(playLbl).Tooltip(playLbl).Disabled(!hasQueue)
		if !hasQueue {
			pb.Opacity(0.38)
		} else {
			pb.Cursor(ui.CursorPointer)
			if pb.Hovered() {
				pb.Opacity(0.9)
			}
		}
		if pb.Clicked() && hasQueue {
			pl.TogglePlay()
		}
		pb.Children(func() {
			icSz := float32(14)
			if full {
				icSz = 20
			}
			ui.Icon(c, playIc).FontSize(icSz).TextColor(playFg)
		})

		next := pbTransportButton(c.Key("pb-next"), k, icNext, 15, btnSize, fg, locales.PlaybackNext(), full, !hasQueue)
		if next.Clicked() {
			pl.Next()
		}

		repIc, repCol, repLbl := icRepeat, muted, locales.PlaybackRepeat()
		switch pl.Repeat() {
		case player.RepeatAll:
			repCol, repLbl = accent, locales.PlaybackRepeatAll()
		case player.RepeatOne:
			repIc, repCol, repLbl = icRepeatOne, accent, locales.PlaybackRepeatOne()
		}
		rep := pbTransportButton(c.Key("pb-repeat"), k, repIc, 14, btnSize, repCol, repLbl, full, !hasQueue)
		if rep.Clicked() {
			pl.CycleRepeat()
		}
	})
}

func pbTransportButton(c *ui.Context, k *Tokens, ic *ui.SVG, icSize, boxSize float32, color ui.Color, label string, onDark, disabled bool) ui.Element {
	b := ui.ButtonBase(c).Size(boxSize, boxSize).Radius(radiusFull).Center().Label(label).Tooltip(label).Disabled(disabled)
	if disabled {
		b.Opacity(0.35)
	} else {
		b.Cursor(ui.CursorPointer)
		if b.Hovered() {
			if onDark {
				b.Background(ui.RGBA(255, 255, 255, 0.12))
			} else {
				b.Background(k.Track)
			}
		}
	}
	b.Children(func() { ui.Icon(c, ic).FontSize(icSize).TextColor(color) })
	return b
}

func pbIconButton(c *ui.Context, k *Tokens, ic *ui.SVG, icSize float32, color ui.Color, label string, disabled bool) ui.Element {
	b := ui.ButtonBase(c).Size(32, 32).Radius(radiusControl).Center().Label(label).Tooltip(label).Disabled(disabled)
	if disabled {
		b.Opacity(0.38)
	} else {
		b.Cursor(ui.CursorPointer)
		if b.Hovered() {
			b.Background(k.Track)
		}
	}
	b.Children(func() { ui.Icon(c, ic).FontSize(icSize).TextColor(color) })
	return b
}

func (a *App) playbackScrubber(c *ui.Context, st *scrubState, trackCol, fillCol, brightCol ui.Color, thin, thick, height float32) ui.Element {
	pl := a.Player
	dur := pl.Duration().Seconds()
	if !st.active && !st.held {
		st.v = pl.Position().Seconds()
	}
	s := ui.SliderBase(c, &st.v, 0, max(dur, 1)).Height(height).FocusRing(false).
		Label(locales.PlaybackProgress()).Cursor(ui.CursorPointer).Disabled(pl.Current() == nil || dur <= 0)
	s.HandleInput(func(ev ui.InputEvent) bool {
		switch ev.Kind {
		case ui.InputPointerDown:
			st.held = ev.Button == 0
		case ui.InputPointerUp:
			st.held = false
		}
		return false
	})
	pressed := st.held
	switch {
	case pressed:
		st.active = true
	case st.active:
		st.active = false
		pl.Seek(secsDuration(min(st.v, max(0, dur-0.5))))
	case s.Changed():
		pl.Seek(secsDuration(min(st.v, max(0, dur-0.5))))
	}
	hot := s.Hovered() || pressed
	grown := s.AnimateTo("hot", pick[float32](hot, 1, 0), ui.Animation{Duration: 120 * time.Millisecond})
	barH := thin + (thick-thin)*grown
	s.Draw(func(p *ui.Painter, r ui.Rect) {
		at := st.v
		if !st.active {
			at = pl.Position().Seconds()
		}
		frac := float32(0)
		if dur > 0 {
			frac = float32(min(1, max(0, at/dur)))
		}
		bar := ui.Rect{X: r.X, Y: r.Y + (r.H-barH)/2, W: r.W, H: barH}
		p.Fill(bar, trackCol, barH/2)
		p.Clip(bar, barH/2, func() {
			if got, ok := pl.Downloaded(); ok && float32(got) < 1 {
				p.Fill(ui.Rect{X: bar.X, Y: bar.Y, W: bar.W * float32(got), H: barH}, trackCol, 0)
			}
			fill := fillCol.Mix(brightCol, grown)
			p.Fill(ui.Rect{X: bar.X, Y: bar.Y, W: bar.W * frac, H: barH}, fill, 0)
		})
		if pl.Playing() && !st.active && dur > 0 && r.W > 0 {
			perPixel := dur / float64(r.W*p.Scale())
			p.After(max(33*time.Millisecond, secsDuration(perPixel)))
		}
	})
	return s
}

func volumeGlyph(v float64) *ui.SVG {
	switch {
	case v <= 0.001:
		return icVolumeMute
	case v < 0.45:
		return icVolumeLow
	default:
		return icVolume
	}
}

func (a *App) scrollVolume(ev ui.InputEvent) bool {
	if ev.Kind != ui.InputScroll || a.Player == nil {
		return false
	}
	v := min(1, max(0, a.Player.Volume()-float64(ev.DY)/400))
	a.Player.SetVolume(v)
	return true
}

func (a *App) volumeButton(c *ui.Context, k *Tokens) {
	pl := a.Player
	vol := pl.Volume()
	b := pbIconButton(c.Key("pb-vol-btn"), k, volumeGlyph(vol), 15, k.Fg.Alpha(0.8), locales.PlaybackVolume(), false)
	if b.Clicked() {
		a.pb.volumeOpen = !a.pb.volumeOpen
	}
	b.HandleInput(func(ev ui.InputEvent) bool { return a.scrollVolume(ev) })
	ui.PopoverBase(c.Key("pb-vol-pop"), b, &a.pb.volumeOpen, func(panel ui.Element) {
		panel.AttachTo(b, ui.AnchorTop, ui.AnchorBottom).Margin(0, 0, 10, 0).Width(50).Padding(10, 0, 12, 0).
			Radius(radiusControl).Background(k.Raise2).Border(1, k.Line2).Shadow(0, 10, 26, -4, ui.RGBA(0, 0, 0, 0.35)).
			AlignItems(ui.Center).Gap(8).Label(locales.PlaybackVolume())
		mono(c, fmt.Sprintf("%d%%", int(vol*100+0.5)), 10.5).TextColor(k.Muted)
		v := vol
		s := ui.SliderBase(c.Key("pb-vol-slider"), &v, 0, 1).Vertical().Size(26, 116).PaddingY(8).Step(0.01).FocusRing(false).Label(locales.PlaybackVolume())
		if s.Changed() {
			pl.SetVolume(v)
		}
		s.HandleInput(func(ev ui.InputEvent) bool { return a.scrollVolume(ev) })
		vf := float32(v)
		s.Draw(func(p *ui.Painter, r ui.Rect) {
			const knob, track = float32(16), float32(4)
			top, foot := r.Y+knob/2, r.Y+r.H-knob/2
			x := r.X + (r.W-track)/2
			y := foot - (foot-top)*vf
			p.Fill(ui.Rect{X: x, Y: top - track/2, W: track, H: foot - top + track}, k.Track, track/2)
			p.Fill(ui.Rect{X: x, Y: y, W: track, H: foot - y + track/2}, k.Accent, track/2)
			kr := ui.Rect{X: r.X + (r.W-knob)/2, Y: y - knob/2, W: knob, H: knob}
			p.Fill(kr, k.Pill, knob/2)
			p.Stroke(kr, k.Line2, knob/2, 0.5)
		})
	})
}

// Helpers converting AMDL catalog / job entities into playable player.Track slices.

func albumPageTracks(p *store.AlbumPage) []player.Track {
	if p == nil || p.Status != store.SearchReady {
		return nil
	}
	al := p.Album
	fromAlbum := p.Kind() == domain.ResourceAlbum
	out := make([]player.Track, 0, len(al.Tracks))
	for _, t := range al.Tracks {
		artist := t.ArtistName
		if artist == "" {
			artist = al.ArtistName
		}
		out = append(out, player.Track{
			ID:         t.ID,
			Name:       t.Name,
			Artist:     artist,
			Album:      al.Title,
			AlbumID:    al.ID,
			ArtworkURL: al.ArtworkURL,
			ArtworkBg:  al.ArtworkBgColor,
			DurationMS: t.DurationMS,
			Storefront: al.Storefront,
			FromAlbum:  fromAlbum,
			HasLyrics:  t.HasLyrics,
		})
	}
	return out
}

func jobItemsTracks(j *store.Job, items []domain.JobItem) []player.Track {
	if len(items) == 0 {
		return nil
	}
	out := make([]player.Track, 0, len(items))
	for _, it := range items {
		if it.AdamID == "" {
			continue
		}
		artURL, artBg, sf := it.ArtworkURL, "", ""
		albumName, fromAlbum := it.Album, false
		if j != nil {
			if artURL == "" {
				artURL = j.ArtworkURL
			}
			artBg = j.ArtworkBgColor
			sf = j.Storefront
			if albumName == "" {
				albumName = j.Title
			}
			fromAlbum = j.Type == "album"
		}
		out = append(out, player.Track{
			ID:         it.AdamID,
			Name:       it.Title,
			Artist:     it.Artist,
			Album:      albumName,
			ArtworkURL: artURL,
			ArtworkBg:  artBg,
			DurationMS: it.DurationMS,
			Storefront: sf,
			FromAlbum:  fromAlbum,
			HasLyrics:  it.HasLyrics,
		})
	}
	return out
}

func searchSongTrack(h client.SearchHit, storefront string) player.Track {
	return player.Track{
		ID:         h.ID,
		Name:       h.Name,
		Artist:     h.ArtistName,
		Album:      h.AlbumName,
		ArtworkURL: h.ArtworkURL,
		ArtworkBg:  h.ArtworkBgColor,
		DurationMS: h.DurationMS,
		Storefront: storefront,
	}
}
