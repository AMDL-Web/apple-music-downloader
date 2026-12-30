package ui

import (
	"cmp"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/SyngUp/amcore-hiro-go/player"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// replayMonogram returns 1-2 deterministic uppercase characters for an entity
// when Apple's artwork is missing or returns 404.
func replayMonogram(name string) string {
	fields := strings.Fields(strings.TrimSpace(name))
	if len(fields) == 0 {
		return "♪"
	}
	if len(fields) >= 2 {
		r1 := firstGraphicRune(fields[0])
		r2 := firstGraphicRune(fields[1])
		if r1 != 0 && r2 != 0 && r1 < 128 && r2 < 128 {
			return strings.ToUpper(string([]rune{r1, r2}))
		}
	}
	runes := []rune(fields[0])
	if len(runes) == 0 {
		return "♪"
	}
	if runes[0] >= 128 {
		return string(runes[:1])
	}
	if len(runes) >= 2 {
		return strings.ToUpper(string(runes[:2]))
	}
	return strings.ToUpper(string(runes[:1]))
}

func firstGraphicRune(s string) rune {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
	}
	for _, r := range s {
		return r
	}
	return 0
}

// replayArtwork renders Replay entity artwork with a fallback chain:
// primary ArtworkURL -> FallbackArtworkURL -> deterministic period-tinted
// initials monogram (zero broken images even on 404 artist portraits).
func (a *App) replayArtwork(ref domain.ReplayMediaRef, size, radius float32, periodID string, year int, motionMaster string) {
	c := ui.Current()
	accent := replayAccentColor(periodID, year, a.isDark(c))
	bg := accent.Alpha(0.18)
	if ref.ArtworkColors != nil && ref.ArtworkColors.Bg != "" {
		if pal := ParsePalette(ref.ArtworkColors.Bg, "", "", "", ""); pal.OK {
			bg = pal.Bg.Alpha(0.32)
		}
	}
	monogram := replayMonogram(ref.Name)
	px := max(128, int(size*2))
	primary := strings.TrimSpace(ref.ArtworkURL)
	fallback := strings.TrimSpace(ref.FallbackArtworkURL)
	if primary == "" {
		primary, fallback = fallback, ""
	}
	if fallback == primary {
		fallback = ""
	}
	fontSize := max(11, size*0.32)
	ui.Box().Style(
		style.Width(size), style.Height(size),
		style.Radius(radius), style.Overflow(style.Clip),
		style.Background(bg),
		style.Align(style.Center), style.Justify(style.Center),
		style.NoShrink(true),
	).Children(func() {
		ui.Text(monogram).Style(
			style.FontSize(fontSize),
			style.FontWeight(700),
			style.TextColor(adaptiveInk.Fg.Alpha(0.82)),
			style.SingleLine(true),
		)
		if fallback != "" {
			ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0)).Children(func() {
				widgets.ShowCover(func() widgets.Cover {
					return widgets.Cover{
						ArtTemplate:     fallback,
						ArtPx:           px,
						HoldArt:         a.holdArt,
						ArtKey:          artKey,
						UpdateArtSource: a.updateArtSource,
						EntityKey:       "replay-fb:" + ref.Type + ":" + ref.ID,
						Placeholder:     style.Transparent,
						Size:            size,
						Radius:          radius,
						Color:           1,
					}
				})
			})
		}
		if primary != "" || motionMaster != "" {
			ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0)).Children(func() {
				widgets.ShowCover(func() widgets.Cover {
					var video *ui.VideoPlayer
					if motionMaster != "" {
						video = a.motionPlayer(motionMaster)
					}
					return widgets.Cover{
						ArtTemplate:     primary,
						ArtPx:           px,
						HoldArt:         a.holdArt,
						ArtKey:          artKey,
						UpdateArtSource: a.updateArtSource,
						EntityKey:       "replay:" + ref.Type + ":" + ref.ID,
						Placeholder:     style.Transparent,
						Size:            size,
						Radius:          radius,
						Color:           1,
						Border:          uikit.LightCoverBorder(),
						Video:           video,
						HoldVideo:       a.holdMotion,
					}
				})
			})
		}
	})
}

func (a *App) replayMilestoneArtwork(m domain.ReplayMilestone, size float32, periodID string, year int) {
	c := ui.Current()
	dark := a.isDark(c)
	artURL := strings.TrimSpace(m.ArtworkDarkURL)
	if !dark && strings.TrimSpace(m.ArtworkLightURL) != "" {
		artURL = strings.TrimSpace(m.ArtworkLightURL)
	}
	if artURL == "" {
		artURL = cmp.Or(strings.TrimSpace(m.ArtworkDarkURL), strings.TrimSpace(m.ArtworkLightURL))
	}
	accent := replayAccentColor(periodID, year, dark)
	ui.Box().Style(
		style.Width(size), style.Height(size),
		style.Radius(radiusControl), style.Overflow(style.Clip),
		style.Background(accent.Alpha(0.14)),
		style.Align(style.Center), style.Justify(style.Center),
		style.NoShrink(true),
	).Children(func() {
		ui.Icon(icReplay).Style(style.FontSize(size*0.36), style.TextColor(accent))
		if artURL != "" {
			ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0)).Children(func() {
				widgets.ShowCover(func() widgets.Cover {
					return widgets.Cover{
						ArtTemplate:     artURL,
						ArtPx:           max(128, int(size*2)),
						HoldArt:         a.holdArt,
						ArtKey:          artKey,
						UpdateArtSource: a.updateArtSource,
						EntityKey:       "replay-ms:" + m.ID,
						Placeholder:     style.Transparent,
						Size:            size,
						Radius:          radiusControl,
						Color:           1,
					}
				})
			})
		}
	})
}

