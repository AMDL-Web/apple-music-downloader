package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/player"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/applemusic"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// The result grids, in DIPs.
const (
	// tileGap is the room between tiles, and tileMin the narrowest tile
	// before a row holds one fewer; a group that tileSnug more fits on one
	// row takes its tiles down to that width, so no tile sits alone below.
	tileGap  = 16
	tileMin  = 160
	tileSnug = 120
	// songMin is the narrowest song card before a row holds one fewer.
	songMin = 300
	// songHeight is a song card's height around its padTile-inset cover.
	songHeight = 64
)

// tileColumns is how many tiles a row width wide holds, at least three.
func tileColumns(width float32) int { return tileFit(width, tileMin) }

func tileFit(width, min float32) int { return max(3, int((width+tileGap)/(min+tileGap))) }

// tileGridColumns is how many tiles a row of tileGrid holds at width; count > 0
// is a whole group's length, which may fit snug on a single row.
func tileGridColumns(width float32, count int) int {
	n := tileColumns(width)
	if count > n && count <= tileFit(width, tileSnug) {
		n = count
	}
	return n
}

// gridCellWidth returns the largest float32 width for cols cells separated by
// gap whose running float32 sum never exceeds width, matching flex Wrap's
// left-to-right accumulation so float32 rounding never wraps the last cell onto
// a new row.
func gridCellWidth(width, gap float32, cols int) float32 {
	if cols <= 1 {
		return width
	}
	w := (width - float32(cols-1)*gap) / float32(cols)
	fits := func(cell float32) bool {
		sum := cell
		for i := 1; i < cols; i++ {
			sum += gap
			sum += cell
		}
		return sum <= width
	}
	for w > 0 && !fits(w) {
		w = math.Nextafter32(w, 0)
	}
	return w
}

// tileSize is the width of count tiles' tile when a row of them fills
// width; count 0 is a row of any number.
func tileSize(width float32, count int) float32 {
	return gridCellWidth(width, tileGap, tileGridColumns(width, count))
}

// songGap is the room between song cards.
const songGap = 12

// songColumns is how many song cards a row width wide holds.
func songColumns(width float32) int { return max(1, int((width+songGap)/(songMin+songGap))) }

// tileGrid lays hits out as tiles of their covers, rows filling width.
// Only hits that are whole, all there are, take tiles down to fit one row
// (tileSize): a first page that would fit one row grows to the columns'
// size when the next arrives, as its tiles move to their places.
func (a *App) tileGrid(c *ui.Context, k *Tokens, key string, hits []client.SearchHit, whole bool, sel *client.SearchHit, width float32) {
	count := 0
	if whole {
		count = len(hits)
	}
	size := tileSize(width, count)
	ui.Row(c).Width(width).Wrap().GapX(tileGap).GapY(24).Children(func() {
		for i, h := range hits {
			a.hitTile(c, k, h, a.tileKey(key, i), sel, size)
		}
	})
}

