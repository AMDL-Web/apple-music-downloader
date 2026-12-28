package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"amdl/internal/applelibrary"
	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/jobs"
)

// AppleLibraryService is the cache of each account's Apple Music library and
// its sync (internal/applelibrary.Set). Every read is served from the cache;
// an empty account is the default account.
type AppleLibraryService interface {
	List(ctx context.Context, account string, q applelibrary.Query) (applelibrary.Page, error)
	Scan(ctx context.Context, account, kind string, fn func(domain.AppleLibraryItem) error) error
	PlaylistTracks(ctx context.Context, account, playlistID string) (applelibrary.Tracks, error)
	Trigger(ctx context.Context, account, mode string) (applelibrary.AccountStatus, error)
	Status(ctx context.Context) applelibrary.SetStatus
	Running(ctx context.Context, account string) string
	// Membership reports which catalog ids of a search group are in the
	// cached library of the account that serves storefront; nil when the
	// cache cannot tell.
	Membership(ctx context.Context, storefront, kind string, catalogIDs []string) map[string]bool
}

const (
	appleLibraryDefaultLimit  = 50
	appleLibraryMaxLimit      = 200
	appleLibraryMaxQRunes     = 200
	appleLibraryMarkChunkSize = 500
)

// appleLibraryList answers GET /apple-library/{kind}.
func (s *Server) appleLibraryList(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if !isAppleLibraryKind(kind) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "kind must be albums, songs, playlists, artists or music-videos")
		return
	}
	q := r.URL.Query()
	limit, offset, err := parseBrowsePage(q, appleLibraryDefaultLimit, appleLibraryMaxLimit)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	sortBy := strings.TrimSpace(q.Get("sort"))
	if sortBy == "" {
		sortBy = "added"
		if kind == string(applemusic.LibraryArtists) {
			sortBy = "name"
		}
	}
	switch {
	case sortBy == "name":
	case sortBy == "added" && kind != string(applemusic.LibraryArtists):
	case sortBy == "artist" && (kind == string(applemusic.LibraryAlbums) || kind == string(applemusic.LibrarySongs) || kind == string(applemusic.LibraryMusicVideos)):
	default:
		writeError(w, http.StatusBadRequest, CodeInvalidRequest,
			"sort must be added, name or artist; artists sort by name only, artist applies to albums, songs and music-videos")
		return
	}
	desc := sortBy == "added"
	switch q.Get("order") {
	case "":
	case "asc":
		desc = false
	case "desc":
		desc = true
	default:
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "order must be asc or desc")
		return
	}
	text := strings.Join(strings.Fields(q.Get("q")), " ")
	if len([]rune(text)) > appleLibraryMaxQRunes {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, fmt.Sprintf("q must be at most %d characters", appleLibraryMaxQRunes))
		return
	}
	page, err := s.appleLibrary.List(r.Context(), q.Get("account"), applelibrary.Query{
		Kind: kind, Sort: sortBy, Desc: desc, Q: text, Limit: limit, Offset: offset,
	})
	if err != nil {
		writeAppleLibraryError(w, err, "list apple library")
		return
	}
	if kind == string(applemusic.LibrarySongs) {
		s.rememberAppleLibrarySongPreviews(page.Items)
	}
	s.markAppleLibraryItems(r.Context(), kind, page.Items)
	writeJSON(w, http.StatusOK, page)
}

func appleLibraryMarkID(kind string, it domain.AppleLibraryItem) string {
	if it.CatalogID != "" {
		return it.CatalogID
	}
	switch kind {
	case string(applemusic.LibrarySongs):
		if it.Uploaded && applemusic.IsLibrarySongID(it.ID) {
			return it.ID
		}
	case string(applemusic.LibraryAlbums):
		if applemusic.IsLibraryAlbumID(it.ID) {
			return it.ID
		}
	case string(applemusic.LibraryPlaylists):
		if applemusic.IsLibraryPlaylistID(it.ID) {
			return it.ID
		}
	}
	return ""
}