func replayMediaTypeNormalized(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "songs", "song", "song-period-summaries", "monthly-song-period-summaries":
		return "song"
	case "artists", "artist", "artist-period-summaries":
		return "artist"
	case "albums", "album", "album-period-summaries":
		return "album"
	case "playlists", "playlist", "playlist-period-summaries":
		return "playlist"
	case "stations", "station", "station-period-summaries":
		return "station"
	case "genres", "genre", "genre-period-summaries":
		return "genre"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func (a *App) replayStorefront(sf string) string {
	if s := normalizeRouteStorefront(sf); s != "" {
		return s
	}
	if a.Store != nil {
		if idx := a.Store.Replay.Index.Data; idx != nil {
			if s := normalizeRouteStorefront(idx.Storefront); s != "" {
				return s
			}
		}
		return normalizeRouteStorefront(a.Store.SearchRegion())
	}
	return ""
}

func (a *App) replayMediaHit(ref domain.ReplayMediaRef, storefront string) client.SearchHit {
	typ := replayMediaTypeNormalized(ref.Type)
	sf := a.replayStorefront(storefront)
	rawURL := strings.TrimSpace(ref.URL)
	if rawURL == "" && ref.ID != "" && sf != "" {
		switch typ {
		case "album", "playlist", "artist", "song":
			rawURL = catalogEntityURL(typ, sf, ref.ID)
		}
	}
	artURL := cmp.Or(strings.TrimSpace(ref.ArtworkURL), strings.TrimSpace(ref.FallbackArtworkURL))
	h := client.SearchHit{
		Type:          typ,
		ID:            ref.ID,
		Name:          ref.Name,
		ArtistName:    ref.ArtistName,
		AlbumName:     ref.AlbumName,
		URL:           rawURL,
		ArtworkURL:    artURL,
		ContentRating: ref.ContentRating,
		Resource:      ref.Resource,
	}
	if ref.ArtworkColors != nil {
		h.ArtworkBgColor = ref.ArtworkColors.Bg
		h.ArtworkTextColor1 = ref.ArtworkColors.Text1
		h.ArtworkTextColor2 = ref.ArtworkColors.Text2
		h.ArtworkTextColor3 = ref.ArtworkColors.Text3
		h.ArtworkTextColor4 = ref.ArtworkColors.Text4
	}
	return h
}

func (a *App) replayPlaylistHit(pl *domain.ReplayPlaylistRef, storefront string) client.SearchHit {
	if pl == nil {
		return client.SearchHit{}
	}
	sf := a.replayStorefront(storefront)
	rawURL := strings.TrimSpace(pl.URL)
	if rawURL == "" && pl.ID != "" {
		if sf != "" {
			rawURL = "https://music.apple.com/" + sf + "/playlist/replay/" + pl.ID
		} else {
			rawURL = "https://music.apple.com/us/playlist/replay/" + pl.ID
		}
	}
	h := client.SearchHit{
		Type:       "playlist",
		ID:         pl.ID,
		Name:       cmp.Or(strings.TrimSpace(pl.Title), strings.TrimSpace(pl.Name)),
		ArtistName: pl.ArtistNames,
		URL:        rawURL,
		ArtworkURL: cmp.Or(strings.TrimSpace(pl.ArtworkURL), strings.TrimSpace(pl.SuperHeroWideURL)),
		Resource:   pl.Resource,
	}
	if pl.ArtworkColors != nil {
		h.ArtworkBgColor = pl.ArtworkColors.Bg
		h.ArtworkTextColor1 = pl.ArtworkColors.Text1
		h.ArtworkTextColor2 = pl.ArtworkColors.Text2
		h.ArtworkTextColor3 = pl.ArtworkColors.Text3
		h.ArtworkTextColor4 = pl.ArtworkColors.Text4
	}
	return h
}

func (a *App) openReplayArtist(ref domain.ReplayMediaRef, storefront string) {
	if ref.ID == "" {
		return
	}
	ref.Type = "artist"
	sf := a.replayStorefront(storefront)
	a.openArtistDirect(a.replayMediaHit(ref, sf), sf)
}

func (a *App) openReplayAlbum(ref domain.ReplayMediaRef, storefront string) {
	if ref.ID == "" {
		return
	}
	if replayMediaTypeNormalized(ref.Type) == "" {
		ref.Type = "album"
	}
	a.OpenAlbum(a.replayMediaHit(ref, storefront))
}

func (a *App) openReplayPlaylist(pl *domain.ReplayPlaylistRef, storefront string) {
	if pl == nil || pl.ID == "" {
		return
	}
	a.OpenAlbum(a.replayPlaylistHit(pl, storefront))
}

func (a *App) playReplaySong(ref domain.ReplayMediaRef, storefront string) {
	if a.Player == nil || !a.Player.Enabled() || ref.ID == "" {
		return
	}
	ref.Type = "song"
	h := a.replayMediaHit(ref, storefront)
	a.playSongSynced(h, a.activeReplayAccount(), a.replayStorefront(storefront), player.SyncAnchor{})
}

func (a *App) playReplayDashboardPlaylist(pl *domain.ReplayPlaylistRef, storefront string) {
	if a.Player == nil || !a.Player.Enabled() || pl == nil || pl.ID == "" {
		return
	}
	h := a.replayPlaylistHit(pl, storefront)
	a.playApplePage(h, store.PageSource{Account: a.activeReplayAccount()})
}

func (a *App) downloadReplayMedia(ref domain.ReplayMediaRef, storefront string) {
	if a.Store == nil || ref.ID == "" {
		return
	}
	h := a.replayMediaHit(ref, storefront)
	if h.URL == "" {
		return
	}
	a.openOrDownload(h)
	a.Sync()
}

func (a *App) downloadReplayPlaylist(pl *domain.ReplayPlaylistRef, storefront string) {
	if a.Store == nil || pl == nil || pl.ID == "" {
		return
	}
	h := a.replayPlaylistHit(pl, storefront)
	if h.URL == "" {
		return
	}
	a.openOrDownload(h)
	a.Sync()
}

// replayShelves renders all Replay Dashboard sections respecting ViewOrder,
// inserting the 12-month rhythm chart on yearly periods and pinning the Replay
// Playlist SuperHero at the bottom.
func (a *App) replayShelves(p *domain.ReplayPeriod, months *domain.ReplayMonthIndex) {
	isYear := strings.HasPrefix(p.ID, "year-") || strings.EqualFold(p.Period, "year")
	rendered := map[string]bool{}
	band := func(body func()) { a.replayPeriodBand(p.ID, body) }
	renderKey := func(raw string) {
		key := canonicalReplaySectionKey(raw)
		if key == "" || rendered[key] {
			return
		}
		rendered[key] = true
		switch key {
		case "top-artists":
			artists := p.TopArtists
			if (artists == nil || len(artists.Items) == 0) && len(p.AllTimeTopArtists) > 0 {
				artists = &domain.ReplayView{Name: "all-time-top-artists", Title: locales.ReplaySectionTopArtists(), Items: p.AllTimeTopArtists, Count: len(p.AllTimeTopArtists)}
			}
			if artists != nil && len(artists.Items) > 0 {
				band(func() { a.replayTopArtistsShelf(p, artists) })
			}
		case "top-songs":
			if p.TopSongs != nil && len(p.TopSongs.Items) > 0 {
				band(func() { a.replayTopSongsSection(p, p.TopSongs) })
			}
		case "top-albums":
			if p.TopAlbums != nil && len(p.TopAlbums.Items) > 0 {
				band(func() { a.replayTopAlbumsShelf(p, p.TopAlbums) })
			}
		case "monthly-rhythm":
			if isYear && months != nil && len(months.Months) > 0 {
				band(func() { a.replayMonthlyRhythmSection(p, months) })
			}
		case "top-artist-by-month":
			if p.TopArtistByMonth != nil && len(p.TopArtistByMonth.Items) > 0 {
				band(func() {
					a.replayMonthlyChampionsSection(p, replayShelfTitle(p.TopArtistByMonth, locales.ReplaySectionTopArtistByMonth()), p.TopArtistByMonth, "artist")
				})
			}
		case "top-song-by-month":
			if p.TopSongByMonth != nil && len(p.TopSongByMonth.Items) > 0 {
				band(func() {
					a.replayMonthlyChampionsSection(p, replayShelfTitle(p.TopSongByMonth, locales.ReplaySectionTopSongByMonth()), p.TopSongByMonth, "song")
				})
			}
		case "top-album-by-month":
			if p.TopAlbumByMonth != nil && len(p.TopAlbumByMonth.Items) > 0 {
				band(func() {
					a.replayMonthlyChampionsSection(p, replayShelfTitle(p.TopAlbumByMonth, locales.ReplaySectionTopAlbumByMonth()), p.TopAlbumByMonth, "album")
				})
			}
		case "top-genres":
			if p.TopGenres != nil && len(p.TopGenres.Items) > 0 {
				band(func() { a.replayTopGenresSection(p, p.TopGenres) })
			}
		case "year-comparison":
			if p.YearComparison != nil && len(p.YearComparison.Cards) > 0 {
				band(func() { a.replayYearComparisonSection(p, p.YearComparison) })
			}
		case "top-playlists":
			if p.TopPlaylists != nil && len(p.TopPlaylists.Items) > 0 {
				band(func() {
					a.replayTopMediaShelf(p, replayShelfTitle(p.TopPlaylists, locales.ReplaySectionTopPlaylists()), p.TopPlaylists, "playlist")
				})
			}
		case "top-stations":
			if p.TopStations != nil && len(p.TopStations.Items) > 0 {
				band(func() {
					a.replayTopMediaShelf(p, replayShelfTitle(p.TopStations, locales.ReplaySectionTopStations()), p.TopStations, "station")
				})
			}
		case "milestones":
			if p.Milestones != nil && len(p.Milestones.Milestones) > 0 {
				band(func() { a.replayMilestonesShelf(p, p.Milestones) })
			} else if len(p.HighestMilestones) > 0 {
				v := &domain.ReplayView{Name: "milestones", Title: locales.ReplaySectionMilestones(), Milestones: p.HighestMilestones}
				band(func() { a.replayMilestonesShelf(p, v) })
			}
		}
	}

	if len(p.ViewOrder) > 0 {
		for _, k := range p.ViewOrder {
			renderKey(k)
			if canonicalReplaySectionKey(k) == "top-albums" && isYear {
				renderKey("monthly-rhythm")
			}
		}
	}
	for _, k := range []string{
		"top-artists",
		"top-songs",
		"top-albums",
		"monthly-rhythm",
		"top-artist-by-month",
		"top-song-by-month",
		"top-album-by-month",
		"top-genres",
		"year-comparison",
		"top-playlists",
		"top-stations",
		"milestones",
	} {
		renderKey(k)
	}

	if p.Playlist != nil {
		band(func() { a.replayPlaylistSuperHero(p, p.Playlist) })
	}
}

func canonicalReplaySectionKey(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "top-artists", "top-artists-for-months", "all-time-top-artists":
		return "top-artists"
	case "top-songs", "top-songs-for-months":
		return "top-songs"
	case "top-albums", "top-albums-for-months":
		return "top-albums"
	case "monthly-rhythm":
		return "monthly-rhythm"
	case "top-artist-by-month":
		return "top-artist-by-month"
	case "top-song-by-month":
		return "top-song-by-month"
	case "top-album-by-month":
		return "top-album-by-month"
	case "top-genres":
		return "top-genres"
	case "year-summary-comparison", "year-comparison":
		return "year-comparison"
	case "top-playlists":
		return "top-playlists"
	case "top-stations":
		return "top-stations"
	case "milestones", "achieved-milestones", "achieved-and-in-progress-milestones":
		return "milestones"
	default:
		return ""
	}
}