// hitTile is an album's, a playlist's or an artist's tile: the cover large,
// its title and one line of facts under it. An album's cover opens its page
// and a playlist's downloads it, or opens the download a mark names; both
// carry the best quality and one control, which downloads it or says it is
// in the queue or the library (tileControl). An artist's opens its albums.
func (a *App) hitTile(c *ui.Context, k *Tokens, h client.SearchHit, key string, sel *client.SearchHit, size float32) {
	hk, from := a.hitKey(h), a.hitFrom(h)
	on := sel != nil && a.hitKey(*sel) == hk
	round := h.Type == "artist"
	radius := float32(radiusCover)
	if round {
		radius = radiusFull
	}
	tile := ui.Column(c.Key(key)).Width(size).Gap(10)
	tile.Transition(a.hitMotion(c, tile))
	tile.Children(func() {
		art := ui.Box(c.Key("art")).Size(size, size)
		hover := art.Hovered()
		art.Children(func() {
			open := tileOpen(c, size, radius, h.Name)
			if on {
				if a.keyedRing(c) && !a.artistFly.moving {
					focusRing(open, radius)
				}
				if a.searchReveal && !a.artistFly.moving {
					open.ScrollIntoView()
					a.searchReveal = false
				}
			}
			if open.Clicked() {
				switch h.Type {
				case "artist":
					a.artistOpenedByKeys = open.FocusVisible()
					a.openArtist(h, open.Bounds(), int(2*size))
				case "album", "playlist":
					a.openingFrom("hit:" + hk)
					a.OpenAlbum(h)
				default:
					a.openingFrom("hit:" + hk)
					a.openOrDownload(h)
				}
			}
			// The cover flies, not the button: its shadow stays with the
			// screen, which fades it out and back in as the page comes and
			// goes, so the tile has it when the cover lands (flyCover).
			open.Cursor(ui.CursorPointer).Children(func() {
				cover := widgets.Cover{Image: a.Art.Get(h.ArtworkURL, int(2*size)), Placeholder: hitPalette(h).Bg, Size: size, Radius: radius, Color: 1}.Show(c)
				if !k.Dark {
					cover.Border(1, k.Line)
				}
				if round {
					a.artistFlySource(cover, from, int(2*size))
				}
				a.flySource(cover, from, partCover, "", radius)
			})
			if round {
				return
			}
			if hints := a.tileHints(h, size); hints != "" {
				hint := qualityHint(c, k, hints).Absolute().Left(8).Bottom(8).PassThrough()
				if a.fliesFrom(from) {
					a.flySourceBadge(hint, from, partHint, func() ui.Element { return qualityHint(c, k, hints) })
				}
			}
			a.tileControl(c, k, h, hover || on)
		})
		texts := ui.Column(c).Gap(3)
		if round {
			texts.AlignItems(ui.Center)
		}
		texts.Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).MaxWidth(size).Children(func() {
				tileTitle(c, hitName(h), 1).Shrink(1)
				if h.ContentRating == "explicit" {
					explicitBadge(c, k)
				}
			})
			tileSub(c, k, a.tileLine(h), size)
		})
	})
}

// tileOpen is a tile's cover, a button size square rounded at radius,
// labeled label, which drops the tile's shadow; its children are the cover.
func tileOpen(c *ui.Context, size, radius float32, label string) ui.Element {
	return ui.ButtonBase(c.Key("open")).Size(size, size).Radius(radius).Label(label).
		Shadow(0, 12, 28, -14, ui.RGBA(0, 0, 0, 0.5))
}

// tileTitle is a tile's title under its cover, on up to lines lines.
func tileTitle(c *ui.Context, name string, lines int) ui.Element {
	t := ui.Text(c, name).FontSize(13).FontWeight(600).Ellipsis("…")
	if lines <= 1 {
		return t.SingleLine()
	}
	return t.MaxLines(lines)
}

// tileSub is a tile's line of facts under its title, when it has one.
func tileSub(c *ui.Context, k *Tokens, sub string, size float32) {
	if sub != "" {
		ui.Text(c, sub).FontSize(12).TextColor(k.Muted).SingleLine().Ellipsis("…").MaxWidth(size)
	}
}

// qualityHint is a tile's glass pill of its best quality.
func qualityHint(c *ui.Context, k *Tokens, s string) ui.Element {
	return ui.Row(c).Height(22).PaddingX(8).Radius(radiusInner).AlignItems(ui.Center).Material(glass.Glass{}).
		Children(func() { hintText(c, s, k.Fg) })
}

// hintText is what a quality hint says, in ink.
func hintText(c *ui.Context, s string, ink ui.Color) ui.Element {
	return ui.Text(c, s).FontSize(11).FontWeight(650).TextColor(ink).SingleLine()
}

// tileControlSize is the round control in an album tile's corner.
const tileControlSize = 32

