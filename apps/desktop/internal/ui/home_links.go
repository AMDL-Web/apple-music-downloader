package ui

import (
	"cmp"
	"strings"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/applemusic"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// The dock, the glass bar that starts the pasted links.
const (
	dockHeight = 64
	// dockBottom is the room under it.
	dockBottom = 20
	// dockPad is the room inside it around its pill button.
	dockPad = 8
)

// linkCards preview the pasted links before they start: one row per link,
// as wide as the field above them, with its catalog cover and facts and
// whether it can start.
func (a *App) linkCards(c *ui.Context, k *Tokens, width float32) {
	ui.Column(c).Width(width).Gap(12).Children(func() {
		for _, l := range a.Store.Omni.Links {
			a.linkCard(c, k, l, width)
		}
	})
}

func (a *App) linkCard(c *ui.Context, k *Tokens, l *store.Link, width float32) {
	s := a.Store
	lk := l.Lookup
	open := a.linkOpenAction(l)
	ui.Row(c.Key(l.URL)).Width(width).Padding(padTile).PaddingEnd(10).Gap(12).Radius(radiusTile).AlignItems(ui.Center).
		Background(k.Raise).Border(1, k.Line).Children(func() {
		pal := ParsePalette(lk.ArtworkBgColor, lk.ArtworkTextColor1, lk.ArtworkTextColor2, lk.ArtworkTextColor3, lk.ArtworkTextColor4)
		if l.State == store.LinkReady {
			drawCover := func() {
				cover := widgets.Cover{Image: a.Art.Get(lk.ArtworkURL, 128), Placeholder: pal.Bg, Size: 64, Radius: radiusControl, Color: 1}.Show(c)
				if !k.Dark {
					cover.Border(1, k.Line)
				}
			}
			if open != nil {
				lbl := locales.LinkOpen(title(l))
				btn := ui.ButtonBase(c.Key("open-cover")).Size(64, 64).Radius(radiusControl).Label(lbl).Tooltip(lbl).Cursor(ui.CursorPointer)
				if btn.Clicked() {
					open()
				}
				btn.Children(drawCover)
			} else {
				drawCover()
			}
		} else {
			ic := icLink
			if strings.Contains(l.URL, "/music-video/") {
				ic = icVideo
			}
			ui.Box(c).Size(64, 64).Radius(radiusControl).Background(k.Raise2).Center().Children(func() {
				ui.Icon(c, ic).FontSize(20).TextColor(k.Faint)
			})
		}
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(4).Children(func() {
			title, meta := linkText(l)
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, title).FontSize(13.5).FontWeight(600).Ellipsis("…").SingleLine().Shrink(1)
				if lk.ContentRating == "explicit" {
					explicitBadge(c, k)
				}
			})
			metaText(c, meta, 11).TextColor(k.Faint).Ellipsis("…").SingleLine()
			if why := refused(s, l); why != "" {
				ui.Text(c, why).FontSize(12).TextColor(k.Bad).Ellipsis("…").SingleLine()
			}
		})
		switch {
		case l.State == store.LinkPending && s.Client() == nil:
			pill(c, k, pillWait, nil, locales.LinkNotConnected())
		case l.State == store.LinkPending:
			pill(c, k, pillWait, nil, locales.LinkLookingUp())
		case l.State == store.LinkUnsupported:
			pill(c, k, pillBad, icCross, locales.LinkNotSupported())
		case l.State == store.LinkFailed:
			pill(c, k, pillBad, icCross, locales.LinkNotFound())
		case s.Running(l) != nil:
			pill(c, k, pillWarn, icWarn, locales.LinkAlreadyRunning())
		case s.Held(l):
			if open != nil {
				btn := ui.ButtonBase(c.Key("open-held")).Radius(radiusInner).Label(locales.LinkOpenInLibrary(title(l))).Tooltip(locales.LinkOpenInLibraryTip()).Cursor(ui.CursorPointer)
				if btn.Clicked() {
					open()
				}
				btn.Children(func() { pill(c, k, pillWait, icCheck, locales.LinkInYourLibrary()) })
			} else {
				pill(c, k, pillWait, icCheck, locales.LinkInYourLibrary())
			}
		case refused(s, l) != "":
			pill(c, k, pillBad, icCross, locales.LinkRefused())
		default:
			pill(c, k, pillOK, icCheck, locales.LinkReady())
		}
		rm := ui.ButtonBase(c.Key("remove")).Size(28, 28).Radius(radiusFull).Center().Label(locales.LinkRemove(title(l)))
		if rm.Hovered() {
			rm.Background(k.Track)
		}
		if rm.Clicked() {
			a.removeLink(l.URL)
		}
		rm.Cursor(ui.CursorPointer).Children(func() { ui.Icon(c, icCross).FontSize(13).TextColor(k.Muted) })
	})
}