func replayHighlightLabel(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "discovery":
		return locales.ReplayBadgeDiscovery()
	case "loyalty":
		return locales.ReplayBadgeLoyalty()
	case "comeback", "throwback":
		return locales.ReplayBadgeComeback()
	default:
		return ""
	}
}

func replayTopListenerTier(kinds []string) string {
	for _, raw := range kinds {
		k := strings.ToLower(strings.TrimSpace(raw))
		switch {
		case strings.Contains(k, "1000"):
			return locales.ReplayBadgeTop1000()
		case strings.Contains(k, "500"):
			return locales.ReplayBadgeTop500()
		case strings.Contains(k, "100"):
			return locales.ReplayBadgeTop100()
		}
	}
	return ""
}

// replayShelfTitle returns amdl's 4-locale section heading for every known
// standard Replay view so storefront-language server titles never leak across
// UI locales, falling back to view.Title only for unknown/unmapped views.
func replayShelfTitle(view *domain.ReplayView, fallback string) string {
	if view != nil {
		if key := canonicalReplaySectionKey(view.Name); key != "" {
			return replayViewTitleFor(key)
		}
	}
	if fallback != "" {
		return fallback
	}
	if view != nil {
		return cleanReplayDisplayText(view.Title)
	}
	return ""
}

// replayHighlightKindBadge renders a borderless full-capsule pill for section
// insight labels (Discovery / Loyalty / Comeback) matching amdl's capsule
// vocabulary with zero hard outline (U-01).
func replayHighlightKindBadge(label string) ui.Element {
	return uikit.Pill(uikit.PillWait, nil, label).Style(
		style.Height(style.Auto),
		style.Padding(2, 9),
		style.Radius(radiusFull),
		style.Background(adaptiveInk.Wash),
		style.Justify(style.Center),
		style.NoShrink(true),
	)
}

func (a *App) replaySectionHeader(title string, highlights []domain.ReplayViewHighlight, onSeeAll func()) {
	ui.Row().Style(
		style.Width(style.Fill),
		style.Padding(26, 0, 12, 0),
		style.Gap(12),
		style.Align(style.Center),
		style.Justify(style.SpaceBetween),
	).Children(func() {
		ui.Row().Style(style.Gap(10), style.Align(style.Center), style.MinWidth(0), style.Shrink(1)).Children(func() {
			uikit.Display(title, 18).Style(style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
			for i, h := range highlights {
				if lbl := replayHighlightLabel(h.Kind); lbl != "" {
					replayHighlightKindBadge(lbl).Key(i)
					break
				}
			}
		})
		if onSeeAll != nil {
			seeAll := ui.ButtonBase().Label(locales.ReplaySeeAll()).Group().Style(
				style.Height(28), style.Padding(0, 6), style.Gap(4),
				style.Radius(radiusControl), style.Align(style.Center),
				uikit.StPointerCursor,
				style.Pressed(style.Opacity(0.65)),
			)
			seeAll.OnClick(onSeeAll)
			seeAll.Children(func() {
				ui.Text(locales.ReplaySeeAll()).Style(
					style.FontSize(12.5), style.FontWeight(550),
					uikit.StGhostChildInk, style.SingleLine(true),
				)
				ui.Icon(icForward).Style(style.FontSize(12), uikit.StGhostChildInk)
			})
		}
	})
}

func (a *App) replayTopArtistsShelf(p *domain.ReplayPeriod, view *domain.ReplayView) {
	items := view.Items
	if len(items) == 0 {
		return
	}
	shown := items
	if len(shown) > 15 {
		shown = shown[:15]
	}
	var seeAll func()
	if view.Name != "" && (view.Next != "" || view.Count > len(shown) || len(items) > 10) {
		seeAll = func() { a.openReplayView(p.ID, view.Name) }
	}
	a.replaySectionHeader(replayShelfTitle(view, locales.ReplaySectionTopArtists()), view.Highlights, seeAll)

	uikit.ScrollXStrip("replay-top-artists-strip", func() {
		ui.Row().Style(style.Gap(18), style.Padding(4, 2, 8, 2), style.Align(style.Start)).Children(func() {
			for i, entry := range shown {
				e := entry
				tile := ui.ButtonBase().Key(fmt.Sprintf("artist-%d-%s", i, e.Item.ID)).
					Label(e.Item.Name).
					Style(
						style.Width(136),
						style.Direction(style.Vertical),
						style.Align(style.Center),
						style.Gap(8),
						style.Padding(6, 4),
						style.Radius(radiusTile),
						style.NoShrink(true),
						uikit.StPointerCursor,
						style.Hover(style.Background(adaptiveInk.Wash)),
						style.Pressed(style.Background(adaptiveInk.Track)),
					)
				tile.OnClick(func() { a.openReplayArtist(e.Item, p.Storefront) })
				tile.Children(func() {
					a.replayArtwork(e.Item, 128, radiusFull, p.ID, p.Year, "")
					ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(2)).Children(func() {
						// Latin and CJK names use different fallback-font metrics.
						// Keep the stat line and following shelf on the same baseline.
						ui.Text(e.Item.Name).Style(
							style.FontSize(13), style.FontWeight(600), style.LineHeight(1.5),
							style.TextColor(adaptiveInk.Fg),
							style.TextAlign(style.Center),
							style.SingleLine(true), style.Ellipsis("…"),
						)
						if e.ListenTimeInMinutes > 0 {
							uikit.MetaText(locales.ReplayCountMinutes(e.ListenTimeInMinutes), 11.5).Style(
								style.TextColor(adaptiveInk.Muted),
							)
						}
						if e.FirstListenYear > 0 {
							ui.Text(locales.ReplayInsightFirstHeard(strconv.Itoa(e.FirstListenYear))).Style(
								style.FontSize(11),
								style.TextColor(adaptiveInk.Faint),
								style.SingleLine(true), style.Ellipsis("…"),
							)
						}
						if tier := replayTopListenerTier(e.InsightKinds); tier != "" {
							tagEl, ink := uikit.TagBox(1, style.Color{})
							if len(e.InsightHistory) > 0 && e.InsightHistory[0].OccurrenceCount > 1 {
								tagEl.Tooltip(locales.ReplayInsightTopListenerTimes(e.InsightHistory[0].OccurrenceCount))
							}
							tagEl.Style(style.Margin(3, 0, 0, 0)).Children(func() {
								uikit.TagText(tier, ink)
							})
						}
					})
				})
			}
		})
	}).Style(style.Width(style.Fill))
}

func (a *App) replayTopSongsSection(p *domain.ReplayPeriod, view *domain.ReplayView) {
	items := view.Items
	if len(items) == 0 {
		return
	}
	limit := min(len(items), 10)
	var seeAll func()
	if view.Name != "" && (view.Next != "" || view.Count > limit || len(items) > limit) {
		seeAll = func() { a.openReplayView(p.ID, view.Name) }
	}
	a.replaySectionHeader(replayShelfTitle(view, locales.ReplaySectionTopSongs()), view.Highlights, seeAll)

	ui.Column().Key("replay-top-songs").Style(style.Width(style.Fill)).Children(func() {
		for i := range limit {
			a.replaySongRow(p.ID, p.Year, p.Storefront, items[i], i)
		}
	})
}

// Leave the column empty when Apple supplies no rank. The position in
// a filtered or paginated list need not be the position in the chart.
func replayRankColumn(rank int) {
	ui.Row().Style(style.Width(28), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		if rank > 0 {
			uikit.MetaText(strconv.Itoa(rank), 12).Style(style.TextColor(adaptiveInk.Faint))
		}
	})
}