// tileControl is an album tile's one control, in its bottom corner: a
// download button that shows while the tile is pointed at or chosen; the
// queue's mark while a download of the album runs, which opens its page;
// the library's check, which turns into a download button while pointed at,
// to fetch the tracks missing from disk (those on disk are skipped).
func (a *App) tileControl(c *ui.Context, k *Tokens, h client.SearchHit, shown bool) {
	s := a.Store
	hk, from := a.hitKey(h), a.hitFrom(h)
	mark, _ := s.HitMark(h)
	startedAt, starting := s.Search.Starting[hk]
	// The glyph changes only when the start is slow, as a pill's does.
	wait := waited(c, starting, startedAt)
	b := ui.ButtonBase(c.Key("control")).Height(tileControlSize).MinWidth(tileControlSize).Radius(radiusFull).Center().
		Absolute().Right(8).Bottom(8)
	pointed := b.Hovered()
	look := markLook{ic: icDown, fg: k.Fg, glass: true}
	switch {
	case wait:
		b.Label(a.tileActionLabel(tileLabelStarting, h.Name))
		look.ic = nil
	case mark == store.MarkActive:
		b.Label(a.tileActionLabel(tileLabelInQueue, h.Name)).Tooltip(locales.TileInQueue())
		look = markLook{bg: k.Accent, fg: k.AccentInk, ic: icDown}
	case mark == store.MarkPaused:
		b.Label(a.tileActionLabel(tileLabelPaused, h.Name)).Tooltip(locales.TilePaused())
		look = markLook{bg: k.Raise2, fg: k.Fg, ic: icPause, interactive: true}
	case mark == store.MarkPartial:
		r := s.HitRecord(h)
		total := store.MarkTotal(r, h.TrackCount)
		b.Label(locales.TilePartialLabel(h.Name, r.TracksDone, total))
		if pointed {
			b.Tooltip(locales.TilePartialTip(r.TracksDone, total))
		} else if total > 0 {
			look.text = fmt.Sprintf("%d/%d", r.TracksDone, total)
		}
		look.interactive = true
	case mark == store.MarkDone:
		// The check gives way to the download again button under the
		// pointer, crossing over (doneCheck) rather than at once.
		b.Label(a.tileActionLabel(tileLabelInLibraryAgain, h.Name))
		if pointed {
			b.Tooltip(locales.ActionDownloadAgain())
		}
		look.interactive = true
		look.check = b.AnimateWith("check", pick[float32](pointed, 0, 1), 120*time.Millisecond, ui.EaseOut)
		look.ok = k.OK
	default:
		b.Label(a.tileActionLabel(tileLabelDownload, h.Name))
		look.interactive = true
	}
	// Only the download button waits for the pointer; a mark, and the
	// button of an album partly downloaded, stays.
	if look.text != "" {
		b.PaddingX(10)
	} else {
		b.Width(tileControlSize)
	}
	look.show(b, mark != store.MarkNone || shown || starting, mark == store.MarkNone)
	if a.fliesFrom(from) && look.op >= 0.01 {
		a.flySourceBadge(b, from, partMark, func() ui.Element { return look.copy(c) })
	}
	if b.Clicked() && !starting {
		switch {
		case mark == store.MarkActive && (h.Type == "album" || h.Type == "playlist"):
			a.openingFrom("hit:" + hk)
			a.OpenAlbum(h)
		case mark == store.MarkActive:
			a.openOrDownload(h)
		default:
			a.download(h)
		}
	}
	look.fill(c, b.Cursor(ui.CursorPointer))
}

// tileCorner is the round control in a tile's bottom corner, over its
// cover.
func tileCorner(c *ui.Context) ui.Element {
	return ui.ButtonBase(c.Key("control")).Size(tileControlSize, tileControlSize).Radius(radiusFull).Center().
		Absolute().Right(8).Bottom(8)
}

// markLook is how a tile's control looks: on glass, interactive while it
// is a button, or on bg with a shadow; its glyph, ic or a wait's ellipsis,
// in fg; and how opaque it is.
type markLook struct {
	bg                 ui.Color
	glass, interactive bool
	ic                 *ui.SVG
	text               string
	fg                 ui.Color
	op                 float32
	// check is how much an album in the library shows its check over the
	// button, on ok.
	check float32
	ok    ui.Color
}

// show styles b as m looks and sets how opaque it is: shown, at once, or
// easing to shown or gone where it waits for the pointer (wait).
func (m *markLook) show(b ui.Element, shown, wait bool) {
	m.style(b)
	m.op = 1
	if wait {
		m.op = b.AnimateWith("shown", pick[float32](shown, 1, 0), 120*time.Millisecond, ui.EaseOut)
	}
	b.Opacity(m.op).Hidden(m.op < 0.01)
}

