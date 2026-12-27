package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/replay"
)

// ReplayService backs the /api/v1/replay/* routes (internal/replay.Service).
type ReplayService interface {
	Index(ctx context.Context, account string, refresh bool) (domain.ReplayIndex, error)
	Months(ctx context.Context, account string, year int, refresh bool) (domain.ReplayMonthIndex, error)
	MonthsAbridged(ctx context.Context, account string, year int, refresh bool) (domain.ReplayMonthsAbridged, error)
	Period(ctx context.Context, account, periodID string, refresh bool) (domain.ReplayPeriod, error)
	ViewPage(ctx context.Context, account, periodID, viewName string, q replay.ViewQuery) (domain.ReplayViewPage, error)
	Milestones(ctx context.Context, account string, year int, refresh bool) (domain.ReplayMilestones, error)
	ShareAsset(ctx context.Context, account, periodID string, q replay.ShareAssetQuery) (domain.ReplayShareAsset, error)
	PurgeAccount(accountID string)
}

const replayTimeout = 45 * time.Second

func (s *Server) purgeReplayAccount(accountID string) {
	if s == nil || s.replay == nil || strings.TrimSpace(accountID) == "" {
		return
	}
	s.replay.PurgeAccount(accountID)
}

func (s *Server) requireReplay(w http.ResponseWriter) bool {
	if s.replay == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "Apple Music Replay is not available on this server")
		return false
	}
	return true
}

func parseReplayAccount(raw string) (string, error) {
	acct := strings.TrimSpace(raw)
	if len(acct) > 128 {
		return "", errors.New("account must be at most 128 characters")
	}
	return acct, nil
}

func parseReplayRefresh(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "0", "false":
		return false, nil
	case "1", "true":
		return true, nil
	default:
		return false, fmt.Errorf("refresh must be true, false, 1 or 0 (got %q)", raw)
	}
}

func parseReplayYearPath(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if len(s) != 4 {
		return 0, fmt.Errorf("invalid year %q: expected 4-digit year", raw)
	}
	y, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid year %q: expected 4-digit year", raw)
	}
	if err := replay.ValidateYear(y); err != nil {
		return 0, err
	}
	return y, nil
}