// linkOpenAction returns an action that opens a resolved link card's album or
// playlist page (or a downloaded song's album page), or nil when none applies.
func (a *App) linkOpenAction(l *store.Link) func() {
	if l.State != store.LinkReady {
		return nil
	}
	lk := l.Lookup
	switch lk.Type {
	case "album", "playlist":
		if lk.ID == "" {
			return nil
		}
		artistID := ""
		if lk.Type == "album" {
			artistID = cmp.Or(lk.ArtistID, applemusic.ArtistIDFromURL(lk.ArtistURL))
		}
		hit := client.SearchHit{
			Type: lk.Type, ID: lk.ID, Name: lk.Title, ArtistName: firstNonEmptyStr(lk.ArtistName, lk.CuratorName),
			ArtistID: artistID,
			URL:      l.URL, ArtworkURL: lk.ArtworkURL, ArtworkBgColor: lk.ArtworkBgColor,
			ArtworkTextColor1: lk.ArtworkTextColor1, ArtworkTextColor2: lk.ArtworkTextColor2,
			ArtworkTextColor3: lk.ArtworkTextColor3, ArtworkTextColor4: lk.ArtworkTextColor4,
			TrackCount: lk.TrackCount, ContentRating: lk.ContentRating, Resource: lk.Resource,
		}
		return func() { a.OpenAlbum(hit) }
	case "song":
		if lk.Resource != nil && lk.Resource.Kind == domain.ResourceAlbum && lk.Resource.ID != "" {
			hit := client.SearchHit{
				Type: "album", ID: lk.Resource.ID, Name: lk.Title, ArtistName: lk.ArtistName,
				ArtistID:   cmp.Or(lk.ArtistID, applemusic.ArtistIDFromURL(lk.ArtistURL)),
				ArtworkURL: lk.ArtworkURL, ArtworkBgColor: lk.ArtworkBgColor,
				ArtworkTextColor1: lk.ArtworkTextColor1, ArtworkTextColor2: lk.ArtworkTextColor2,
				ArtworkTextColor3: lk.ArtworkTextColor3, ArtworkTextColor4: lk.ArtworkTextColor4,
				Resource: lk.Resource,
			}
			return func() { a.OpenAlbum(hit) }
		}
	case "artist":
		if lk.ID == "" {
			return nil
		}
		hit := client.SearchHit{
			Type: "artist", ID: lk.ID, Name: firstNonEmptyStr(lk.Title, lk.ArtistName),
			URL: firstNonEmptyStr(lk.ArtistURL, l.URL), Genre: lk.Genre,
			ArtworkURL: lk.ArtworkURL, ArtworkBgColor: lk.ArtworkBgColor,
			ArtworkTextColor1: lk.ArtworkTextColor1, ArtworkTextColor2: lk.ArtworkTextColor2,
			ArtworkTextColor3: lk.ArtworkTextColor3, ArtworkTextColor4: lk.ArtworkTextColor4,
		}
		sf := lk.Storefront
		return func() { a.openArtistDirect(hit, sf) }
	}
	return nil
}

func title(l *store.Link) string {
	t, _ := linkText(l)
	return t
}

// removeLink takes url out of the field, which keeps the other links one
// to a line.
func (a *App) removeLink(url string) {
	var rest []string
	for _, l := range a.Store.Omni.Links {
		if l.URL != url {
			rest = append(rest, l.URL)
		}
	}
	a.Store.SetOmniText(strings.Join(rest, "\n"))
}

// linkText is a link card's title and its line of facts.
func linkText(l *store.Link) (title, meta string) {
	lk := l.Lookup
	if l.State != store.LinkReady {
		u := l.URL
		if i := strings.Index(u, "music.apple.com/"); i >= 0 {
			u = u[i+len("music.apple.com/"):]
		}
		switch l.State {
		case store.LinkUnsupported:
			if strings.Contains(l.URL, "/music-video/") {
				return locales.LinkMusicVideo(), u
			}
			return locales.LinkNotDownloadable(), u
		case store.LinkFailed:
			errText := strings.TrimPrefix(l.Err, "read Apple Music catalog: ")
			if errText == "" {
				errText = locales.LinkCouldNotLookUp()
			}
			return u, errText
		}
		return locales.LinkLookingUp(), u
	}
	parts := []string{}
	if by := firstNonEmptyStr(lk.ArtistName, lk.CuratorName); by != "" {
		parts = append(parts, by)
	}
	title, kind := lk.Title, lk.Type
	if kind == "album" {
		kind, title = store.AlbumKind(title)
	}
	parts = append(parts, locales.MediaKind(kind))
	if lk.TrackCount > 0 {
		parts = append(parts, locales.CountTracks(lk.TrackCount))
	}
	parts = append(parts, lk.Storefront)
	return title, strings.Join(parts, " · ")
}

// refused is the backend's reason for not starting l in the last submit,
// or "".
func refused(s *store.Store, l *store.Link) string {
	r := s.Omni.Result
	if r == nil {
		return ""
	}
	for _, res := range r.Results {
		if res.URL == l.URL && res.Error != nil {
			return res.Error.Message
		}
	}
	return ""
}