func (s *Server) markAppleLibraryItems(ctx context.Context, kind string, items []domain.AppleLibraryItem) {
	var typ applemusic.URLType
	switch kind {
	case string(applemusic.LibraryAlbums):
		typ = applemusic.TypeAlbum
	case string(applemusic.LibraryPlaylists):
		typ = applemusic.TypePlaylist
	case string(applemusic.LibraryMusicVideos):
		typ = applemusic.TypeVideo
	case string(applemusic.LibrarySongs):
		typ = applemusic.TypeSong
	default:
		return
	}
	var ids []string
	for _, it := range items {
		if id := appleLibraryMarkID(kind, it); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	marks, err := s.resourceMarks(ctx, typ, ids)
	if err != nil {
		return
	}
	for i := range items {
		if id := appleLibraryMarkID(kind, items[i]); id != "" {
			if m, ok := marks[id]; ok {
				items[i].Resource = &m
			}
		}
	}
}

type libraryAlbumReader interface {
	LibraryAlbum(ctx context.Context, mediaUserToken, libraryAlbumID string) (applemusic.Collection, error)
}

// appleLibraryAlbum answers GET /apple-library/albums/{album_id}: reads a
// personal library album (l.*) and its tracks (including user-uploaded songs)
// via the account's media-user-token and returns the AlbumResponse schema.
func (s *Server) appleLibraryAlbum(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("album_id"))
	if !applemusic.IsLibraryAlbumID(id) || len(id) > 64 {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "album_id must be a library album id (l.…)")
		return
	}
	reader, ok := s.catalog.(libraryAlbumReader)
	if !ok || s.tokens == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "library album reads are not available on this server")
		return
	}
	account := strings.TrimSpace(r.URL.Query().Get("account"))
	explicitAccount := account != ""
	storefront := ""
	if account == "" && s.store != nil {
		if owner, found, err := s.store.AppleLibraryItemOwner(r.Context(), "albums", id); err == nil && found {
			account = owner
		}
	}
	if account == "" {
		account = s.tokens.DefaultAccount()
	}
	if account != "" && s.store != nil {
		acct, err := s.store.GetAccount(r.Context(), account)
		if err != nil {
			if explicitAccount {
				writeAppleLibraryError(w, applelibrary.ErrAccountNotFound, "read apple library album")
				return
			}
		} else {
			storefront = strings.ToLower(strings.TrimSpace(acct.Region))
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
	defer cancel()
	pass := s.tokens.BeginPass(ctx, account)
	if pass == nil {
		writeAppleLibraryError(w, applelibrary.UnavailableError{Reason: applelibrary.ReasonNoToken}, "read apple library album")
		return
	}
	ctx, release := pass.Bind(ctx)
	defer release()
	if storefront == "" {
		if sf, err := s.browseStorefront(r.URL.Query()); err == nil {
			storefront = sf
		}
	}
	album, err := reader.LibraryAlbum(ctx, pass.Initial(), id)
	if err != nil && applemusic.IsUserTokenRejected(err) && pass.Reject() {
		if refreshed, rerr := pass.Refresh(ctx, pass.Initial()); rerr == nil && refreshed != "" && refreshed != pass.Initial() {
			album, err = reader.LibraryAlbum(ctx, refreshed, id)
		}
	}
	if err != nil {
		if applemusic.IsUserTokenRejected(err) {
			writeAppleLibraryError(w, applelibrary.UnavailableError{Reason: applelibrary.ReasonTokenRefused}, "read apple library album")
			return
		}
		s.writeCatalogError(ctx, w, r, err, lookupTimeout, nil, "library album failed", "album_id", id, "account", account)
		return
	}
	s.rememberAlbumPreview(storefront, id, album)
	resp := newAlbumResponse(storefront, id, album)
	if resp.Resource = s.resourceMark(ctx, applemusic.TypeAlbum, id); resp.Resource != nil {
		if states, err := s.store.AlbumTrackStates(ctx, id); err == nil {
			for i := range resp.Tracks {
				if st := states[resp.Tracks[i].ID]; st != "" {
					resp.Tracks[i].State = st
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// appleLibraryPlaylistTracks answers GET
// /apple-library/playlists/{playlist_id}/tracks.
func (s *Server) appleLibraryPlaylistTracks(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("playlist_id")
	if id == "" || len(id) > 64 {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "playlist_id must be a library playlist id (p.…)")
		return
	}
	tracks, err := s.appleLibrary.PlaylistTracks(r.Context(), r.URL.Query().Get("account"), id)
	if errors.Is(err, applelibrary.ErrPlaylistNotFound) {
		writeError(w, http.StatusNotFound, CodeCatalogNotFound, fmt.Sprintf("playlist %s is not in the cached Apple library", id))
		return
	}
	if err != nil {
		writeAppleLibraryError(w, err, "read apple library playlist tracks")
		return
	}
	writeJSON(w, http.StatusOK, tracks)
}

type appleLibrarySyncRequest struct {
	Mode    string `json:"mode"`
	Account string `json:"account"`
}

// appleLibrarySync answers POST /apple-library/sync: it starts a pass of the
// account (the default one when the body names none) in the background and
// answers 202 with that account's status, whose current.id is the pass.
func (s *Server) appleLibrarySync(w http.ResponseWriter, r *http.Request) {
	var req appleLibrarySyncRequest
	if r.ContentLength != 0 {
		if !decodeJSONBody(w, r, &req, true) {
			return
		}
	}
	switch req.Mode {
	case "":
		req.Mode = applelibrary.ModeFull
	case applelibrary.ModeFull, applelibrary.ModeIncremental:
	default:
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "mode must be full or incremental")
		return
	}
	status, err := s.appleLibrary.Trigger(r.Context(), req.Account, req.Mode)
	if errors.Is(err, applelibrary.ErrRunning) {
		syncID := s.appleLibrary.Running(r.Context(), req.Account)
		details := map[string]any{"sync_id": syncID}
		if acctStatus, ok := s.findAppleLibraryAccountStatus(r.Context(), req.Account, syncID); ok {
			details["status"] = acctStatus
			if syncID != "" {
				s.watchAppleLibrarySync(acctStatus.AccountID, syncID)
			}
		} else if syncID != "" {
			s.watchAppleLibrarySync(req.Account, syncID)
		}
		writeErrorDetails(w, http.StatusConflict, CodeAppleLibrarySyncRunning, err.Error(), details)
		return
	}
	if err != nil {
		writeAppleLibraryError(w, err, "start apple library sync")
		return
	}
	s.invalidate(domain.StateLibrarySync, domain.StateLibrary)
	if status.Current != nil && status.Current.ID != "" {
		s.watchAppleLibrarySync(status.AccountID, status.Current.ID)
	}
	writeJSON(w, http.StatusAccepted, status)
}

// appleLibraryStatus answers GET /apple-library/status.
func (s *Server) appleLibraryStatus(w http.ResponseWriter, r *http.Request) {
	st := s.appleLibrary.Status(r.Context())
	for _, acct := range st.Accounts {
		if acct.Current != nil && acct.Current.ID != "" {
			s.watchAppleLibrarySync(acct.AccountID, acct.Current.ID)
		}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) findAppleLibraryAccountStatus(ctx context.Context, account, syncID string) (applelibrary.AccountStatus, bool) {
	st := s.appleLibrary.Status(ctx)
	if account != "" {
		for _, a := range st.Accounts {
			if a.AccountID == account {
				return a, true
			}
		}
	}
	if syncID != "" {
		for _, a := range st.Accounts {
			if a.Current != nil && a.Current.ID == syncID {
				return a, true
			}
		}
	}
	for _, a := range st.Accounts {
		if a.Current != nil {
			return a, true
		}
	}
	return applelibrary.AccountStatus{}, false
}

const appleLibrarySyncWatchInterval = 100 * time.Millisecond

// watchAppleLibrarySync observes an active Apple Music library sync pass and
// pushes SSE state invalidation beacons on phase/kind transitions and on
// completion so desktop/console clients never stay blind during idle polling.
func (s *Server) watchAppleLibrarySync(account, syncID string) {
	if s == nil || s.appleLibrary == nil || s.hub == nil || s.streams == nil || syncID == "" {
		return
	}
	key := account
	s.appleSyncWatchMu.Lock()
	if s.appleSyncWatchClosed || s.streams.Err() != nil {
		s.appleSyncWatchMu.Unlock()
		return
	}
	if s.appleSyncWatchers == nil {
		s.appleSyncWatchers = make(map[string]string)
	}
	if s.appleSyncWatchers[key] == syncID {
		s.appleSyncWatchMu.Unlock()
		return
	}
	s.appleSyncWatchers[key] = syncID
	s.appleSyncWatchWG.Add(1)
	s.appleSyncWatchMu.Unlock()

	go func() {
		defer func() {
			s.appleSyncWatchMu.Lock()
			if s.appleSyncWatchers[key] == syncID {
				delete(s.appleSyncWatchers, key)
			}
			s.appleSyncWatchMu.Unlock()
			s.appleSyncWatchWG.Done()
		}()

		tick := time.NewTicker(appleLibrarySyncWatchInterval)
		defer tick.Stop()
		var lastSig string
		for {
			select {
			case <-s.streams.Done():
				return
			case <-tick.C:
			}
			if s.streams.Err() != nil {
				return
			}
			if s.appleLibrary.Running(s.streams, account) != syncID {
				s.invalidate(domain.StateLibrarySync, domain.StateLibrary)
				return
			}
			if acct, ok := s.findAppleLibraryAccountStatus(s.streams, account, syncID); ok && acct.Current != nil {
				sig := acct.State + "|" + acct.Current.Phase + "|" + acct.Current.Kind
				if lastSig != "" && sig != lastSig {
					s.invalidate(domain.StateLibrarySync, domain.StateLibrary)
				}
				lastSig = sig
			}
		}
	}()
}

type appleLibraryDownloadRequest struct {
	Kind      string                    `json:"kind"`
	Account   string                    `json:"account"`
	Q         string                    `json:"q"`
	Preview   bool                      `json:"preview"`
	Overrides *config.DownloadOverrides `json:"overrides,omitempty"`
}

type appleLibraryDownloadResponse struct {
	Kind               string `json:"kind"`
	Account            string `json:"account,omitempty"`
	Q                  string `json:"q,omitempty"`
	Preview            bool   `json:"preview"`
	Total              int    `json:"total"`
	Eligible           int    `json:"eligible"`
	Queued             int    `json:"queued"`
	SkippedDownloaded  int    `json:"skipped_downloaded"`
	SkippedActive      int    `json:"skipped_active"`
	SkippedUnavailable int    `json:"skipped_unavailable"`
	Failed             int    `json:"failed"`
}

// appleLibraryDownload answers POST /apple-library/download: scans the cached
// Apple Music library of one kind (albums, songs, or playlists) and optional
// filter q, classifies items against existing download records, and (unless
// preview is true) submits all eligible URLs in controlled batches.
func (s *Server) appleLibraryDownload(w http.ResponseWriter, r *http.Request) {
	var req appleLibraryDownloadRequest
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	kind := strings.TrimSpace(req.Kind)
	if !isAppleLibraryDownloadKind(kind) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "kind must be albums, songs, playlists or music-videos")
		return
	}
	text := strings.TrimSpace(req.Q)
	if len([]rune(text)) > appleLibraryMaxQRunes {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, fmt.Sprintf("q must be at most %d characters", appleLibraryMaxQRunes))
		return
	}
	if req.Overrides != nil {
		if _, err := req.Overrides.ApplyValidated(s.currentConfig()); err != nil {
			writeError(w, http.StatusUnprocessableEntity, CodeInvalidOverrides, "invalid overrides: "+err.Error())
			return
		}
	}

	ctx := r.Context()
	account := strings.TrimSpace(req.Account)
	resp := appleLibraryDownloadResponse{
		Kind:    kind,
		Account: account,
		Q:       text,
		Preview: req.Preview,
	}

	var pendingSongs map[string]bool
	if kind == string(applemusic.LibrarySongs) && s.store != nil {
		if pending, err := s.store.ListPending(ctx, domain.PendingAddPending); err == nil && len(pending) > 0 {
			pendingSongs = make(map[string]bool, len(pending))
			for _, p := range pending {
				if p.Kind == domain.PendingSong && p.CatalogID != "" {
					pendingSongs[p.CatalogID] = true
				}
			}
		}
	}

	// Match q in Go with Unicode case folding (matching desktop filterAppleItems)
	// rather than SQLite's ASCII-only LIKE, and preserve internal whitespace.
	needle := strings.ToLower(text)
	var matched []domain.AppleLibraryItem
	if err := s.appleLibrary.Scan(ctx, account, kind, func(it domain.AppleLibraryItem) error {
		if needle == "" || appleLibraryItemMatches(it, needle) {
			matched = append(matched, it)
		}
		return nil
	}); err != nil {
		writeAppleLibraryError(w, err, "list apple library for download")
		return
	}

	resp.Total = len(matched)
	var candidates []string
	seenURLs := map[string]bool{}
	for start := 0; start < len(matched); start += appleLibraryMarkChunkSize {
		chunk := matched[start:min(start+appleLibraryMarkChunkSize, len(matched))]
		s.markAppleLibraryItems(ctx, kind, chunk)
		for _, it := range chunk {
			u := strings.TrimSpace(it.URL)
			if u == "" {
				resp.SkippedUnavailable++
				continue
			}
			if markID := appleLibraryMarkID(kind, it); markID != "" && pendingSongs[markID] {
				resp.SkippedActive++
				continue
			}
			switch classifyAppleLibraryItem(kind, it.Resource) {
			case appleItemDownloaded:
				resp.SkippedDownloaded++
				continue
			case appleItemActive:
				resp.SkippedActive++
				continue
			}
			if seenURLs[u] {
				resp.SkippedActive++
				continue
			}
			seenURLs[u] = true
			candidates = append(candidates, u)
		}
	}
	resp.Eligible = len(candidates)

	if req.Preview || len(candidates) == 0 {
		writeJSON(w, http.StatusOK, resp)
		return
	}

	for start := 0; start < len(candidates); start += maxBatchSubmitURLs {
		if err := ctx.Err(); err != nil {
			break
		}
		end := min(start+maxBatchSubmitURLs, len(candidates))
		batch := s.manager.SubmitBatchWith(ctx, candidates[start:end], req.Overrides, jobs.SubmitOptions{})
		for _, res := range batch.Results {
			switch res.Status {
			case domain.SubmitAccepted, domain.SubmitPending:
				resp.Queued++
			case domain.SubmitAlreadyDownloaded:
				resp.SkippedDownloaded++
			case domain.SubmitDuplicateActive, domain.SubmitDuplicateInRequest:
				resp.SkippedActive++
			default:
				resp.Failed++
			}
		}
	}

	status := http.StatusOK
	if resp.Queued > 0 {
		status = http.StatusAccepted
	}
	writeJSON(w, status, resp)
}

type appleItemClass int

const (
	appleItemEligible appleItemClass = iota
	appleItemDownloaded
	appleItemActive
)

func classifyAppleLibraryItem(kind string, mark *domain.ResourceMark) appleItemClass {
	if mark == nil {
		return appleItemEligible
	}
	switch kind {
	case string(applemusic.LibraryAlbums):
		// Only skip an active album run when it already wants the entire album;
		// a song-only run (WantedAll=false) can still be promoted to the full album.
		if mark.ActiveJobID != "" && mark.WantedAll {
			return appleItemActive
		}
		if mark.State == domain.RecordComplete && mark.WantedAll {
			return appleItemDownloaded
		}
	case string(applemusic.LibraryPlaylists), string(applemusic.LibraryMusicVideos):
		if mark.ActiveJobID != "" {
			return appleItemActive
		}
		if mark.State == domain.RecordComplete {
			return appleItemDownloaded
		}
	case string(applemusic.LibrarySongs):
		if mark.SongState == domain.AudioDone {
			return appleItemDownloaded
		}
		if mark.ActiveJobID != "" && (mark.SongState == domain.AudioPending || mark.SongState == domain.AudioRunning) {
			return appleItemActive
		}
	}
	return appleItemEligible
}

func appleLibraryItemMatches(it domain.AppleLibraryItem, needle string) bool {
	return strings.Contains(strings.ToLower(it.Name), needle) ||
		strings.Contains(strings.ToLower(it.ArtistName), needle) ||
		strings.Contains(strings.ToLower(it.AlbumName), needle)
}

func isAppleLibraryDownloadKind(kind string) bool {
	return kind == string(applemusic.LibraryAlbums) ||
		kind == string(applemusic.LibrarySongs) ||
		kind == string(applemusic.LibraryPlaylists) ||
		kind == string(applemusic.LibraryMusicVideos)
}

func writeAppleLibraryError(w http.ResponseWriter, err error, op string) {
	if errors.Is(err, applelibrary.ErrAccountNotFound) {
		writeError(w, http.StatusNotFound, CodeAccountNotFound, err.Error())
		return
	}
	var unavailable applelibrary.UnavailableError
	if errors.As(err, &unavailable) {
		writeErrorDetails(w, http.StatusServiceUnavailable, CodeAppleLibraryUnavailable, unavailable.Error(),
			map[string]string{"reason": unavailable.Reason})
		return
	}
	writeStoreError(w, op, err)
}

func isAppleLibraryKind(kind string) bool {
	for _, k := range applemusic.LibraryKinds {
		if string(k) == kind {
			return true
		}
	}
	return false
}

// markAppleLibrary sets in_apple_library on search hits: Apple's own mark
// when the search carried a usable media-user-token, else the cache's answer
// of the account that serves storefront, for kinds that cache has read in
// full; otherwise the field stays out.
func (s *Server) markAppleLibrary(ctx context.Context, storefront string, group applemusic.SearchType, hits []*searchHit, live map[string]bool) {
	var missing []string
	for _, h := range hits {
		if in, ok := live[h.ID]; ok {
			h.InAppleLibrary = &in
		} else {
			missing = append(missing, h.ID)
		}
	}
	if len(missing) == 0 {
		return
	}
	cached := s.appleLibrary.Membership(ctx, storefront, string(group), missing)
	if cached == nil {
		return
	}
	for _, h := range hits {
		if h.InAppleLibrary != nil {
			continue
		}
		if in, ok := cached[h.ID]; ok {
			h.InAppleLibrary = &in
		}
	}
}