func (a *App) replaySongRow(periodID string, year int, storefront string, e domain.ReplayEntry, idx int) {
	canPlay := a.Player != nil && a.Player.Enabled() && e.Item.ID != "" && !e.Item.Unavailable
	hit := a.replayMediaHit(e.Item, storefront)

	ui.Column().Key(fmt.Sprintf("song-%d-%s", idx, e.Item.ID)).Style(
		style.Width(style.Fill),
		style.Padding(trackInset, 0, trackInset, 0),
		style.BorderColor(adaptiveInk.Line),
		style.BorderWidth(0, 0, 1, 0),
	).Children(func() {
		row := ui.Row().Group().Style(
			uikit.StTrackRow,
			style.Width(style.Fill),
			style.MinHeight(trackRowHeight-2*trackInset),
			style.Gap(12),
			style.Hover(style.Background(adaptiveInk.Fg.Alpha(0.055))),
		)
		row.Children(func() {
			// Fixed numeric rank column (U-12: never replaced by a play icon).
			replayRankColumn(e.Rank)
			a.replayArtwork(e.Item, 40, radiusInner, periodID, year, "")
			// Title & artist metadata (click plays full lossless track when playable).
			body := ui.ButtonBase().Label(e.Item.Name).Style(
				style.Grow(1), style.Shrink(1), style.MinWidth(0),
				style.Direction(style.Vertical), style.Justify(style.Center), style.Gap(2),
				style.Align(style.Start),
				style.When(func() bool { return canPlay }, uikit.StPointerCursor),
			)
			if canPlay {
				body.OnClick(func() { a.playReplaySong(e.Item, storefront) })
			}
			body.Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.MinWidth(0)).Children(func() {
					ui.Text(e.Item.Name).Style(
						uikit.StRowTitle,
						style.TextColor(adaptiveInk.Fg),
						style.Shrink(1), style.MinWidth(0),
					)
					if strings.EqualFold(e.Item.ContentRating, "explicit") {
						uikit.ExplicitBadge()
					}
				})
				sub := strings.TrimSpace(e.Item.ArtistName)
				if e.PeakMonth > 0 {
					peak := locales.ReplayInsightPeakMonth(replayShortMonth(e.PeakMonth))
					if sub != "" {
						sub += " · " + peak
					} else {
						sub = peak
					}
				}
				if sub != "" {
					ui.Text(sub).Style(uikit.StRowSub, style.TextColor(adaptiveInk.Muted))
				}
			})

			// Right-aligned tabular play count.
			if e.PlayCount > 0 {
				uikit.MetaText(locales.ReplayCountPlays(e.PlayCount), 12).Style(
					style.TextColor(adaptiveInk.Muted),
					style.NoShrink(true),
				)
			}

			// Hover-revealed one-shot Play & Download controls (U-12).
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				if canPlay {
					playBtn := ui.ButtonBase().Key("play-" + e.Item.ID).
						Label(locales.ReplayActionPlayFull()).
						Tooltip(locales.ReplayActionPlayFull()).
						Style(uikit.StTrackDownloadBtn)
					playBtn.OnClick(func() { a.playReplaySong(e.Item, storefront) })
					playBtn.Children(func() {
						ui.Icon(icPlayerPlay).Style(style.FontSize(12), style.TextColor(adaptiveInk.Fg))
					})
				}
				if hit.URL != "" {
					done := e.Item.Resource != nil && (e.Item.Resource.SongState == domain.AudioDone || e.Item.Resource.State == domain.RecordComplete)
					if !done && a.Store != nil {
						if mark, _ := a.Store.HitMark(hit); mark == store.MarkDone {
							done = true
						}
					}
					dlLabel := locales.ActionDownload()
					dlIcon := icDown
					dlCol := adaptiveInk.Fg
					if done {
						dlLabel = locales.ActionDownloadAgain()
						dlIcon = icCheck
						dlCol = adaptiveInk.OK
					}
					dlBtn := ui.ButtonBase().Key("dl-"+e.Item.ID).
						Label(dlLabel).
						Tooltip(dlLabel).
						Style(
							uikit.StTrackDownloadBtn,
							style.When(func() bool { return done }, style.Opacity(0.9)),
						)
					dlBtn.OnClick(func() { a.downloadReplayMedia(e.Item, storefront) })
					dlBtn.Children(func() {
						ui.Icon(dlIcon).Style(style.FontSize(13), style.TextColor(dlCol))
					})
				}
			})
		})
	})
}

func (a *App) replayTopAlbumsShelf(p *domain.ReplayPeriod, view *domain.ReplayView) {
	items := view.Items
	if len(items) == 0 {
		return
	}
	shown := items
	if len(shown) > 15 {
		shown = shown[:15]
	}
	var seeAll func()
	if view.Name != "" && (view.Next != "" || view.Count > len(shown) || len(items) > 10) {
		seeAll = func() { a.openReplayView(p.ID, view.Name) }
	}
	a.replaySectionHeader(replayShelfTitle(view, locales.ReplaySectionTopAlbums()), view.Highlights, seeAll)

	uikit.ScrollXStrip("replay-top-albums-strip", func() {
		ui.Row().Style(style.Gap(16), style.Padding(4, 2, 8, 2), style.Align(style.Start)).Children(func() {
			for i, entry := range shown {
				e := entry
				tile := ui.ButtonBase().Key(fmt.Sprintf("album-%d-%s", i, e.Item.ID)).
					Label(e.Item.Name).
					Style(
						style.Width(164),
						style.Direction(style.Vertical),
						style.Align(style.Start),
						style.Gap(8),
						style.Padding(4),
						style.Radius(radiusTile),
						style.NoShrink(true),
						uikit.StPointerCursor,
						style.Hover(style.Background(adaptiveInk.Wash)),
						style.Pressed(style.Background(adaptiveInk.Track)),
					)
				tile.OnClick(func() { a.openReplayAlbum(e.Item, p.Storefront) })
				tile.Children(func() {
					a.replayArtwork(e.Item, 156, radiusCover, p.ID, p.Year, "")
					ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
						uikit.TileTitle(e.Item.Name, 1)
						if e.Item.ArtistName != "" {
							ui.Text(e.Item.ArtistName).Style(uikit.StRowSub, style.TextColor(adaptiveInk.Muted))
						}
						if e.ListenTimeInMinutes > 0 {
							uikit.MetaText(locales.ReplayCountMinutes(e.ListenTimeInMinutes), 11).Style(
								style.TextColor(adaptiveInk.Faint),
							)
						}
					})
				})
			}
		})
	}).Style(style.Width(style.Fill))
}

func (a *App) replayMonthlyRhythmSection(p *domain.ReplayPeriod, months *domain.ReplayMonthIndex) {
	c := ui.Current()
	accent := replayAccentColor(p.ID, p.Year, a.isDark(c))
	maxMin := 0
	for _, m := range months.Months {
		if m.ListenTimeInMinutes > maxMin {
			maxMin = m.ListenTimeInMinutes
		}
	}
	if maxMin <= 0 {
		return
	}
	a.replaySectionHeader(locales.ReplaySectionMonthlyHighlights(), nil, nil)

	ui.Row().Key("replay-monthly-rhythm").Style(
		style.Width(style.Fill),
		style.Height(158),
		style.Gap(8),
		style.Padding(6, 0, 8, 0),
		style.Align(style.End),
	).Children(func() {
		for _, m := range months.Months {
			month := m
			label := replayShortMonth(month.Month)
			fullName := cmp.Or(replayFullMonth(month.Month), strings.TrimSpace(month.Name), label)
			tip := fullName
			if month.ListenTimeInMinutes > 0 {
				tip = fmt.Sprintf("%s · %s", fullName, locales.ReplayCountMinutes(month.ListenTimeInMinutes))
			}
			isPeak := month.ListenTimeInMinutes == maxMin
			barH := float32(4)
			barCol := adaptiveInk.Wash
			if month.ListenTimeInMinutes > 0 {
				ratio := float32(month.ListenTimeInMinutes) / float32(maxMin)
				barH = max(8, 102*ratio)
				if isPeak {
					barCol = accent
				} else {
					barCol = accent.Alpha(0.65)
				}
			}
			col := ui.ButtonBase().Key("rhythm-"+month.ID).Label(tip).Tooltip(tip).Group().Style(
				style.Grow(1), style.Basis(0), style.MinWidth(0),
				style.Height(style.Fill),
				style.Direction(style.Vertical),
				style.Justify(style.End), style.Align(style.Center),
				style.Gap(6),
				style.Radius(radiusControl),
				uikit.StPointerCursor,
			)
			col.OnClick(func() { a.selectReplayPeriod(month.ID, true) })
			col.Children(func() {
				if month.ListenTimeInMinutes > 0 {
					uikit.MetaText(formatCommaInt(month.ListenTimeInMinutes), 10.5).Style(
						style.TextColor(adaptiveInk.Faint),
						style.When(func() bool { return !isPeak }, style.Opacity(0), style.GroupHover(style.Opacity(1))),
					)
				}
				ui.Box().Style(
					style.Width(style.Fill),
					style.MaxWidth(38),
					style.Height(barH),
					style.Radius(radiusInner),
					style.Background(barCol),
					style.GroupHover(style.Background(accent)),
				)
				uikit.MetaText(label, 11).Style(
					style.TextColor(adaptiveInk.Muted),
					style.GroupHover(style.TextColor(adaptiveInk.Fg)),
				)
			})
		}
	})
}

