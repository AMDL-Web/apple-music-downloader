package api

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"amdl/internal/applelibrary"
	"amdl/internal/applemusic"
	"amdl/internal/domain"
)

// playlistIDPattern is a catalog playlist id: "pl." and Apple's letters,
// digits and dashes, "pl.u-" for one a person shared.
var playlistIDPattern = regexp.MustCompile(`^pl\.[A-Za-z0-9._-]{1,200}$`)

type libraryPlaylistReader interface {
	LibraryPlaylist(ctx context.Context, mediaUserToken, libraryPlaylistID string) (applemusic.Collection, error)
}

// getPlaylist answers GET /playlists/{playlist_id}: the playlist's metadata
// and its song list, the songs a playlist download takes, in its order, in
// the AlbumResponse shape (PlaylistResponse). Accepts both catalog (pl.*) and
// personal library (p.*) playlist IDs.
func (s *Server) getPlaylist(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("playlist_id"))
	isLibrary := applemusic.IsLibraryPlaylistID(id) && len(id) <= 64
	if !playlistIDPattern.MatchString(id) && !isLibrary {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "playlist_id must be an Apple Music catalog (pl.…) or library (p.…) playlist id")
		return
	}
	storefront, err := s.browseStorefront(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
	defer cancel()
	var playlist applemusic.Collection
	if isLibrary {
		reader, ok := s.catalog.(libraryPlaylistReader)
		if !ok || s.tokens == nil {
			writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "library playlist reads are not available on this server")
			return
		}
		account := strings.TrimSpace(r.URL.Query().Get("account"))
		if account == "" && s.store != nil {
			if owner, found, oerr := s.store.AppleLibraryItemOwner(r.Context(), "playlists", id); oerr == nil && found {
				account = owner
			}
		}
		if account == "" {
			account = s.tokens.AccountFor(storefront)
		}
		if account == "" {
			account = s.tokens.DefaultAccount()
		}
		pass := s.tokens.BeginPass(ctx, account)
		if pass == nil {
			writeAppleLibraryError(w, applelibrary.UnavailableError{Reason: applelibrary.ReasonNoToken}, "read apple library playlist")
			return
		}
		callCtx, release := pass.Bind(ctx)
		playlist, err = reader.LibraryPlaylist(callCtx, pass.Initial(), id)
		if err != nil && applemusic.IsUserTokenRejected(err) && pass.Reject() {
			if refreshed, rerr := pass.Refresh(callCtx, pass.Initial()); rerr == nil && refreshed != "" && refreshed != pass.Initial() {
				playlist, err = reader.LibraryPlaylist(callCtx, refreshed, id)
			}
		}
		release()
		if err != nil {
			if applemusic.IsUserTokenRejected(err) {
				writeAppleLibraryError(w, applelibrary.UnavailableError{Reason: applelibrary.ReasonTokenRefused}, "read apple library playlist")
				return
			}
			s.writeCatalogError(ctx, w, r, err, lookupTimeout, nil, "library playlist failed", "playlist_id", id, "account", account)
			return
		}
	} else {
		playlist, err = s.catalog.Playlist(ctx, storefront, id, s.tokens.PlaylistCoverToken(ctx, storefront, id))
		if err != nil {
			s.writeCatalogError(ctx, w, r, err, lookupTimeout, nil, "playlist failed", "playlist_id", id, "storefront", storefront)
			return
		}
	}
	s.rememberPlaylistPreview(storefront, id, playlist)
	resp := newPlaylistResponse(storefront, id, playlist)
	for i := range resp.Tracks {
		if i < len(playlist.Tracks) && playlist.Tracks[i].Unavailable {
			resp.Tracks[i].URL = ""
			resp.Tracks[i].State = domain.AudioUnavailable
		}
	}
	if resp.Resource = s.resourceMark(ctx, applemusic.TypePlaylist, id); resp.Resource != nil {
		if states, err := s.store.RecordTrackStates(ctx, domain.ResourcePlaylist, id); err == nil {
			for i := range resp.Tracks {
				if st := states[resp.Tracks[i].ID]; st != "" {
					resp.Tracks[i].State = st
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// newPlaylistResponse builds the answer: the curator as the artist, each
// song on disc 1 at its place in the list.
func newPlaylistResponse(storefront, id string, playlist applemusic.Collection) albumResponse {
	resp := albumResponse{
		Storefront: storefront, ID: id, URL: hitURL(applemusic.TypePlaylist, storefront, id, playlist.URL),
		Title: playlist.Name, ArtistName: playlist.Artist,
		ArtworkURL: playlist.ArtworkURL, ArtworkBgColor: playlist.ArtworkColors.BgColor,
		ArtworkTextColor1: playlist.ArtworkColors.TextColor1, ArtworkTextColor2: playlist.ArtworkColors.TextColor2,
		ArtworkTextColor3: playlist.ArtworkColors.TextColor3, ArtworkTextColor4: playlist.ArtworkColors.TextColor4,
		TrackCount: len(playlist.Tracks), AudioTraits: playlist.AudioTraits,
		Tracks: make([]albumTrack, 0, len(playlist.Tracks)),
	}
	if len(playlist.Tracks) > 0 {
		resp.DiscCount = 1
	}
	for i, song := range playlist.Tracks {
		art, colors := song.DisplayArtwork()
		urlType := applemusic.TypeSong
		trackKind := ""
		if song.IsMusicVideo() {
			urlType = applemusic.TypeVideo
			trackKind = string(song.MediaKind())
		}
		resp.Tracks = append(resp.Tracks, albumTrack{
			ID: song.ID, Kind: trackKind, URL: hitURL(urlType, storefront, song.ID, song.URL),
			DiscNumber: 1, TrackNumber: i + 1, Name: song.Name, ArtistName: song.ArtistName,
			ArtistCredits: song.ArtistCredits,
			AlbumName:     song.AlbumName, ArtworkURL: art, ArtworkBgColor: colors.BgColor,
			DurationMS: song.DurationInMillis, ContentRating: song.ContentRating,
			AppleDigitalMaster: song.AppleDigitalMaster, AudioTraits: song.AudioTraits, HasLyrics: song.HasLyrics,
		})
	}
	return resp
}