// replayIndex answers GET /api/v1/replay/index.
func (s *Server) replayIndex(w http.ResponseWriter, r *http.Request) {
	if !s.requireReplay(w) {
		return
	}
	q := r.URL.Query()
	account, err := parseReplayAccount(q.Get("account"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	refresh, err := parseReplayRefresh(q.Get("refresh"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replayTimeout)
	defer cancel()
	idx, err := s.replay.Index(ctx, account, refresh)
	if err != nil {
		s.writeReplayError(ctx, w, r, err, "replay index failed", "account", account)
		return
	}
	writeJSON(w, http.StatusOK, idx)
}

// replayMonths answers GET /api/v1/replay/years/{year}/months.
func (s *Server) replayMonths(w http.ResponseWriter, r *http.Request) {
	if !s.requireReplay(w) {
		return
	}
	year, err := parseReplayYearPath(r.PathValue("year"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	q := r.URL.Query()
	account, err := parseReplayAccount(q.Get("account"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	refresh, err := parseReplayRefresh(q.Get("refresh"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replayTimeout)
	defer cancel()
	months, err := s.replay.Months(ctx, account, year, refresh)
	if err != nil {
		s.writeReplayError(ctx, w, r, err, "replay months failed", "account", account, "year", year)
		return
	}
	writeJSON(w, http.StatusOK, months)
}

// replayMonthsAbridged answers GET /api/v1/replay/years/{year}/abridged.
func (s *Server) replayMonthsAbridged(w http.ResponseWriter, r *http.Request) {
	if !s.requireReplay(w) {
		return
	}
	year, err := parseReplayYearPath(r.PathValue("year"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	q := r.URL.Query()
	account, err := parseReplayAccount(q.Get("account"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	refresh, err := parseReplayRefresh(q.Get("refresh"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replayTimeout)
	defer cancel()
	abridged, err := s.replay.MonthsAbridged(ctx, account, year, refresh)
	if err != nil {
		s.writeReplayError(ctx, w, r, err, "replay abridged failed", "account", account, "year", year)
		return
	}
	s.markReplayMonthsAbridged(ctx, &abridged)
	writeJSON(w, http.StatusOK, abridged)
}

// replayPeriod answers GET /api/v1/replay/periods/{period_id}.
func (s *Server) replayPeriod(w http.ResponseWriter, r *http.Request) {
	if !s.requireReplay(w) {
		return
	}
	periodID, err := replay.ValidatePeriodID(r.PathValue("period_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	q := r.URL.Query()
	account, err := parseReplayAccount(q.Get("account"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	refresh, err := parseReplayRefresh(q.Get("refresh"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replayTimeout)
	defer cancel()
	period, err := s.replay.Period(ctx, account, periodID, refresh)
	if err != nil {
		s.writeReplayError(ctx, w, r, err, "replay period failed", "account", account, "period_id", periodID)
		return
	}
	s.markReplayPeriod(ctx, &period)
	writeJSON(w, http.StatusOK, period)
}

// replayViewPage answers GET /api/v1/replay/periods/{period_id}/views/{view}.
func (s *Server) replayViewPage(w http.ResponseWriter, r *http.Request) {
	if !s.requireReplay(w) {
		return
	}
	periodID, err := replay.ValidatePeriodID(r.PathValue("period_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	view, err := replay.ValidateViewName(r.PathValue("view"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	q := r.URL.Query()
	account, err := parseReplayAccount(q.Get("account"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	refresh, err := parseReplayRefresh(q.Get("refresh"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}

	var offset int
	hasOffset := q.Has("offset") && strings.TrimSpace(q.Get("offset")) != ""
	if hasOffset {
		n, perr := strconv.Atoi(strings.TrimSpace(q.Get("offset")))
		if perr != nil || n < 0 {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "offset must be a non-negative integer")
			return
		}
		offset = n
	}

	var limit int
	if q.Has("limit") && strings.TrimSpace(q.Get("limit")) != "" {
		n, perr := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
		if perr != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "limit must be a positive integer")
			return
		}
		limit = n
	}

	nextRaw := strings.TrimSpace(q.Get("next"))
	if hasOffset && nextRaw != "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "offset and next cannot be used together")
		return
	}
	if nextRaw != "" {
		if err := replay.ValidateNextURL(nextRaw); err != nil {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), replayTimeout)
	defer cancel()
	page, err := s.replay.ViewPage(ctx, account, periodID, view, replay.ViewQuery{
		Offset:    offset,
		HasOffset: hasOffset,
		Limit:     limit,
		NextURL:   nextRaw,
		Refresh:   refresh,
	})
	if err != nil {
		s.writeReplayError(ctx, w, r, err, "replay view failed", "account", account, "period_id", periodID, "view", view)
		return
	}
	s.markReplayViewPage(ctx, &page)
	writeJSON(w, http.StatusOK, page)
}

// replayMilestones answers GET /api/v1/replay/years/{year}/milestones.
func (s *Server) replayMilestones(w http.ResponseWriter, r *http.Request) {
	if !s.requireReplay(w) {
		return
	}
	year, err := parseReplayYearPath(r.PathValue("year"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	q := r.URL.Query()
	account, err := parseReplayAccount(q.Get("account"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	refresh, err := parseReplayRefresh(q.Get("refresh"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replayTimeout)
	defer cancel()
	ms, err := s.replay.Milestones(ctx, account, year, refresh)
	if err != nil {
		s.writeReplayError(ctx, w, r, err, "replay milestones failed", "account", account, "year", year)
		return
	}
	s.markReplayMilestones(ctx, &ms)
	writeJSON(w, http.StatusOK, ms)
}

// replayShareAsset answers GET /api/v1/replay/periods/{period_id}/share-asset.
func (s *Server) replayShareAsset(w http.ResponseWriter, r *http.Request) {
	if !s.requireReplay(w) {
		return
	}
	periodID, err := replay.ValidatePeriodID(r.PathValue("period_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	q := r.URL.Query()
	account, err := parseReplayAccount(q.Get("account"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replayTimeout)
	defer cancel()
	asset, err := s.replay.ShareAsset(ctx, account, periodID, replay.ShareAssetQuery{
		AssetKind:   q.Get("asset_kind"),
		ColorTheme:  q.Get("color_theme"),
		Scheme:      q.Get("scheme"),
		PriorScheme: q.Get("prior_scheme"),
		Value:       q.Get("value"),
	})
	if err != nil {
		s.writeReplayError(ctx, w, r, err, "replay share-asset failed", "account", account, "period_id", periodID)
		return
	}
	writeJSON(w, http.StatusOK, asset)
}

func (s *Server) writeReplayError(ctx context.Context, w http.ResponseWriter, r *http.Request, err error, logMsg string, logAttrs ...any) {
	var invalid replay.InvalidRequestError
	if errors.As(err, &invalid) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, invalid.Error())
		return
	}
	if errors.Is(err, replay.ErrAccountNotFound) {
		writeError(w, http.StatusNotFound, CodeAccountNotFound, err.Error())
		return
	}
	var unavailable replay.UnavailableError
	if errors.As(err, &unavailable) {
		writeErrorDetails(w, http.StatusServiceUnavailable, CodeAppleLibraryUnavailable, unavailable.Error(),
			map[string]string{"reason": unavailable.Reason})
		return
	}
	if errors.Is(err, applemusic.ErrReplayUnavailable) {
		writeError(w, http.StatusNotFound, CodeCatalogNotFound, err.Error())
		return
	}
	s.writeCatalogError(ctx, w, r, err, replayTimeout, nil, logMsg, logAttrs...)
}

// ---------------------------------------------------------------------------
// Batched ResourceMark Decoration & Canonical URL Normalization
// ---------------------------------------------------------------------------

type replayMarkCollector struct {
	storefront   string
	songs        []*domain.ReplayMediaRef
	albums       []*domain.ReplayMediaRef
	playlists    []*domain.ReplayMediaRef
	playlistRefs []*domain.ReplayPlaylistRef
}

func (c *replayMarkCollector) addMediaRef(ref *domain.ReplayMediaRef) {
	if ref == nil || ref.Unavailable || ref.ID == "" {
		return
	}
	switch ref.Type {
	case "songs":
		if c.storefront != "" {
			ref.URL = hitURL(applemusic.TypeSong, c.storefront, ref.ID, ref.URL)
		}
		c.songs = append(c.songs, ref)
	case "albums":
		if c.storefront != "" {
			ref.URL = hitURL(applemusic.TypeAlbum, c.storefront, ref.ID, ref.URL)
		}
		c.albums = append(c.albums, ref)
	case "playlists":
		if c.storefront != "" {
			ref.URL = hitURL(applemusic.TypePlaylist, c.storefront, ref.ID, ref.URL)
		}
		c.playlists = append(c.playlists, ref)
	case "artists":
		if c.storefront != "" && ref.URL == "" {
			ref.URL = hitURL(applemusic.TypeArtist, c.storefront, ref.ID, ref.URL)
		}
	case "stations":
		if c.storefront != "" && ref.URL == "" {
			ref.URL = hitURL(applemusic.TypeStation, c.storefront, ref.ID, ref.URL)
		}
	}
}

func (c *replayMarkCollector) addPlaylistRef(pl *domain.ReplayPlaylistRef) {
	if pl == nil || pl.ID == "" {
		return
	}
	if c.storefront != "" {
		pl.URL = hitURL(applemusic.TypePlaylist, c.storefront, pl.ID, pl.URL)
	}
	c.playlistRefs = append(c.playlistRefs, pl)
}

func (c *replayMarkCollector) addEntry(e *domain.ReplayEntry) {
	if e == nil {
		return
	}
	c.addMediaRef(&e.Item)
	c.addMediaRef(e.TopSong)
	for i := range e.TrackPreviews {
		c.addMediaRef(&e.TrackPreviews[i])
	}
}

func (c *replayMarkCollector) addView(v *domain.ReplayView) {
	if v == nil {
		return
	}
	for i := range v.Items {
		c.addEntry(&v.Items[i])
	}
}

func (c *replayMarkCollector) apply(ctx context.Context, s *Server) {
	if len(c.songs) > 0 {
		ids := uniqueMediaRefIDs(c.songs)
		if marks, err := s.resourceMarks(ctx, applemusic.TypeSong, ids); err == nil && len(marks) > 0 {
			for _, ref := range c.songs {
				if m, ok := marks[ref.ID]; ok {
					cp := m
					ref.Resource = &cp
				}
			}
		}
	}
	if len(c.albums) > 0 {
		ids := uniqueMediaRefIDs(c.albums)
		if marks, err := s.resourceMarks(ctx, applemusic.TypeAlbum, ids); err == nil && len(marks) > 0 {
			for _, ref := range c.albums {
				if m, ok := marks[ref.ID]; ok {
					cp := m
					ref.Resource = &cp
				}
			}
		}
	}
	if len(c.playlists) > 0 || len(c.playlistRefs) > 0 {
		seen := make(map[string]struct{}, len(c.playlists)+len(c.playlistRefs))
		ids := make([]string, 0, len(c.playlists)+len(c.playlistRefs))
		for _, ref := range c.playlists {
			if _, ok := seen[ref.ID]; !ok {
				seen[ref.ID] = struct{}{}
				ids = append(ids, ref.ID)
			}
		}
		for _, pl := range c.playlistRefs {
			if _, ok := seen[pl.ID]; !ok {
				seen[pl.ID] = struct{}{}
				ids = append(ids, pl.ID)
			}
		}
		if marks, err := s.resourceMarks(ctx, applemusic.TypePlaylist, ids); err == nil && len(marks) > 0 {
			for _, ref := range c.playlists {
				if m, ok := marks[ref.ID]; ok {
					cp := m
					ref.Resource = &cp
				}
			}
			for _, pl := range c.playlistRefs {
				if m, ok := marks[pl.ID]; ok {
					cp := m
					pl.Resource = &cp
				}
			}
		}
	}
}

func uniqueMediaRefIDs(refs []*domain.ReplayMediaRef) []string {
	seen := make(map[string]struct{}, len(refs))
	ids := make([]string, 0, len(refs))
	for _, r := range refs {
		if _, ok := seen[r.ID]; ok {
			continue
		}
		seen[r.ID] = struct{}{}
		ids = append(ids, r.ID)
	}
	return ids
}

func (s *Server) markReplayPeriod(ctx context.Context, p *domain.ReplayPeriod) {
	if p == nil {
		return
	}
	c := replayMarkCollector{storefront: p.Storefront}
	c.addPlaylistRef(p.Playlist)
	for _, vw := range []*domain.ReplayView{
		p.TopSongs, p.TopArtists, p.TopAlbums, p.TopGenres, p.TopPlaylists,
		p.TopStations, p.TopArtistByMonth, p.TopSongByMonth, p.TopAlbumByMonth,
	} {
		c.addView(vw)
	}
	for i := range p.AllTimeTopArtists {
		c.addEntry(&p.AllTimeTopArtists[i])
	}
	if p.YearComparison != nil {
		for i := range p.YearComparison.Cards {
			c.addEntry(p.YearComparison.Cards[i].Current)
			c.addEntry(p.YearComparison.Cards[i].Prior)
		}
	}
	c.apply(ctx, s)
}

func (s *Server) markReplayViewPage(ctx context.Context, page *domain.ReplayViewPage) {
	if page == nil {
		return
	}
	c := replayMarkCollector{storefront: page.Storefront}
	c.addView(&page.ReplayView)
	c.apply(ctx, s)
}

func (s *Server) markReplayMonthsAbridged(ctx context.Context, ab *domain.ReplayMonthsAbridged) {
	if ab == nil {
		return
	}
	c := replayMarkCollector{storefront: ab.Storefront}
	for i := range ab.Months {
		for j := range ab.Months[i].TopSongs {
			c.addMediaRef(&ab.Months[i].TopSongs[j])
		}
		for j := range ab.Months[i].TopArtists {
			c.addMediaRef(&ab.Months[i].TopArtists[j])
		}
		for j := range ab.Months[i].TopAlbums {
			c.addMediaRef(&ab.Months[i].TopAlbums[j])
		}
	}
	c.apply(ctx, s)
}

func (s *Server) markReplayMilestones(ctx context.Context, ms *domain.ReplayMilestones) {
	if ms == nil {
		return
	}
	c := replayMarkCollector{storefront: ms.Storefront}
	for i := range ms.Milestones {
		for j := range ms.Milestones[i].TopSongs {
			c.addMediaRef(&ms.Milestones[i].TopSongs[j])
		}
		for j := range ms.Milestones[i].TopArtists {
			c.addMediaRef(&ms.Milestones[i].TopArtists[j])
		}
		for j := range ms.Milestones[i].TopAlbums {
			c.addMediaRef(&ms.Milestones[i].TopAlbums[j])
		}
	}
	c.apply(ctx, s)
}