func (a *App) replayMonthlyChampionsSection(p *domain.ReplayPeriod, title string, view *domain.ReplayView, kind string) {
	items := view.Items
	if len(items) == 0 {
		return
	}
	a.replaySectionHeader(title, view.Highlights, nil)

	radius := float32(radiusControl)
	if kind == "artist" {
		radius = radiusFull
	}
	uikit.ScrollXStrip("replay-monthly-"+kind, func() {
		ui.Row().Style(style.Gap(14), style.Padding(2, 2, 6, 2), style.Align(style.Start)).Children(func() {
			for i, entry := range items {
				e := entry
				monthsLabel := formatReplayMonthsList(e.Months)
				card := ui.ButtonBase().Key(fmt.Sprintf("champ-%s-%d", kind, i)).
					Label(e.Item.Name).
					Style(
						style.Width(216),
						style.Padding(8, 10),
						style.Gap(10),
						style.Radius(radiusControl),
						style.Align(style.Center),
						style.NoShrink(true),
						style.Background(adaptiveInk.Wash),
						style.Hover(style.Background(adaptiveInk.Track)),
						uikit.StPointerCursor,
					)
				card.OnClick(func() {
					switch kind {
					case "artist":
						a.openReplayArtist(e.Item, p.Storefront)
					case "song":
						a.playReplaySong(e.Item, p.Storefront)
					default:
						a.openReplayAlbum(e.Item, p.Storefront)
					}
				})
				card.Children(func() {
					a.replayArtwork(e.Item, 44, radius, p.ID, p.Year, "")
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						if monthsLabel != "" {
							uikit.MetaText(monthsLabel, 10.5).Style(
								style.TextColor(adaptiveInk.Faint),
								style.Ellipsis("…"),
							)
						}
						ui.Text(e.Item.Name).Style(uikit.StRowTitle, style.TextColor(adaptiveInk.Fg))
						if e.Item.ArtistName != "" && kind != "artist" {
							ui.Text(e.Item.ArtistName).Style(uikit.StRowSub, style.TextColor(adaptiveInk.Muted))
						}
					})
				})
			}
		})
	}).Style(style.Width(style.Fill))
}

func formatReplayMonthsList(months []int) string {
	if len(months) == 0 {
		return ""
	}
	parts := make([]string, 0, len(months))
	for _, m := range months {
		if s := replayShortMonth(m); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ", ")
}

func (a *App) replayTopGenresSection(p *domain.ReplayPeriod, view *domain.ReplayView) {
	items := view.Items
	if len(items) == 0 {
		return
	}
	c := ui.Current()
	stops := replayPaletteStops(p.ID, p.Year, a.isDark(c))
	palette := []style.Color{
		stops[0],
		stops[1],
		stops[2],
		stops[0].Mix(stops[1], 0.5),
		stops[1].Mix(stops[2], 0.5),
		adaptiveInk.Muted.Alpha(0.55),
	}

	limit := min(len(items), 8)
	var seeAll func()
	if view.Name != "" && (view.Next != "" || view.Count > limit || len(items) > limit) {
		seeAll = func() { a.openReplayView(p.ID, view.Name) }
	}
	a.replaySectionHeader(replayShelfTitle(view, locales.ReplaySectionTopGenres()), view.Highlights, seeAll)

	totalWeight := 0
	for _, e := range items {
		w := e.ListenTimeInMinutes
		if w <= 0 {
			w = e.PlayCount
		}
		if w <= 0 {
			w = 1
		}
		totalWeight += w
	}
	if totalWeight <= 0 {
		totalWeight = 1
	}

	ui.Column().Key("replay-top-genres").Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
		// U-11: macOS-style continuous proportional track with rounded ends.
		ui.Row().Style(
			style.Width(style.Fill),
			style.Height(10),
			style.Gap(2),
			style.Radius(radiusFull),
			style.Overflow(style.Clip),
			style.Background(adaptiveInk.Wash),
		).Children(func() {
			segLimit := min(len(items), len(palette))
			for i := range segLimit {
				w := items[i].ListenTimeInMinutes
				if w <= 0 {
					w = items[i].PlayCount
				}
				if w <= 0 {
					w = 1
				}
				ui.Box().Key(i).Style(
					style.Grow(float32(w)),
					style.Basis(0),
					style.Height(style.Fill),
					style.Background(palette[i]),
				)
			}
		})

		// Clean hairline-separated genre rows.
		ui.Column().Style(style.Width(style.Fill)).Children(func() {
			for i := range limit {
				e := items[i]
				dotCol := palette[min(i, len(palette)-1)]
				name := cmp.Or(strings.TrimSpace(e.GenreName), strings.TrimSpace(e.Item.Name), e.GenreID)
				w := e.ListenTimeInMinutes
				if w <= 0 {
					w = e.PlayCount
				}
				pct := int(float64(w)*100/float64(totalWeight) + 0.5)
				ui.Row().Key(i).Style(
					style.Width(style.Fill),
					style.Height(40),
					style.Gap(10),
					style.Align(style.Center),
					style.BorderColor(adaptiveInk.Line),
					style.BorderWidth(0, 0, 1, 0),
				).Children(func() {
					ui.Box().Style(style.Width(8), style.Height(8), style.Radius(radiusFull), style.Background(dotCol), style.NoShrink(true))
					ui.Text(name).Style(uikit.StRowTitle, style.TextColor(adaptiveInk.Fg), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					if e.ListenTimeInMinutes > 0 {
						uikit.MetaText(locales.ReplayCountMinutes(e.ListenTimeInMinutes), 12).Style(style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
					} else if e.PlayCount > 0 {
						uikit.MetaText(locales.ReplayCountPlays(e.PlayCount), 12).Style(style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
					}
					if pct > 0 {
						uikit.MetaText(fmt.Sprintf("%d%%", pct), 12).Style(
							style.Width(42), style.TextAlign(style.End),
							style.TextColor(adaptiveInk.Faint), style.NoShrink(true),
						)
					}
				})
			}
		})
	})
}

var replayHTMLTagRe = regexp.MustCompile(`<[^>]*>`)

// cleanReplayDisplayText defensively strips HTML tags (such as Apple's <mark>)
// and literal or actual newlines from server-supplied Replay headings.
func cleanReplayDisplayText(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, `\n`, " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = replayHTMLTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.Join(strings.Fields(s), " ")
}

func (a *App) replayYearComparisonSection(p *domain.ReplayPeriod, yc *domain.ReplayYearComparison) {
	if len(yc.Cards) == 0 {
		return
	}
	a.replaySectionHeader(locales.ReplaySectionYoY(), nil, nil)

	curYear := cmp.Or(yc.Year, p.Year)
	priorYear := yc.PriorYear
	if priorYear <= 0 && curYear > 0 {
		priorYear = curYear - 1
	}

	ui.Column().Key("replay-yoy").Style(style.Width(style.Fill)).Children(func() {
		for i, card := range yc.Cards {
			if card.Current == nil && card.Prior == nil {
				continue
			}
			kind := replayMediaTypeNormalized(card.Type)
			if replayComparisonTitle(kind) == "" {
				if card.Current != nil {
					kind = replayMediaTypeNormalized(card.Current.Item.Type)
				} else if card.Prior != nil {
					kind = replayMediaTypeNormalized(card.Prior.Item.Type)
				}
			}
			ui.Column().Key(i).Style(
				style.Width(style.Fill),
				style.Padding(12, 0),
				style.Gap(8),
				style.BorderColor(adaptiveInk.Line),
				style.BorderWidth(0, 0, 1, 0),
			).Children(func() {
				if lbl := cmp.Or(replayComparisonTitle(kind), cleanReplayDisplayText(card.Title)); lbl != "" {
					uikit.Label(lbl)
				}
				ui.Row().Style(style.Width(style.Fill), style.Gap(16), style.Align(style.Stretch)).Children(func() {
					a.replayComparisonHalf(p, curYear, card.Current, kind, true)
					ui.Box().Style(style.Width(1), style.Background(adaptiveInk.Line))
					a.replayComparisonHalf(p, priorYear, card.Prior, kind, false)
				})
			})
		}
	})
}

func replayComparisonTitle(kind string) string {
	switch replayMediaTypeNormalized(kind) {
	case "artist":
		return locales.ReplaySectionTopArtists()
	case "album":
		return locales.ReplaySectionTopAlbums()
	case "song":
		return locales.ReplaySectionTopSongs()
	case "playlist":
		return locales.ReplaySectionTopPlaylists()
	case "station":
		return locales.ReplaySectionTopStations()
	case "genre":
		return locales.ReplaySectionTopGenres()
	default:
		return ""
	}
}

func (a *App) replayComparisonHalf(p *domain.ReplayPeriod, year int, e *domain.ReplayEntry, kind string, current bool) {
	radius := float32(radiusControl)
	if kind == "artist" {
		radius = radiusFull
	}
	if e == nil {
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Justify(style.Center)).Children(func() {
			uikit.MetaText(strconv.Itoa(year), 11).Style(style.TextColor(adaptiveInk.Faint))
			ui.Text("—").Style(style.FontSize(13), style.TextColor(adaptiveInk.Faint))
		})
		return
	}
	entry := *e
	btn := ui.ButtonBase().Label(entry.Item.Name).Style(
		style.Grow(1), style.Basis(0), style.MinWidth(0),
		style.Padding(6, 8), style.Gap(12),
		style.Radius(radiusControl), style.Align(style.Center),
		uikit.StPointerCursor,
		style.Hover(style.Background(adaptiveInk.Wash)),
	)
	btn.OnClick(func() {
		switch kind {
		case "artist":
			a.openReplayArtist(entry.Item, p.Storefront)
		case "song":
			a.playReplaySong(entry.Item, p.Storefront)
		default:
			a.openReplayAlbum(entry.Item, p.Storefront)
		}
	})
	btn.Children(func() {
		a.replayArtwork(entry.Item, 48, radius, fmt.Sprintf("year-%d", year), year, "")
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			yearCol := adaptiveInk.Faint
			if current {
				yearCol = adaptiveInk.Muted
			}
			uikit.MetaText(strconv.Itoa(year), 11).Style(style.FontWeight(600), style.TextColor(yearCol))
			ui.Text(entry.Item.Name).Style(uikit.StRowTitle, style.TextColor(adaptiveInk.Fg))
			metric := ""
			if entry.ListenTimeInMinutes > 0 {
				metric = locales.ReplayCountMinutes(entry.ListenTimeInMinutes)
			} else if entry.PlayCount > 0 {
				metric = locales.ReplayCountPlays(entry.PlayCount)
			}
			if metric != "" {
				uikit.MetaText(metric, 11.5).Style(style.TextColor(adaptiveInk.Muted))
			}
		})
	})
}