// dockShown reports whether home shows the dock: while links are pasted and
// no artist page is open over them.
func (a *App) dockShown() bool {
	return a.Screen == ScreenHome && len(a.Store.Omni.Links) > 0 && a.Store.Search.Artist.ID == ""
}

// dock is the glass bar over home's cards: what will start on the left,
// the one button on the right.
func (a *App) dock(c *ui.Context, k *Tokens, width float32) {
	s := a.Store
	start := s.Startable()
	tracks, kinds := 0, map[string]int{}
	for _, l := range start {
		tracks += l.Lookup.TrackCount
		kinds[l.Lookup.Type]++
	}
	var running, unsupported, failed, held int
	for _, l := range s.Omni.Links {
		switch {
		case l.State == store.LinkUnsupported:
			unsupported++
		case l.State == store.LinkFailed:
			failed++
		case s.Running(l) != nil:
			running++
		case s.Held(l):
			held++
		}
	}
	ui.Row(c.Key("dock-lane")).Absolute().Left(0).Right(0).Bottom(dockBottom).Justify(ui.Center).PassThrough().Children(func() {
		bar := ui.Row(c.Key("dock")).Width(width).Height(dockHeight).Padding(dockPad).PaddingStart(14).Gap(12).Radius(radiusFull).
			AlignItems(ui.Center).Material(glass.Glass{}).Border(1, k.Line)
		bar.Shadow(0, 18, 40, -14, ui.RGBA(0, 0, 0, 0.4))
		bar.Children(func() {
			ui.Row(c).Children(func() {
				for i, l := range start {
					if i == 3 {
						break
					}
					pal := ParsePalette(l.Lookup.ArtworkBgColor, "", "", "", "")
					cv := widgets.Cover{Image: a.Art.Get(l.Lookup.ArtworkURL, 72), Placeholder: pal.Bg, Size: 36, Radius: radiusControl, Color: 1}.Show(c)
					if i > 0 {
						cv.Margin(0, 0, 0, -12)
					}
					cv.Border(1.5, k.Raise)
				}
			})
			ui.Column(c).Shrink(1).MinWidth(0).Gap(1).Children(func() {
				ui.Text(c, summaryText(kinds, tracks)).FontSize(13.5).FontWeight(650).SingleLine().Ellipsis("…")
				var notes []string
				if running > 0 {
					notes = append(notes, locales.LinkSummaryAlreadyRunning(running))
				}
				if held > 0 {
					notes = append(notes, locales.LinkSummaryInLibrary(held))
				}
				if unsupported > 0 {
					notes = append(notes, locales.LinkSummaryNotSupported(unsupported))
				}
				if failed > 0 {
					notes = append(notes, locales.LinkSummaryNotFound(failed))
				}
				if pending := len(s.Omni.Links) - len(start) - running - unsupported - failed - held; pending > 0 {
					notes = append(notes, locales.LinkSummaryNotReady(pending))
				}
				if len(notes) > 0 {
					metaText(c, strings.Join(notes, " · "), 11).TextColor(k.Muted).SingleLine().Ellipsis("…")
				}
			})
			ui.Spacer(c)
			text := locales.ActionDownload()
			if n := len(start); n > 0 {
				text = locales.LinkDownloadWithNoun(summaryNoun(kinds, n))
			}
			// A submit that answers within a frame shows no Starting… and no
			// dimmed button.
			wait := waited(c, s.Omni.Submitting, s.Omni.SubmitSince)
			if wait {
				text = locales.LinkStarting()
			}
			ready := len(start) > 0 && !wait
			// A minimum width keeps the button's edge still as its words change.
			b := ui.ButtonBase(c.Key("go")).Height(dockHeight - 2*dockPad).MinWidth(180).PaddingX(20).Gap(10).Radius(radiusFull).
				AlignItems(ui.Center).Justify(ui.Center).Background(k.Pill).Disabled(!ready).Label(text)
			if !ready {
				b.Opacity(0.45)
			} else if b.Hovered() {
				b.Opacity(0.92)
			}
			if b.Clicked() && !s.Omni.Submitting {
				s.Submit()
			}
			b.Cursor(ui.CursorPointer).Children(func() {
				ui.Text(c, text).FontSize(14).FontWeight(650).TextColor(k.PillInk).SingleLine()
				mono(c, submitLabel, 11).TextColor(k.PillInk.Alpha(0.6))
			})
		})
	})
}

// summaryText sums up what will start: "1 album · 12 tracks".
func summaryText(kinds map[string]int, tracks int) string {
	n := 0
	for _, v := range kinds {
		n += v
	}
	if n == 0 {
		return locales.LinkNothingReady()
	}
	s := summaryNoun(kinds, n)
	if tracks > 0 {
		return locales.LinkSummaryWithTracks(s, locales.CountTracks(tracks))
	}
	return s
}

// summaryNoun names n links by their type when they share one: "2 albums",
// else "3 links".
func summaryNoun(kinds map[string]int, n int) string {
	if len(kinds) == 1 {
		for t := range kinds {
			return locales.CountByType(t, n)
		}
	}
	return locales.CountLinks(n)
}

func firstNonEmptyStr(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
