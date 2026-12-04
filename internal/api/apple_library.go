package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"amdl/internal/applelibrary"
	"amdl/internal/applemusic"
	"amdl/internal/domain"
)

// AppleLibraryService is the cache of each account's Apple Music library and
// its sync (internal/applelibrary.Set). Every read is served from the cache;
// an empty account is the default account.
type AppleLibraryService interface {
	List(ctx context.Context, account string, q applelibrary.Query) (applelibrary.Page, error)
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
	appleLibraryDefaultLimit = 50
	appleLibraryMaxLimit     = 200
	appleLibraryMaxQRunes    = 200
)

// appleLibraryList answers GET /apple-library/{kind}.
func (s *Server) appleLibraryList(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if !isAppleLibraryKind(kind) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "kind must be albums, songs, playlists or artists")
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
	case sortBy == "artist" && (kind == string(applemusic.LibraryAlbums) || kind == string(applemusic.LibrarySongs)):
	default:
		writeError(w, http.StatusBadRequest, CodeInvalidRequest,
			"sort must be added, name or artist; artists sort by name only, artist applies to albums and songs")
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
	s.markAppleLibraryItems(r.Context(), kind, page.Items)
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) markAppleLibraryItems(ctx context.Context, kind string, items []domain.AppleLibraryItem) {
	var typ applemusic.URLType
	switch kind {
	case string(applemusic.LibraryAlbums):
		typ = applemusic.TypeAlbum
	case string(applemusic.LibraryPlaylists):
		typ = applemusic.TypePlaylist
	case string(applemusic.LibrarySongs):
		typ = applemusic.TypeSong
	default:
		return
	}
	var ids []string
	for _, it := range items {
		if it.CatalogID != "" {
			ids = append(ids, it.CatalogID)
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
		if m, ok := marks[items[i].CatalogID]; ok {
			items[i].Resource = &m
		}
	}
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
		writeErrorDetails(w, http.StatusConflict, CodeAppleLibrarySyncRunning, err.Error(),
			map[string]string{"sync_id": s.appleLibrary.Running(r.Context(), req.Account)})
		return
	}
	if err != nil {
		writeAppleLibraryError(w, err, "start apple library sync")
		return
	}
	writeJSON(w, http.StatusAccepted, status)
}

// appleLibraryStatus answers GET /apple-library/status.
func (s *Server) appleLibraryStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.appleLibrary.Status(r.Context()))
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