func (a *App) replayTopMediaShelf(p *domain.ReplayPeriod, title string, view *domain.ReplayView, kind string) {
	items := view.Items
	if len(items) == 0 {
		return
	}
	shown := items
	if len(shown) > 12 {
		shown = shown[:12]
	}
	var seeAll func()
	if view.Name != "" && (view.Next != "" || view.Count > len(shown) || len(items) > 10) {
		seeAll = func() { a.openReplayView(p.ID, view.Name) }
	}
	a.replaySectionHeader(title, view.Highlights, seeAll)

	uikit.ScrollXStrip("replay-top-"+kind+"-strip", func() {
		ui.Row().Style(style.Gap(16), style.Padding(4, 2, 8, 2), style.Align(style.Start)).Children(func() {
			for i, entry := range shown {
				e := entry
				tile := ui.ButtonBase().Key(fmt.Sprintf("%s-%d-%s", kind, i, e.Item.ID)).
					Label(e.Item.Name).
					Style(
						style.Width(164),
						style.Direction(style.Vertical),
						style.Align(style.Start),
						style.Gap(8),
						style.Padding(4),
						style.Radius(radiusTile),
						style.NoShrink(true),
						uikit.StPointerCursor,
						style.Hover(style.Background(adaptiveInk.Wash)),
					)
				if kind == "playlist" {
					tile.OnClick(func() {
						ref := e.Item
						ref.Type = "playlist"
						a.openReplayAlbum(ref, p.Storefront)
					})
				}
				tile.Children(func() {
					a.replayArtwork(e.Item, 156, radiusCover, p.ID, p.Year, "")
					ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
						uikit.TileTitle(e.Item.Name, 1)
						if sub := cmp.Or(strings.TrimSpace(e.ArtistNames), strings.TrimSpace(e.Item.ArtistName)); sub != "" {
							ui.Text(sub).Style(uikit.StRowSub, style.TextColor(adaptiveInk.Muted))
						}
						if e.ListenTimeInMinutes > 0 {
							uikit.MetaText(locales.ReplayCountMinutes(e.ListenTimeInMinutes), 11).Style(style.TextColor(adaptiveInk.Faint))
						}
					})
				})
			}
		})
	}).Style(style.Width(style.Fill))
}

func (a *App) replayMilestonesShelf(p *domain.ReplayPeriod, view *domain.ReplayView) {
	ms := view.Milestones
	if len(ms) == 0 {
		return
	}
	var seeAll func()
	if p.Year > 0 {
		seeAll = func() { a.openReplayMilestones(p.ID) }
	}
	a.replaySectionHeader(replayShelfTitle(view, locales.ReplaySectionMilestones()), view.Highlights, seeAll)

	uikit.ScrollXStrip("replay-milestones-strip", func() {
		ui.Row().Style(style.Gap(12), style.Padding(2, 2, 8, 2), style.Align(style.Stretch)).Children(func() {
			for i, item := range ms {
				m := item
				inProgress := strings.Contains(strings.ToLower(m.Status), "progress") || m.DateReached == ""
				title := formatReplayMilestoneTitle(m)
				card := ui.ButtonBase().Key(fmt.Sprintf("ms-%d-%s", i, m.ID)).
					Label(title).
					Style(
						style.Width(214),
						style.Padding(12),
						style.Gap(12),
						style.Radius(radiusTile),
						style.Background(adaptiveInk.Wash),
						style.Hover(style.Background(adaptiveInk.Track)),
						style.Align(style.Center),
						style.NoShrink(true),
						uikit.StPointerCursor,
						style.When(func() bool { return inProgress }, style.Opacity(0.74)),
					)
				if p.Year > 0 {
					card.OnClick(func() { a.openReplayMilestones(p.ID) })
				}
				card.Children(func() {
					a.replayMilestoneArtwork(m, 64, p.ID, p.Year)
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
						ui.Text(title).Style(
							style.FontSize(13), style.FontWeight(650),
							style.TextColor(adaptiveInk.Fg),
							style.MaxLines(2), style.Ellipsis("…"),
						)
						status := locales.ReplayMilestoneInProgress()
						if !inProgress {
							status = locales.ReplayMilestoneReached(m.DateReached)
						}
						uikit.MetaText(status, 11).Style(
							style.TextColor(adaptiveInk.Muted),
							style.Ellipsis("…"),
						)
					})
				})
			}
		})
	}).Style(style.Width(style.Fill))
}