// fill draws m's glyph and check in b.
func (m markLook) fill(c *ui.Context, b ui.Element) {
	b.Children(func() {
		m.glyph(c)
		m.doneCheck(c)
	})
}

func (m markLook) style(el ui.Element) {
	if m.glass {
		el.Material(glass.Glass{Interactive: m.interactive})
		return
	}
	el.Background(m.bg).Shadow(0, 2, 6, 0, ui.RGBA(0, 0, 0, 0.3))
}

func (m markLook) glyph(c *ui.Context) {
	if m.text != "" {
		mono(c, m.text, 11).FontWeight(700).TextColor(m.fg).SingleLine()
		return
	}
	if m.ic == nil {
		ui.Text(c, "…").FontSize(13).FontWeight(700).TextColor(m.fg)
		return
	}
	ui.Icon(c, m.ic).FontSize(15).TextColor(m.fg)
}

// doneCheck is the check of an album in the library, as much as it shows,
// over the control.
func (m markLook) doneCheck(c *ui.Context) {
	if m.check <= 0.001 {
		return
	}
	ui.Box(c).Absolute().Top(0).Left(0).Right(0).Bottom(0).Radius(radiusFull).Center().Background(m.ok).
		Shadow(0, 2, 6, 0, ui.RGBA(0, 0, 0, 0.3)).Opacity(m.check).
		Children(func() { ui.Icon(c, icCheck).FontSize(15).TextColor(ui.RGB(255, 255, 255)) })
}

// copy builds the control again as it looks, for the flight to carry.
func (m markLook) copy(c *ui.Context) ui.Element {
	el := ui.Box(c).Height(tileControlSize).MinWidth(tileControlSize).Radius(radiusFull).Center().Opacity(m.op)
	if m.text != "" {
		el.PaddingX(9)
	} else {
		el.Width(tileControlSize)
	}
	m.style(el)
	el.Children(func() {
		m.glyph(c)
		m.doneCheck(c)
	})
	return el
}

// songGrid lays songs out as cards, rows filling width.
func (a *App) songGrid(c *ui.Context, k *Tokens, hits []client.SearchHit, sel *client.SearchHit, width float32) {
	cols := songColumns(width)
	cw := gridCellWidth(width, songGap, cols)
	var pbTracks []player.Track
	if a.PlaybackOn() {
		sf := a.Store.SearchRegion()
		pbTracks = make([]player.Track, 0, len(hits))
		for _, h := range hits {
			pbTracks = append(pbTracks, searchSongTrack(h, sf))
		}
	}
	ui.Row(c).Width(width).Wrap().Gap(songGap).Children(func() {
		for i, h := range hits {
			a.songCard(c, k, h, i, pbTracks, a.tileKey("songs", i), sel, cw)
		}
	})
}

