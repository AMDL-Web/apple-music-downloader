package replay

import (
	"slices"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/domain"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

func toArtworkColors(c ampapi.ArtworkColors) *domain.ArtworkColors {
	if c.BgColor == "" && c.TextColor1 == "" && c.TextColor2 == "" && c.TextColor3 == "" && c.TextColor4 == "" {
		return nil
	}
	return &domain.ArtworkColors{
		Bg:    c.BgColor,
		Text1: c.TextColor1,
		Text2: c.TextColor2,
		Text3: c.TextColor3,
		Text4: c.TextColor4,
	}
}

func toReplayArtwork(a ampapi.Artwork) *domain.ReplayArtwork {
	colors := toArtworkColors(ampapi.ArtworkColors{
		BgColor:    a.BgColor,
		TextColor1: a.TextColor1,
		TextColor2: a.TextColor2,
		TextColor3: a.TextColor3,
		TextColor4: a.TextColor4,
	})
	if a.URL == "" && a.Width == 0 && a.Height == 0 && colors == nil {
		return nil
	}
	return &domain.ReplayArtwork{
		URL:    a.URL,
		Width:  a.Width,
		Height: a.Height,
		Colors: colors,
	}
}

func toIndexDTO(accountID, storefront string, in applemusic.ReplayIndex) domain.ReplayIndex {
	items := make([]domain.ReplayIndexItem, 0, len(in.Items))
	for _, it := range in.Items {
		items = append(items, domain.ReplayIndexItem{
			ID:      it.ID,
			Period:  it.Period,
			Year:    it.Year,
			Name:    it.Name,
			Default: it.Default,
		})
	}
	years := make([]int, len(in.Years))
	copy(years, in.Years)
	return domain.ReplayIndex{
		AccountID:       accountID,
		Storefront:      storefront,
		Items:           items,
		Years:           years,
		HasAllTime:      in.HasAllTime,
		FirstYear:       in.FirstYear,
		DefaultPeriodID: in.DefaultPeriodID,
		LatestYear:      in.LatestYear,
		IsEndOfYear:     in.IsEndOfYear,
	}
}

func toMonthIndexDTO(accountID, storefront string, in applemusic.ReplayMonthIndex) domain.ReplayMonthIndex {
	months := make([]domain.ReplayMonthSummary, 0, len(in.Months))
	for _, m := range in.Months {
		months = append(months, domain.ReplayMonthSummary{
			ID:                  m.ID,
			Year:                m.Year,
			Month:               m.Month,
			Name:                m.Name,
			Description:         m.Description,
			ListenTimeInMinutes: m.ListenTimeInMinutes,
			UniqueSongCount:     m.UniqueSongCount,
			UniqueArtistCount:   m.UniqueArtistCount,
			UniqueAlbumCount:    m.UniqueAlbumCount,
			UniqueGenreCount:    m.UniqueGenreCount,
			UniquePlaylistCount: m.UniquePlaylistCount,
			UniqueStationCount:  m.UniqueStationCount,
			TopSongCount:        m.TopSongCount,
		})
	}
	return domain.ReplayMonthIndex{
		AccountID:    accountID,
		Storefront:   storefront,
		Year:         in.Year,
		LatestYear:   in.LatestYear,
		IsEndOfYear:  in.IsEndOfYear,
		DefaultMonth: in.DefaultMonth,
		Months:       months,
	}
}

func toMediaRefDTO(in applemusic.ReplayMediaRef) domain.ReplayMediaRef {
	return domain.ReplayMediaRef{
		ID:              in.ID,
		Type:            in.Type,
		Name:            in.Name,
		ArtistName:      in.ArtistName,
		AlbumName:       in.AlbumName,
		URL:             in.URL,
		ArtworkURL:      in.ArtworkURL,
		PreviewURL:      in.PreviewURL,
		ContentRating:   in.ContentRating,
		SquareVideoURL:  in.SquareVideoURL,
		WideVideoURL:    in.WideVideoURL,
		TallVideoURL:    in.TallVideoURL,
		VideoPreviewURL: in.VideoPreviewURL,
		ArtworkColors:   toArtworkColors(in.ArtworkColors),
		GenreNames:      slices.Clone(in.GenreNames),
		InFavorites:     in.InFavorites,
		Unavailable:     in.Unavailable,
	}
}

func toMediaRefsDTO(in []applemusic.ReplayMediaRef) []domain.ReplayMediaRef {
	out := make([]domain.ReplayMediaRef, 0, len(in))
	for _, m := range in {
		out = append(out, toMediaRefDTO(m))
	}
	return out
}

func toEntryDTO(in applemusic.ReplayEntry) domain.ReplayEntry {
	out := domain.ReplayEntry{
		SummaryID:           in.SummaryID,
		Rank:                in.Rank,
		Year:                in.Year,
		ListenTimeInMinutes: in.ListenTimeInMinutes,
		PlayCount:           in.PlayCount,
		PeakMonth:           in.PeakMonth,
		FirstListenYear:     in.FirstListenYear,
		FirstPlayed:         in.FirstPlayed,
		LastPlayed:          in.LastPlayed,
		Months:              slices.Clone(in.Months),
		GenreID:             in.GenreID,
		GenreName:           in.GenreName,
		ParentID:            in.ParentID,
		ParentName:          in.ParentName,
		ArtistNames:         in.ArtistNames,
		PlaylistType:        in.PlaylistType,
		InsightKinds:        slices.Clone(in.InsightKinds),
		Item:                toMediaRefDTO(in.Item),
	}
	if len(in.InsightHistory) > 0 {
		out.InsightHistory = make([]domain.ReplayInsightHistory, 0, len(in.InsightHistory))
		for _, ih := range in.InsightHistory {
			out.InsightHistory = append(out.InsightHistory, domain.ReplayInsightHistory{
				Kind:            ih.Kind,
				AchievedYears:   slices.Clone(ih.AchievedYears),
				OccurrenceCount: ih.OccurrenceCount,
			})
		}
	}
	if in.TopSong != nil {
		ts := toMediaRefDTO(*in.TopSong)
		out.TopSong = &ts
	}
	if len(in.TrackPreviews) > 0 {
		out.TrackPreviews = toMediaRefsDTO(in.TrackPreviews)
	}
	return out
}

func toMilestoneDTO(in applemusic.ReplayMilestone) domain.ReplayMilestone {
	return domain.ReplayMilestone{
		ID:                  in.ID,
		Href:                in.Href,
		Kind:                in.Kind,
		Status:              in.Status,
		Name:                in.Name,
		Value:               in.Value,
		DateReached:         in.DateReached,
		ArtworkDarkURL:      in.ArtworkDarkURL,
		ArtworkLightURL:     in.ArtworkLightURL,
		ListenTimeInMinutes: in.ListenTimeInMinutes,
	}
}

func toViewDTO(in *applemusic.ReplayView) *domain.ReplayView {
	if in == nil {
		return nil
	}
	out := &domain.ReplayView{
		Name:       in.Name,
		Title:      in.Title,
		ShortTitle: in.ShortTitle,
		Subtitle:   in.Subtitle,
		Count:      in.Count,
		Next:       in.Next,
		Href:       in.Href,
	}
	if len(in.Highlights) > 0 {
		out.Highlights = make([]domain.ReplayViewHighlight, 0, len(in.Highlights))
		for _, h := range in.Highlights {
			out.Highlights = append(out.Highlights, domain.ReplayViewHighlight{
				Kind:        h.Kind,
				CurrentYear: h.CurrentYear,
				PastYear:    h.PastYear,
			})
		}
	}
	if len(in.Items) > 0 {
		out.Items = make([]domain.ReplayEntry, 0, len(in.Items))
		for _, it := range in.Items {
			out.Items = append(out.Items, toEntryDTO(it))
		}
	}
	if len(in.Milestones) > 0 {
		out.Milestones = make([]domain.ReplayMilestone, 0, len(in.Milestones))
		for _, m := range in.Milestones {
			out.Milestones = append(out.Milestones, toMilestoneDTO(m))
		}
	}
	return out
}

func toMonthsAbridgedDTO(accountID, storefront string, year int, in []applemusic.ReplayMonthAbridged) domain.ReplayMonthsAbridged {
	months := make([]domain.ReplayMonthAbridged, 0, len(in))
	for _, m := range in {
		dto := domain.ReplayMonthAbridged{
			ID:                  m.ID,
			Year:                m.Year,
			Month:               m.Month,
			Name:                m.Name,
			Description:         m.Description,
			ListenTimeInMinutes: m.ListenTimeInMinutes,
			UniqueArtistCount:   m.UniqueArtistCount,
			TopSongs:            toMediaRefsDTO(m.TopSongs),
			TopArtists:          toMediaRefsDTO(m.TopArtists),
			TopAlbums:           toMediaRefsDTO(m.TopAlbums),
		}
		enrichMediaRefsFallback(dto.TopArtists, buildArtistCoverIndex(dto.TopAlbums, dto.TopSongs))
		months = append(months, dto)
	}
	return domain.ReplayMonthsAbridged{
		AccountID:  accountID,
		Storefront: storefront,
		Year:       year,
		Months:     months,
	}
}

func toMilestonesDTO(accountID, storefront string, year int, in []applemusic.ReplayMilestoneSnapshot) domain.ReplayMilestones {
	out := make([]domain.ReplayMilestoneSnapshot, 0, len(in))
	for _, ms := range in {
		dto := domain.ReplayMilestoneSnapshot{
			ReplayMilestone: toMilestoneDTO(ms.ReplayMilestone),
			TopArtists:      toMediaRefsDTO(ms.TopArtists),
			TopSongs:        toMediaRefsDTO(ms.TopSongs),
			TopAlbums:       toMediaRefsDTO(ms.TopAlbums),
		}
		enrichMediaRefsFallback(dto.TopArtists, buildArtistCoverIndex(dto.TopAlbums, dto.TopSongs))
		out = append(out, dto)
	}
	return domain.ReplayMilestones{
		AccountID:  accountID,
		Storefront: storefront,
		Year:       year,
		Milestones: out,
	}
}

func toPeriodDTO(accountID, storefront string, in applemusic.ReplayPeriod) domain.ReplayPeriod {
	out := domain.ReplayPeriod{
		AccountID:                       accountID,
		Storefront:                      storefront,
		ID:                              in.ID,
		Period:                          in.Period,
		Name:                            in.Name,
		Description:                     in.Description,
		Year:                            in.Year,
		Month:                           in.Month,
		ListenTimeInMinutes:             in.ListenTimeInMinutes,
		PreviousYearListenTimeInMinutes: in.PreviousYearListenTimeInMinutes,
		DailyAverageListenTimeInMinutes: in.DailyAverageListenTimeInMinutes,
		UniqueSongCount:                 in.UniqueSongCount,
		UniqueArtistCount:               in.UniqueArtistCount,
		UniqueAlbumCount:                in.UniqueAlbumCount,
		UniqueGenreCount:                in.UniqueGenreCount,
		UniquePlaylistCount:             in.UniquePlaylistCount,
		UniqueStationCount:              in.UniqueStationCount,
		TopSongCount:                    in.TopSongCount,
		AchievedMilestoneCount:          in.AchievedMilestoneCount,
		ViewOrder:                       slices.Clone(in.ViewOrder),
		TopSongs:                        toViewDTO(in.TopSongs),
		TopArtists:                      toViewDTO(in.TopArtists),
		TopAlbums:                       toViewDTO(in.TopAlbums),
		TopGenres:                       toViewDTO(in.TopGenres),
		TopPlaylists:                    toViewDTO(in.TopPlaylists),
		TopStations:                     toViewDTO(in.TopStations),
		TopArtistByMonth:                toViewDTO(in.TopArtistByMonth),
		TopSongByMonth:                  toViewDTO(in.TopSongByMonth),
		TopAlbumByMonth:                 toViewDTO(in.TopAlbumByMonth),
		Milestones:                      toViewDTO(in.Milestones),
		HighlightsPartial:               in.HighlightsPartial,
	}
	if len(in.ListeningStreaks) > 0 {
		out.ListeningStreaks = make([]domain.ReplayStreak, 0, len(in.ListeningStreaks))
		for _, s := range in.ListeningStreaks {
			out.ListeningStreaks = append(out.ListeningStreaks, domain.ReplayStreak{
				LengthInDays: s.LengthInDays,
				StartDate:    s.StartDate,
				EndDate:      s.EndDate,
			})
		}
	}
	if len(in.EditorialTags) > 0 {
		out.EditorialTags = make([]domain.ReplayEditorialTag, 0, len(in.EditorialTags))
		for _, et := range in.EditorialTags {
			out.EditorialTags = append(out.EditorialTags, domain.ReplayEditorialTag{
				Tag:       et.Tag,
				Frequency: et.Frequency,
			})
		}
	}
	if in.HighlightReel != nil {
		out.HighlightReel = &domain.ReplayHighlightReelMeta{
			Title:          in.HighlightReel.Title,
			CTATitle:       in.HighlightReel.CTATitle,
			URL:            in.HighlightReel.URL,
			DesktopArtwork: toReplayArtwork(in.HighlightReel.DesktopArtwork),
			MobileArtwork:  toReplayArtwork(in.HighlightReel.MobileArtwork),
		}
	}
	if in.Playlist != nil {
		out.Playlist = &domain.ReplayPlaylistRef{
			ID:               in.Playlist.ID,
			Name:             in.Playlist.Name,
			Title:            in.Playlist.Title,
			ArtistNames:      in.Playlist.ArtistNames,
			PlaylistType:     in.Playlist.PlaylistType,
			URL:              in.Playlist.URL,
			ArtworkURL:       in.Playlist.ArtworkURL,
			ArtworkColors:    toArtworkColors(in.Playlist.ArtworkColors),
			SuperHeroWideURL: in.Playlist.SuperHeroWideURL,
			SuperHeroTallURL: in.Playlist.SuperHeroTallURL,
			SquareVideoURL:   in.Playlist.SquareVideoURL,
			WideVideoURL:     in.Playlist.WideVideoURL,
			TallVideoURL:     in.Playlist.TallVideoURL,
			VideoPreviewURL:  in.Playlist.VideoPreviewURL,
		}
	}
	if in.YearComparison != nil {
		cards := make([]domain.ReplayComparisonCard, 0, len(in.YearComparison.Cards))
		for _, c := range in.YearComparison.Cards {
			card := domain.ReplayComparisonCard{
				Type:  c.Type,
				Title: c.Title,
			}
			if c.Current != nil {
				cur := toEntryDTO(*c.Current)
				card.Current = &cur
			}
			if c.Prior != nil {
				pri := toEntryDTO(*c.Prior)
				card.Prior = &pri
			}
			cards = append(cards, card)
		}
		out.YearComparison = &domain.ReplayYearComparison{
			Title:     in.YearComparison.Title,
			Year:      in.YearComparison.Year,
			PriorYear: in.YearComparison.PriorYear,
			Cards:     cards,
		}
	}
	if len(in.HighestMilestones) > 0 {
		out.HighestMilestones = make([]domain.ReplayMilestone, 0, len(in.HighestMilestones))
		for _, m := range in.HighestMilestones {
			out.HighestMilestones = append(out.HighestMilestones, toMilestoneDTO(m))
		}
	}
	if len(in.AllTimeTopArtists) > 0 {
		out.AllTimeTopArtists = make([]domain.ReplayEntry, 0, len(in.AllTimeTopArtists))
		for _, e := range in.AllTimeTopArtists {
			out.AllTimeTopArtists = append(out.AllTimeTopArtists, toEntryDTO(e))
		}
	}

	enrichPeriodArtistFallbacks(&out)
	return out
}

// ---------------------------------------------------------------------------
// Artist Artwork Fallback Enrichment
// ---------------------------------------------------------------------------

type artistCoverEntry struct {
	artistLower string
	artworkURL  string
}

type artistCoverIndex struct {
	exact   map[string]string
	ordered []artistCoverEntry
}

func (idx *artistCoverIndex) add(artistName, artworkURL string) {
	url := strings.TrimSpace(artworkURL)
	name := strings.ToLower(strings.TrimSpace(artistName))
	if url == "" || name == "" {
		return
	}
	if idx.exact == nil {
		idx.exact = make(map[string]string)
	}
	if _, exists := idx.exact[name]; !exists {
		idx.exact[name] = url
		idx.ordered = append(idx.ordered, artistCoverEntry{artistLower: name, artworkURL: url})
	}
}

func (idx *artistCoverIndex) lookup(artistName string) string {
	if idx == nil || len(idx.exact) == 0 {
		return ""
	}
	target := strings.ToLower(strings.TrimSpace(artistName))
	if target == "" {
		return ""
	}
	if url, ok := idx.exact[target]; ok {
		return url
	}
	// Secondary pass: match collaborative credits (e.g. "Artist A & Artist B",
	// "Artist A, Artist B", "Artist A、Artist B") by splitting credit tokens.
	for _, entry := range idx.ordered {
		if creditContainsArtist(entry.artistLower, target) {
			return entry.artworkURL
		}
	}
	return ""
}

func creditContainsArtist(credit, artist string) bool {
	if credit == artist {
		return true
	}
	for _, part := range splitArtistCredit(credit) {
		if part == artist {
			return true
		}
	}
	return false
}

func splitArtistCredit(s string) []string {
	// Split on Apple's common multi-artist delimiters.
	r := strings.NewReplacer(" & ", "\x00", ", ", "\x00", "、", "\x00", " / ", "\x00", " feat. ", "\x00", " ft. ", "\x00")
	parts := strings.Split(r.Replace(s), "\x00")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func buildArtistCoverIndex(groups ...[]domain.ReplayMediaRef) *artistCoverIndex {
	idx := &artistCoverIndex{}
	for _, group := range groups {
		for _, ref := range group {
			idx.add(ref.ArtistName, ref.ArtworkURL)
		}
	}
	return idx
}

func buildPeriodArtistCoverIndex(p *domain.ReplayPeriod) *artistCoverIndex {
	if p == nil {
		return nil
	}
	idx := &artistCoverIndex{}
	addView := func(v *domain.ReplayView) {
		if v == nil {
			return
		}
		for _, e := range v.Items {
			idx.add(e.Item.ArtistName, e.Item.ArtworkURL)
			if e.TopSong != nil {
				idx.add(e.TopSong.ArtistName, e.TopSong.ArtworkURL)
			}
			for _, tp := range e.TrackPreviews {
				idx.add(tp.ArtistName, tp.ArtworkURL)
			}
		}
	}
	// Prefer top albums first, then top songs, then monthly albums/songs.
	addView(p.TopAlbums)
	addView(p.TopSongs)
	addView(p.TopAlbumByMonth)
	addView(p.TopSongByMonth)
	if p.YearComparison != nil {
		for _, c := range p.YearComparison.Cards {
			for _, e := range []*domain.ReplayEntry{c.Current, c.Prior} {
				if e == nil {
					continue
				}
				if e.Item.Type == "albums" || e.Item.Type == "songs" {
					idx.add(e.Item.ArtistName, e.Item.ArtworkURL)
				}
			}
		}
	}
	return idx
}

func applyArtistFallback(ref *domain.ReplayMediaRef, idx *artistCoverIndex) {
	if ref == nil || idx == nil {
		return
	}
	if ref.Type != "" && ref.Type != "artists" {
		return
	}
	cover := idx.lookup(ref.Name)
	if cover != "" && cover != ref.ArtworkURL {
		ref.FallbackArtworkURL = cover
	}
}

func enrichMediaRefsFallback(refs []domain.ReplayMediaRef, idx *artistCoverIndex) {
	if idx == nil {
		return
	}
	for i := range refs {
		applyArtistFallback(&refs[i], idx)
	}
}

func enrichViewArtistFallbacks(v *domain.ReplayView, idx *artistCoverIndex) {
	if v == nil {
		return
	}
	for i := range v.Items {
		e := &v.Items[i]
		if e.Item.Type == "artists" {
			if e.Item.FallbackArtworkURL == "" && e.TopSong != nil && e.TopSong.ArtworkURL != "" && e.TopSong.ArtworkURL != e.Item.ArtworkURL {
				e.Item.FallbackArtworkURL = e.TopSong.ArtworkURL
			}
			if idx != nil {
				applyArtistFallback(&e.Item, idx)
			}
		}
	}
}

func enrichPeriodArtistFallbacks(p *domain.ReplayPeriod) {
	if p == nil {
		return
	}
	idx := buildPeriodArtistCoverIndex(p)
	enrichViewArtistFallbacks(p.TopArtists, idx)
	enrichViewArtistFallbacks(p.TopArtistByMonth, idx)
	for i := range p.AllTimeTopArtists {
		if p.AllTimeTopArtists[i].Item.Type == "artists" {
			applyArtistFallback(&p.AllTimeTopArtists[i].Item, idx)
		}
	}
	if p.YearComparison != nil {
		for i := range p.YearComparison.Cards {
			for _, e := range []*domain.ReplayEntry{p.YearComparison.Cards[i].Current, p.YearComparison.Cards[i].Prior} {
				if e != nil && e.Item.Type == "artists" {
					applyArtistFallback(&e.Item, idx)
				}
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Deep Clones (prevent concurrent callers / ResourceMark decoration from
// mutating cached L1 entries)
// ---------------------------------------------------------------------------

func cloneArtworkColors(c *domain.ArtworkColors) *domain.ArtworkColors {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

func cloneResourceMark(m *domain.ResourceMark) *domain.ResourceMark {
	if m == nil {
		return nil
	}
	cp := *m
	if m.File != nil {
		f := *m.File
		cp.File = &f
	}
	return &cp
}

func cloneReplayArtwork(a *domain.ReplayArtwork) *domain.ReplayArtwork {
	if a == nil {
		return nil
	}
	cp := *a
	cp.Colors = cloneArtworkColors(a.Colors)
	return &cp
}

func cloneMediaRef(m domain.ReplayMediaRef) domain.ReplayMediaRef {
	m.ArtworkColors = cloneArtworkColors(m.ArtworkColors)
	m.GenreNames = slices.Clone(m.GenreNames)
	m.Resource = cloneResourceMark(m.Resource)
	return m
}

func cloneMediaRefs(in []domain.ReplayMediaRef) []domain.ReplayMediaRef {
	if in == nil {
		return nil
	}
	out := make([]domain.ReplayMediaRef, len(in))
	for i, m := range in {
		out[i] = cloneMediaRef(m)
	}
	return out
}

func cloneEntry(e domain.ReplayEntry) domain.ReplayEntry {
	e.Months = slices.Clone(e.Months)
	e.InsightKinds = slices.Clone(e.InsightKinds)
	if len(e.InsightHistory) > 0 {
		ih := make([]domain.ReplayInsightHistory, len(e.InsightHistory))
		for i, h := range e.InsightHistory {
			h.AchievedYears = slices.Clone(h.AchievedYears)
			ih[i] = h
		}
		e.InsightHistory = ih
	}
	e.Item = cloneMediaRef(e.Item)
	if e.TopSong != nil {
		ts := cloneMediaRef(*e.TopSong)
		e.TopSong = &ts
	}
	e.TrackPreviews = cloneMediaRefs(e.TrackPreviews)
	return e
}

func cloneView(v *domain.ReplayView) *domain.ReplayView {
	if v == nil {
		return nil
	}
	cp := *v
	cp.Highlights = slices.Clone(v.Highlights)
	if v.Items != nil {
		cp.Items = make([]domain.ReplayEntry, len(v.Items))
		for i, it := range v.Items {
			cp.Items[i] = cloneEntry(it)
		}
	}
	cp.Milestones = slices.Clone(v.Milestones)
	return &cp
}

func cloneIndex(in domain.ReplayIndex) domain.ReplayIndex {
	in.Items = slices.Clone(in.Items)
	in.Years = slices.Clone(in.Years)
	return in
}

func cloneMonthIndex(in domain.ReplayMonthIndex) domain.ReplayMonthIndex {
	in.Months = slices.Clone(in.Months)
	return in
}

func cloneMonthsAbridged(in domain.ReplayMonthsAbridged) domain.ReplayMonthsAbridged {
	if in.Months != nil {
		months := make([]domain.ReplayMonthAbridged, len(in.Months))
		for i, m := range in.Months {
			m.TopSongs = cloneMediaRefs(m.TopSongs)
			m.TopArtists = cloneMediaRefs(m.TopArtists)
			m.TopAlbums = cloneMediaRefs(m.TopAlbums)
			months[i] = m
		}
		in.Months = months
	}
	return in
}

func cloneMilestones(in domain.ReplayMilestones) domain.ReplayMilestones {
	if in.Milestones != nil {
		ms := make([]domain.ReplayMilestoneSnapshot, len(in.Milestones))
		for i, m := range in.Milestones {
			m.TopArtists = cloneMediaRefs(m.TopArtists)
			m.TopSongs = cloneMediaRefs(m.TopSongs)
			m.TopAlbums = cloneMediaRefs(m.TopAlbums)
			ms[i] = m
		}
		in.Milestones = ms
	}
	return in
}

func clonePeriod(in domain.ReplayPeriod) domain.ReplayPeriod {
	in.ListeningStreaks = slices.Clone(in.ListeningStreaks)
	in.EditorialTags = slices.Clone(in.EditorialTags)
	in.ViewOrder = slices.Clone(in.ViewOrder)
	if in.HighlightReel != nil {
		hr := *in.HighlightReel
		hr.DesktopArtwork = cloneReplayArtwork(hr.DesktopArtwork)
		hr.MobileArtwork = cloneReplayArtwork(hr.MobileArtwork)
		in.HighlightReel = &hr
	}
	if in.Playlist != nil {
		pl := *in.Playlist
		pl.ArtworkColors = cloneArtworkColors(pl.ArtworkColors)
		pl.Resource = cloneResourceMark(pl.Resource)
		in.Playlist = &pl
	}
	in.TopSongs = cloneView(in.TopSongs)
	in.TopArtists = cloneView(in.TopArtists)
	in.TopAlbums = cloneView(in.TopAlbums)
	in.TopGenres = cloneView(in.TopGenres)
	in.TopPlaylists = cloneView(in.TopPlaylists)
	in.TopStations = cloneView(in.TopStations)
	in.TopArtistByMonth = cloneView(in.TopArtistByMonth)
	in.TopSongByMonth = cloneView(in.TopSongByMonth)
	in.TopAlbumByMonth = cloneView(in.TopAlbumByMonth)
	in.Milestones = cloneView(in.Milestones)
	if in.YearComparison != nil {
		yc := *in.YearComparison
		if yc.Cards != nil {
			cards := make([]domain.ReplayComparisonCard, len(yc.Cards))
			for i, c := range yc.Cards {
				if c.Current != nil {
					cur := cloneEntry(*c.Current)
					c.Current = &cur
				}
				if c.Prior != nil {
					pri := cloneEntry(*c.Prior)
					c.Prior = &pri
				}
				cards[i] = c
			}
			yc.Cards = cards
		}
		in.YearComparison = &yc
	}
	in.HighestMilestones = slices.Clone(in.HighestMilestones)
	if in.AllTimeTopArtists != nil {
		at := make([]domain.ReplayEntry, len(in.AllTimeTopArtists))
		for i, e := range in.AllTimeTopArtists {
			at[i] = cloneEntry(e)
		}
		in.AllTimeTopArtists = at
	}
	return in
}

func cloneViewPage(in domain.ReplayViewPage) domain.ReplayViewPage {
	v := cloneView(&in.ReplayView)
	in.ReplayView = *v
	return in
}

// ---------------------------------------------------------------------------
// Cache Byte-Cost Estimators
// ---------------------------------------------------------------------------

func mediaRefCost(m domain.ReplayMediaRef) int64 {
	n := 256 + len(m.ID) + len(m.Type) + len(m.Name) + len(m.ArtistName) + len(m.AlbumName) +
		len(m.URL) + len(m.ArtworkURL) + len(m.FallbackArtworkURL) + len(m.PreviewURL) +
		len(m.SquareVideoURL) + len(m.WideVideoURL) + len(m.TallVideoURL) + len(m.VideoPreviewURL)
	for _, g := range m.GenreNames {
		n += 16 + len(g)
	}
	return int64(n)
}

func entryCost(e domain.ReplayEntry) int64 {
	n := int64(192+len(e.SummaryID)+len(e.GenreName)+len(e.ParentName)+len(e.ArtistNames)) + mediaRefCost(e.Item)
	if e.TopSong != nil {
		n += mediaRefCost(*e.TopSong)
	}
	for _, tp := range e.TrackPreviews {
		n += mediaRefCost(tp)
	}
	return n
}

func viewCost(v *domain.ReplayView) int64 {
	if v == nil {
		return 0
	}
	n := int64(256 + len(v.Name) + len(v.Title) + len(v.ShortTitle) + len(v.Subtitle) + len(v.Next) + len(v.Href))
	for _, it := range v.Items {
		n += entryCost(it)
	}
	n += int64(len(v.Milestones) * 256)
	return n
}

func cacheValueCost(v any) int64 {
	switch x := v.(type) {
	case domain.ReplayIndex:
		return int64(512 + len(x.Items)*128 + len(x.Years)*8)
	case domain.ReplayMonthIndex:
		return int64(512 + len(x.Months)*256)
	case domain.ReplayMonthsAbridged:
		n := int64(512)
		for _, m := range x.Months {
			n += 256
			for _, r := range m.TopSongs {
				n += mediaRefCost(r)
			}
			for _, r := range m.TopArtists {
				n += mediaRefCost(r)
			}
			for _, r := range m.TopAlbums {
				n += mediaRefCost(r)
			}
		}
		return n
	case domain.ReplayPeriod:
		n := int64(1024 + len(x.Name) + len(x.Description))
		for _, vw := range []*domain.ReplayView{
			x.TopSongs, x.TopArtists, x.TopAlbums, x.TopGenres, x.TopPlaylists,
			x.TopStations, x.TopArtistByMonth, x.TopSongByMonth, x.TopAlbumByMonth, x.Milestones,
		} {
			n += viewCost(vw)
		}
		for _, e := range x.AllTimeTopArtists {
			n += entryCost(e)
		}
		if x.YearComparison != nil {
			n += int64(256 + len(x.YearComparison.Cards)*512)
		}
		n += int64(len(x.HighestMilestones) * 256)
		return n
	case domain.ReplayViewPage:
		return 256 + viewCost(&x.ReplayView)
	case domain.ReplayMilestones:
		n := int64(512)
		for _, ms := range x.Milestones {
			n += 256
			for _, r := range ms.TopArtists {
				n += mediaRefCost(r)
			}
			for _, r := range ms.TopSongs {
				n += mediaRefCost(r)
			}
			for _, r := range ms.TopAlbums {
				n += mediaRefCost(r)
			}
		}
		return n
	case domain.ReplayShareAsset:
		return int64(256 + len(x.TemplateURL) + len(x.URL))
	default:
		return 512
	}
}