func (a *App) replayPlaylistSuperHero(p *domain.ReplayPeriod, pl *domain.ReplayPlaylistRef) {
	title := cmp.Or(strings.TrimSpace(pl.Title), strings.TrimSpace(pl.Name), locales.ReplaySectionPlaylist())
	// The playlist hero renders inside a 1:1 square cover slot, so ONLY mount
	// Apple's 1:1 square motion video (never 21:9 wide or 3:4 tall variants).
	motionURL := strings.TrimSpace(pl.SquareVideoURL)
	coverRef := domain.ReplayMediaRef{
		ID:                 pl.ID,
		Type:               "playlist",
		Name:               title,
		ArtworkURL:         cmp.Or(strings.TrimSpace(pl.ArtworkURL), strings.TrimSpace(pl.SuperHeroWideURL)),
		FallbackArtworkURL: strings.TrimSpace(pl.SuperHeroTallURL),
		ArtworkColors:      pl.ArtworkColors,
	}
	hit := a.replayPlaylistHit(pl, p.Storefront)

	ui.Row().Key("replay-playlist-hero").Style(
		style.Width(style.Fill),
		style.Margin(28, 0, 0, 0),
		style.Padding(28, 0, 12, 0),
		style.Gap(28),
		style.Align(style.Center),
		style.Wrap(true),
		style.BorderColor(adaptiveInk.Line),
		style.BorderWidth(1, 0, 0, 0),
	).Children(func() {
		coverBtn := ui.ButtonBase().Key("replay-playlist-cover").Label(title).Style(
			style.Radius(radiusCover),
			uikit.StPointerCursor,
			style.Hover(style.Opacity(0.95)),
		)
		coverBtn.OnClick(func() { a.openReplayPlaylist(pl, p.Storefront) })
		coverBtn.Children(func() {
			a.replayArtwork(coverRef, 200, radiusCover, p.ID, p.Year, motionURL)
		})

		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(240), style.Gap(8)).Children(func() {
			uikit.Label(locales.ReplaySectionPlaylist())
			titleBtn := ui.ButtonBase().Key("replay-playlist-title").Label(title).Style(
				style.AlignSelf(style.Start),
				uikit.StPointerCursor,
				style.Hover(style.Opacity(0.85)),
			)
			titleBtn.OnClick(func() { a.openReplayPlaylist(pl, p.Storefront) })
			titleBtn.Children(func() {
				uikit.Display(title, 28).Style(style.MaxLines(2), style.Ellipsis("…"))
			})
			if names := strings.TrimSpace(pl.ArtistNames); names != "" {
				ui.Text(names).Style(
					style.FontSize(13.5),
					style.TextColor(adaptiveInk.Muted),
					style.MaxLines(2),
					style.Ellipsis("…"),
				)
			}
			ui.Row().Style(style.Gap(10), style.Padding(10, 0, 0, 0), style.Align(style.Center), style.Wrap(true)).Children(func() {
				dlLabel := locales.ReplayActionDownloadPlaylist()
				dlIcon := icDown
				if pl.Resource != nil && pl.Resource.State == domain.RecordComplete {
					dlIcon = icCheck
				} else if a.Store != nil {
					if mark, _ := a.Store.HitMark(hit); mark == store.MarkDone {
						dlIcon = icCheck
					}
				}
				uikit.Button(uikit.ButtonPill, dlLabel, dlIcon).Key("replay-download-playlist").
					Style(style.Height(38), style.Padding(0, 22)).
					OnClick(func() { a.downloadReplayPlaylist(pl, p.Storefront) })

				if a.Player != nil && a.Player.Enabled() {
					button(buttonPlain, locales.PlayerPlayAll(), icPlayerPlay).Key("replay-play-playlist").
						Style(style.Height(38), style.Radius(radiusFull), style.Padding(0, 18)).
						OnClick(func() { a.playReplayDashboardPlaylist(pl, p.Storefront) })
				}
			})
		})
	})
}

// replaySeeAllScreen renders a full paginated view drill-in (#/replay/{id}/view/{view}).
func (a *App) replaySeeAllScreen(periodID, viewName string) {
	a.replayDrillInHeader(replayViewTitleFor(viewName), periodID)

	ui.DynamicOn(func() struct {
		loaded      bool
		loading     bool
		loadingMore bool
		err         string
		count       int
		itemsLen    int
		hasNext     bool
	} {
		_ = a.sig.revReplay.Get()
		_ = a.sig.revReplayUI.Get()
		if a.Store == nil {
			return struct {
				loaded, loading, loadingMore bool
				err                          string
				count, itemsLen              int
				hasNext                      bool
			}{}
		}
		vSt := a.Store.Replay.Views[periodID+"/"+viewName]
		itemsLen := 0
		count := 0
		hasNext := false
		if vSt.Data != nil {
			itemsLen = len(vSt.Data.Items)
			count = vSt.Data.Count
			hasNext = strings.TrimSpace(vSt.Data.Next) != ""
		}
		return struct {
			loaded, loading, loadingMore bool
			err                          string
			count, itemsLen              int
			hasNext                      bool
		}{
			loaded:      vSt.Loaded,
			loading:     vSt.Loading,
			loadingMore: vSt.LoadingMore,
			err:         vSt.Err,
			count:       count,
			itemsLen:    itemsLen,
			hasNext:     hasNext,
		}
	}, func(st struct {
		loaded, loading, loadingMore bool
		err                          string
		count, itemsLen              int
		hasNext                      bool
	}) {
		if a.Store == nil {
			return
		}
		vSt := a.Store.ReplayState().View(periodID, viewName)
		if st.loading && vSt.Data == nil {
			key := canonicalReplaySectionKey(viewName)
			artRadius := float32(radiusInner)
			if key == "top-artists" || key == "top-artist-by-month" {
				artRadius = radiusFull
			}
			isGenre := key == "top-genres"
			ui.Column().Key("replay-view-skeleton").Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
				for i := range 8 {
					ui.Column().Key(i).Style(
						style.Width(style.Fill),
						style.Padding(trackInset, 0, trackInset, 0),
						style.BorderColor(adaptiveInk.Line),
						style.BorderWidth(0, 0, 1, 0),
					).Children(func() {
						ui.Row().Style(
							uikit.StTrackRow,
							style.Width(style.Fill),
							style.MinHeight(trackRowHeight-2*trackInset),
							style.Gap(12),
						).Children(func() {
							ui.Row().Style(style.Width(28), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
								uikit.Skeleton(14, 12)
							})
							if !isGenre {
								uikit.Skeleton(40, 40).Style(style.Radius(artRadius), style.NoShrink(true))
							}
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
								uikit.Skeleton(float32(160+(i*43)%150), 15)
								uikit.Skeleton(100, 12)
							})
							uikit.Skeleton(64, 13).Style(style.NoShrink(true))
						})
					})
				}
			})
			return
		}
		if st.err != "" && vSt.Data == nil {
			a.replayErrorState(st.err)
			return
		}
		if vSt.Data == nil || len(vSt.Data.Items) == 0 {
			a.replayEmptyState(locales.LibraryNothingHere(), false)
			return
		}
		year := parseReplayPeriodYear(periodID)
		sf := vSt.Data.Storefront
		key := canonicalReplaySectionKey(viewName)
		ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
			if st.count > 0 {
				ui.Row().Style(style.Padding(0, 0, 8, 0)).Children(func() {
					uikit.Chip(formatCommaInt(st.count), adaptiveInk.Muted)
				})
			}
			for i, entry := range vSt.Data.Items {
				if key == "top-songs" || key == "top-song-by-month" {
					a.replaySongRow(periodID, year, sf, entry, i)
				} else {
					a.replayRankedEntryRow(periodID, year, sf, key, entry, i)
				}
			}
			if st.hasNext {
				nextCursor := vSt.Data.Next
				ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(20, 0, 8, 0)).Children(func() {
					lbl := locales.ActionShowMore()
					if st.loadingMore {
						lbl = locales.ActionReloading()
					}
					uikit.ButtonRooms(buttonPlain, lbl, nil, st.loadingMore, locales.ActionShowMore(), locales.ActionReloading()).
						Key("replay-view-load-more").
						OnClick(func() {
							a.Store.LoadReplayView(a.activeReplayAccount(), periodID, viewName, client.ReplayViewQuery{
								Next: nextCursor,
							})
						})
				})
			}
		})
	})
}