// songCard is a song: its cover, title, artist and album, and its mark or
// download button.
func (a *App) songCard(c *ui.Context, k *Tokens, h client.SearchHit, idx int, pbTracks []player.Track, key string, sel *client.SearchHit, width float32) {
	s := a.Store
	hk := a.hitKey(h)
	on := sel != nil && a.hitKey(*sel) == hk
	card := ui.Row(c.Key(key)).Width(width).Height(songHeight).Padding(padTile).PaddingEnd(10).Gap(12).Radius(radiusTile).
		AlignItems(ui.Center).Background(k.Raise).Border(1, k.Line)
	card.Transition(a.hitMotion(c, card))
	if card.Hovered() {
		card.Background(k.Raise2)
	}
	if on {
		if a.keyedRing(c) {
			focusRing(card, radiusTile)
		}
		if a.searchReveal {
			card.ScrollIntoView()
			a.searchReveal = false
		}
	}
	card.Children(func() {
		mark, job := s.HitMark(h)
		openBtn := ui.ButtonBase(c.Key("open")).Grow(1).Shrink(1).MinWidth(0).Gap(12).AlignItems(ui.Center).Justify(ui.Start).
			Label(a.tileActionLabel(tileLabelOpen, h.Name)).Cursor(ui.CursorPointer)
		if openBtn.Clicked() {
			a.openingFrom("song:" + hk)
			a.openSongCard(h, mark, job)
		}
		openBtn.Children(func() {
			cover := widgets.Cover{Image: a.Art.Get(h.ArtworkURL, 96), Placeholder: hitPalette(h).Bg, Size: songHeight - 2*padTile, Radius: radiusControl, Color: 1}.Show(c)
			if !k.Dark {
				cover.Border(1, k.Line)
			}
			a.flySource(cover, "song:"+hk, partCover, "", radiusControl)
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(3).Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, h.Name).FontSize(13).FontWeight(600).Ellipsis("…").SingleLine().Shrink(1)
					if h.ContentRating == "explicit" {
						explicitBadge(c, k)
					}
				})
				ui.Text(c, a.songLine(h)).FontSize(12).TextColor(k.Muted).Ellipsis("…").SingleLine()
			})
		})
		if a.PlaybackOn() && idx >= 0 && idx < len(pbTracks) && h.ID != "" {
			isCur := a.Player.Current() != nil && a.Player.Current().ID == h.ID
			ic, lbl := icPlay, locales.PlaybackPlay()
			bg, fg := k.Raise2, k.Fg
			if isCur {
				bg, fg = k.Accent, k.AccentInk
				if a.Player.Playing() {
					ic, lbl = icPauseFill, locales.PlaybackPause()
				}
			}
			pb := ui.ButtonBase(c.Key("play")).Size(32, 32).Radius(radiusFull).Center().Shrink(0).
				Label(lbl).Tooltip(lbl).Cursor(ui.CursorPointer)
			if !isCur && pb.Hovered() {
				bg = k.Track
			}
			pb.Background(bg)
			if pb.Clicked() {
				if isCur {
					a.Player.TogglePlay()
				} else {
					a.Player.PlayTrack(pbTracks, idx)
				}
			}
			pb.Children(func() { ui.Icon(c, ic).FontSize(13).TextColor(fg) })
		}
		startedAt, startingOn := s.Search.Starting[hk]
		wait := waited(c, startingOn, startedAt)
		act := ui.ButtonBase(c.Key("action")).Size(32, 32).Radius(radiusFull).Center().Shrink(0).
			Transition(ui.ElementTransition{Colors: true, Animation: &orderMotion})
		var ic *ui.SVG
		fg := k.Fg
		switch {
		case mark == store.MarkDone:
			act.Background(k.OK).Label(locales.TileInLibraryOpenLabel()).Tooltip(locales.TileInLibrary())
			ic, fg = icCheck, ui.RGB(255, 255, 255)
			if act.Clicked() {
				a.openingFrom("song:" + hk)
				a.openSongPlace(h, job)
			}
		case mark == store.MarkPaused:
			bg := k.Raise2
			if act.Hovered() {
				bg = k.Track
			}
			act.Background(bg).Label(a.tileActionLabel(tileLabelPaused, h.Name)).Tooltip(locales.TilePausedClickResumeTip())
			ic = icPause
			if act.Clicked() {
				a.download(h)
			}
		case mark == store.MarkActive:
			act.Background(k.Accent).Label(locales.TileInQueueOpenLabel()).Tooltip(locales.TileInQueue())
			ic, fg = icDown, k.AccentInk
			if act.Clicked() {
				a.openingFrom("song:" + hk)
				a.OpenJob(job)
			}
		case wait:
			act.Background(k.Raise2).Label(locales.LinkStarting()).Tooltip(locales.LinkStarting())
			fg = k.Muted
		default:
			bg := k.Raise2
			if act.Hovered() {
				bg = k.Track
			}
			act.Background(bg).Label(a.tileActionLabel(tileLabelDownload, h.Name)).Tooltip(locales.ActionDownload())
			ic = icDown
			if act.Clicked() && !startingOn {
				a.download(h)
			}
		}
		act.Cursor(ui.CursorPointer).Children(func() {
			if ic == nil {
				ui.Text(c, "…").FontSize(13).FontWeight(700).TextColor(fg)
				return
			}
			ui.Icon(c, ic).FontSize(15).TextColor(fg)
		})
	})
}

func explicitBadge(c *ui.Context, k *Tokens) ui.Element {
	return ui.Box(c).Size(15, 15).Radius(radiusInner).Background(k.Faint.Alpha(0.35)).Center().Children(func() {
		ui.Text(c, "E").FontSize(9.5).FontWeight(700).TextColor(k.Fg)
	})
}

// tileFacts is a tile's line of facts: an album's artist and year, an
// artist's genre.
func tileFacts(h client.SearchHit) []string {
	var out []string
	if h.Type == "artist" {
		if h.Genre != "" {
			out = append(out, h.Genre)
		}
		return out
	}
	if h.ArtistName != "" {
		out = append(out, h.ArtistName)
	}
	if h.Type == "album" {
		if label := releaseKindBadge(h); label != "" {
			out = append(out, label)
		}
	}
	if len(h.ReleaseDate) >= 4 {
		out = append(out, h.ReleaseDate[:4])
	}
	return out
}

// releaseKindBadge returns a concise release-type tag for an album tile.
// When the backend provided the native Apple Music shelf (ReleaseKind), it
// takes precedence over title-suffix heuristics so Live albums, Compilations,
// Appears On and un-hyphenated EPs (e.g. "ninelie EP") are labeled accurately.
func releaseKindBadge(h client.SearchHit) string {
	switch h.ReleaseKind {
	case domain.ArtistIncludeAlbums:
		return ""
	case domain.ArtistIncludeSingles:
		if kind, _ := store.AlbumKind(h.Name); kind == "EP" {
			return locales.KindEP()
		}
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(h.Name)), " ep") {
			return locales.KindEP()
		}
		return locales.KindSingle()
	case domain.ArtistIncludeLive:
		return locales.KindLive()
	case domain.ArtistIncludeCompilations:
		return locales.KindCompilation()
	case domain.ArtistIncludeAppearsOn:
		// Appears On only renders inside its dedicated shelf and already carries
		// the primary artist name, so repeating "Appears On" truncates the year.
		return ""
	}
	if kind, _ := store.AlbumKind(h.Name); kind != "Album" {
		return locales.MediaKind(kind)
	}
	return ""
}

// hitName is what a hit is called: an album's title without its kind's
// suffix (store.AlbumKind), as everywhere else.
func hitName(h client.SearchHit) string {
	if h.Type == "album" {
		_, name := store.AlbumKind(h.Name)
		return name
	}
	return h.Name
}

// hitFacts is a song card's line of facts: its artist, album and length.
func hitFacts(h client.SearchHit) []string {
	var out []string
	_, album := store.AlbumKind(h.AlbumName)
	for _, v := range []string{h.ArtistName, album} {
		if v != "" {
			out = append(out, v)
		}
	}
	if h.DurationMS > 0 {
		out = append(out, format.Duration(time.Duration(h.DurationMS)*time.Millisecond))
	}
	return out
}

// qualityHints names what a hit's audio traits promise, best lossless
// first, then Atmos, as the web console does.
func qualityHints(traits []string) []string {
	has := map[string]bool{}
	for _, t := range traits {
		has[t] = true
	}
	var out []string
	switch {
	case has["hi-res-lossless"]:
		out = append(out, "Hi-Res Lossless")
	case has["lossless"]:
		out = append(out, "Lossless")
	}
	if has["atmos"] {
		out = append(out, "Dolby Atmos")
	}
	return out
}

func localizeQualityHint(h string) string {
	switch h {
	case "Hi-Res Lossless":
		return locales.QualityHiResLossless()
	case "Lossless":
		return locales.QualityLossless()
	case "Dolby Atmos":
		return locales.QualityDolbyAtmos()
	default:
		return h
	}
}

// shortHints is the chip on a tile's cover: the best quality in short, and
// Atmos beside it on a tile wide enough.
func shortHints(traits []string, size float32) string {
	hints := qualityHints(traits)
	if len(hints) > 1 && size < 180 {
		hints = hints[:1]
	}
	for i, h := range hints {
		switch h {
		case "Hi-Res Lossless":
			hints[i] = locales.QualityHiRes()
		case "Lossless":
			hints[i] = locales.QualityLossless()
		case "Dolby Atmos":
			hints[i] = locales.QualityAtmos()
		}
	}
	return strings.Join(hints, " · ")
}

func hitPalette(h client.SearchHit) Palette {
	return ParsePalette(h.ArtworkBgColor, h.ArtworkTextColor1, h.ArtworkTextColor2, h.ArtworkTextColor3, h.ArtworkTextColor4)
}