func (a *App) replayRankedEntryRow(periodID string, year int, storefront, sectionKey string, e domain.ReplayEntry, idx int) {
	isArtist := sectionKey == "top-artists" || sectionKey == "top-artist-by-month" || replayMediaTypeNormalized(e.Item.Type) == "artist"
	isGenre := sectionKey == "top-genres"
	radius := float32(radiusInner)
	if isArtist {
		radius = radiusFull
	}
	name := cmp.Or(strings.TrimSpace(e.Item.Name), strings.TrimSpace(e.GenreName), e.GenreID)

	ui.Column().Key(fmt.Sprintf("entry-%d-%s", idx, cmp.Or(e.Item.ID, e.GenreID))).Style(
		style.Width(style.Fill),
		style.Padding(trackInset, 0, trackInset, 0),
		style.BorderColor(adaptiveInk.Line),
		style.BorderWidth(0, 0, 1, 0),
	).Children(func() {
		row := ui.ButtonBase().Label(name).Style(
			style.Width(style.Fill),
			style.MinHeight(trackRowHeight-2*trackInset),
			style.Padding(trackPadY, trackPadX),
			style.Gap(12),
			style.Align(style.Center),
			style.Radius(radiusControl),
			style.When(func() bool { return !isGenre && e.Item.ID != "" }, uikit.StPointerCursor),
			style.Hover(style.Background(adaptiveInk.Fg.Alpha(0.055))),
		)
		if !isGenre && e.Item.ID != "" {
			row.OnClick(func() {
				if isArtist {
					a.openReplayArtist(e.Item, storefront)
				} else {
					a.openReplayAlbum(e.Item, storefront)
				}
			})
		}
		row.Children(func() {
			replayRankColumn(e.Rank)
			if !isGenre {
				a.replayArtwork(e.Item, 40, radius, periodID, year, "")
			}
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8), style.MinWidth(0)).Children(func() {
					ui.Text(name).Style(uikit.StRowTitle, style.TextColor(adaptiveInk.Fg), style.Shrink(1), style.MinWidth(0))
					if tier := replayTopListenerTier(e.InsightKinds); tier != "" {
						tagEl, ink := uikit.TagBox(1, style.Color{})
						tagEl.Children(func() { uikit.TagText(tier, ink) })
					}
				})
				sub := cmp.Or(strings.TrimSpace(e.Item.ArtistName), strings.TrimSpace(e.ArtistNames))
				if e.FirstListenYear > 0 && sub == "" {
					sub = locales.ReplayInsightFirstHeard(strconv.Itoa(e.FirstListenYear))
				}
				if sub != "" {
					ui.Text(sub).Style(uikit.StRowSub, style.TextColor(adaptiveInk.Muted))
				}
			})
			if e.ListenTimeInMinutes > 0 {
				uikit.MetaText(locales.ReplayCountMinutes(e.ListenTimeInMinutes), 12).Style(style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
			} else if e.PlayCount > 0 {
				uikit.MetaText(locales.ReplayCountPlays(e.PlayCount), 12).Style(style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
			}
		})
	})
}

func (a *App) replayDrillInHeader(title, periodID string) {
	ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(12, 0, 14, 0)).Children(func() {
		button(buttonGhost, locales.NavReplay(), icBack).Key("replay-drillin-back").
			Style(style.AlignSelf(style.Start)).
			OnClick(func() { a.closeReplaySubView() })
		ui.Row().Style(style.Align(style.Baseline), style.Gap(10), style.Wrap(true)).Children(func() {
			uikit.Display(title, 26)
			if y := parseReplayPeriodYear(periodID); y > 0 {
				uikit.MetaText(strconv.Itoa(y), 14).Style(style.TextColor(adaptiveInk.Muted))
			} else if periodID == "all-time" {
				uikit.MetaText(locales.ReplayAllTime(), 14).Style(style.TextColor(adaptiveInk.Muted))
			}
		})
	})
}

func replayViewTitleFor(viewName string) string {
	switch canonicalReplaySectionKey(viewName) {
	case "top-artists":
		return locales.ReplaySectionTopArtists()
	case "top-songs":
		return locales.ReplaySectionTopSongs()
	case "top-albums":
		return locales.ReplaySectionTopAlbums()
	case "top-genres":
		return locales.ReplaySectionTopGenres()
	case "top-playlists":
		return locales.ReplaySectionTopPlaylists()
	case "top-stations":
		return locales.ReplaySectionTopStations()
	case "top-artist-by-month":
		return locales.ReplaySectionTopArtistByMonth()
	case "top-song-by-month":
		return locales.ReplaySectionTopSongByMonth()
	case "top-album-by-month":
		return locales.ReplaySectionTopAlbumByMonth()
	case "monthly-rhythm":
		return locales.ReplaySectionMonthlyHighlights()
	case "year-comparison":
		return locales.ReplaySectionYoY()
	case "milestones":
		return locales.ReplaySectionMilestones()
	default:
		return viewName
	}
}

// replayShareDialog displays the generated Apple 1080x1920 Replay share card
// PNG inside AMDL's canonical dialogBase modal shell.
func (a *App) replayShareDialog() {
	a.ensureSignals()
	copied := ui.NewSignal(false)
	ui.Watch(a.sig.replayShareOpen.Get, func(open, _ bool) {
		if !open {
			copied.Set(false)
		}
	})
	a.dialogBase(a.sig.replayShareOpen, func(_, panel ui.Element) {
		panel.Style(a.dialogWidth(420)).Label(locales.ReplayExportCard())
		panel.Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				ui.Text(locales.ReplayExportCard()).Style(style.FontSize(15), style.FontWeight(650), style.TextColor(adaptiveInk.Fg))
				closeBtn := ui.ButtonBase().Key("replay-share-close-x").Label(locales.ActionClose()).Group().Style(
					style.Width(28), style.Height(28), style.Radius(radiusFull),
					style.Align(style.Center), style.Justify(style.Center), uikit.StPointerCursor,
				)
				closeBtn.OnClick(func() { a.closeReplayShare() })
				closeBtn.Children(func() {
					ui.Icon(icCross).Style(style.FontSize(13), uikit.StGhostChildInk)
				})
			})

			type shareSnap struct {
				loading bool
				url     string
				err     string
			}
			ui.DynamicOn(func() shareSnap {
				_ = a.sig.revReplayUI.Get()
				_ = a.sig.revReplay.Get()
				return shareSnap{
					loading: a.replay.shareLoading,
					url:     a.replay.shareURL,
					err:     a.replay.shareErr,
				}
			}, func(ss shareSnap) {
				if ss.loading {
					ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Padding(8, 0)).Children(func() {
						uikit.Skeleton(240, 426).Style(style.Radius(radiusCover))
						ui.Text(locales.ReplayExporting()).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted))
					})
					return
				}
				if ss.err != "" {
					uikit.InlineBanner("replay-share-err", bannerBad, style.Justify(style.SpaceBetween)).Children(func() {
						ui.Text(ss.err).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Fg), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						button(buttonPlain, locales.ActionRetry(), nil).OnClick(func() {
							a.openReplayShare(a.activeReplayPeriodID(), "")
						})
					})
					return
				}
				if ss.url != "" {
					ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(4, 0)).Children(func() {
						imgSig, rel := a.holdArt(ss.url, 1080)
						if rel != nil {
							ui.OnCleanup(rel)
						}
						ui.Box().Style(
							style.Width(240), style.Height(426),
							style.Radius(radiusCover), style.Overflow(style.Clip),
							style.Background(adaptiveInk.Wash),
							style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
							style.Align(style.Center), style.Justify(style.Center),
						).Children(func() {
							if imgSig != nil {
								ui.Show(func() bool { return imgSig.Get() == nil }, func() {
									uikit.Skeleton(240, 426).Style(style.Radius(radiusCover))
								}, func() {
									ui.Image(imgSig.Get).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill))
								})
							}
						})
					})
				}
			})

			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Justify(style.End), style.Align(style.Center)).Children(func() {
				ui.Show(func() bool {
					_ = a.sig.revReplayUI.Get()
					return a.replay.shareURL != ""
				}, func() {
					ui.DynamicOn(copied.Get, func(isCopied bool) {
						lbl := locales.ActionCopyLink()
						ic := icCopy
						if isCopied {
							lbl = locales.ActionCopied()
							ic = icCheck
						}
						uikit.ButtonRooms(buttonPlain, lbl, ic, false, locales.ActionCopyLink(), locales.ActionCopied()).
							Key("replay-share-copy").
							OnClick(func() {
								if a.Act != nil && a.replay.shareURL != "" {
									a.Act.CopyText(a.replay.shareURL)
									copied.Set(true)
								}
							})
					})
					if a.Act != nil {
						button(buttonPlain, locales.ReplayShare(), icLink).Key("replay-share-open").OnClick(func() {
							if a.replay.shareURL != "" {
								a.Act.OpenURL(a.replay.shareURL)
							}
						})
					}
				})
				button(buttonPrimary, locales.ActionClose(), nil).Key("replay-share-done").OnClick(func() {
					copied.Set(false)
					a.closeReplayShare()
				})
			})
		})
	})
}