// skeletonGroups stand for the first answer of a term while it loads: the
// overview's albums and songs at the sizes and counts they will take.
func skeletonGroups(c *ui.Context, k *Tokens, width float32) {
	ui.Column(c).Gap(32).Children(func() {
		ui.Column(c.Key("albums")).Gap(14).Children(func() {
			skeleton(c, k, 72, 14).Margin(8, 0)
			skeletonTiles(c, k, width, 0)
		})
		ui.Column(c.Key("songs")).Gap(14).Children(func() {
			skeleton(c, k, 64, 14).Margin(8, 0)
			cols := songColumns(width)
			cw := (width - songGap*float32(cols-1)) / float32(cols)
			ui.Row(c).Width(width).Wrap().Gap(songGap).Children(func() {
				for i := range overviewCount("songs", width) {
					ui.Row(c.Key(i)).Width(cw).Height(songHeight).Padding(padTile).Gap(12).Radius(radiusTile).AlignItems(ui.Center).
						Background(k.Raise).Border(1, k.Line).Children(func() {
						skeleton(c, k, songHeight-2*padTile, songHeight-2*padTile).Radius(radiusControl)
						ui.Column(c).Grow(1).Gap(8).Children(func() {
							skeleton(c, k, float32(110+(i*37)%60), 10)
							skeleton(c, k, float32(150+(i*53)%70), 8)
						})
					})
				}
			})
		})
	})
}

// skeletonTiles is a row of tiles while they load; n 0 fills the row.
func skeletonTiles(c *ui.Context, k *Tokens, width float32, n int) {
	size := tileSize(width, 0)
	if fit := tileColumns(width); n == 0 || n > fit {
		n = fit
	}
	ui.Row(c).Gap(tileGap).Children(func() {
		for i := range n {
			ui.Column(c.Key(i)).Width(size).Gap(10).Children(func() {
				skeleton(c, k, size, size).Radius(radiusCover)
				skeleton(c, k, size*0.7, 10)
				skeleton(c, k, size*0.45, 8)
			})
		}
	})
}

// openSongCard opens a clicked song card's active job, downloaded place, or
// parent album page when its URL carries an album id, else downloads it.
func (a *App) openSongCard(h client.SearchHit, mark store.MarkState, job string) {
	switch mark {
	case store.MarkActive:
		if job != "" {
			a.OpenJob(job)
			return
		}
	case store.MarkDone:
		a.openSongPlace(h, job)
		return
	}
	if u, err := applemusic.ParseWithAlbumTrackMode(h.URL, "album"); err == nil && u.Type == applemusic.TypeAlbum && u.ID != "" {
		a.OpenAlbum(client.SearchHit{
			Type: "album", ID: u.ID, Name: firstNonEmptyStr(h.AlbumName, h.Name), ArtistName: h.ArtistName, ArtistID: h.ArtistID,
			ArtworkURL: h.ArtworkURL, ArtworkBgColor: h.ArtworkBgColor, ArtworkTextColor1: h.ArtworkTextColor1,
			ArtworkTextColor2: h.ArtworkTextColor2, ArtworkTextColor3: h.ArtworkTextColor3, ArtworkTextColor4: h.ArtworkTextColor4,
		})
		return
	}
	a.download(h)
}

// openSongPlace opens what a song in the library opens: the run this app
// finished for it, else its album's page.
func (a *App) openSongPlace(h client.SearchHit, job string) {
	if job != "" {
		a.OpenJob(job)
		return
	}
	if r := a.Store.HitRecord(h); r != nil && r.Kind == domain.ResourceAlbum {
		a.OpenAlbum(client.SearchHit{Type: "album", ID: r.ID, Name: h.AlbumName, ArtistName: h.ArtistName, ArtistID: h.ArtistID, ArtworkURL: h.ArtworkURL,
			ArtworkBgColor: h.ArtworkBgColor, ArtworkTextColor1: h.ArtworkTextColor1, ArtworkTextColor2: h.ArtworkTextColor2,
			ArtworkTextColor3: h.ArtworkTextColor3, ArtworkTextColor4: h.ArtworkTextColor4, Resource: r})
	}
}
