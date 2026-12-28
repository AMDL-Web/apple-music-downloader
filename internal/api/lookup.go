package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/logging"
)

// CatalogService reads the Apple Music catalog metadata that POST /lookup
// previews and GET /search, GET /artists/{id}/albums and GET /albums/{id}
// browse. Each method is one light read (a song, album or playlist read pages
// through its tracks); none reads motion artwork or Enhanced HLS.
// *applemusic.CatalogClient implements it.
type CatalogService interface {
	SongMetadata(ctx context.Context, storefront, id string) (applemusic.Song, error)
	SongsByISRC(ctx context.Context, storefront, isrc string) ([]applemusic.Song, error)
	Album(ctx context.Context, storefront, id string) (applemusic.Collection, error)
	Playlist(ctx context.Context, storefront, id, mediaUserToken string) (applemusic.Collection, error)
	Station(ctx context.Context, storefront, id string) (applemusic.StationInfo, error)
	Artist(ctx context.Context, storefront, id string) (applemusic.Artist, error)
	SearchSuggestions(ctx context.Context, storefront, term string, limit int) ([]string, error)
	Search(ctx context.Context, storefront, term string, types []applemusic.SearchType, limit, offset int, mediaUserToken string) (applemusic.SearchResults, error)
	ArtistAlbumsPage(ctx context.Context, storefront, id string, limit, offset int) (applemusic.AlbumPage, error)
	ArtistDiscography(ctx context.Context, storefront, id string) (applemusic.ArtistDiscography, error)
}

// lookupTimeout bounds one lookup: the album and playlist reads page through
// their track lists, and a preview that takes longer is no longer a preview.
const lookupTimeout = 15 * time.Second

// lookupLinkFields is the parsed link: the LookupLink schema, also sent as
// details.link when a lookup fails after the link parsed.
type lookupLinkFields struct {
	Input      string             `json:"input"`
	Type       applemusic.URLType `json:"type"`
	Storefront string             `json:"storefront"`
	ID         string             `json:"id"`
	TrackID    string             `json:"track_id,omitempty"`
}

// lookupResponse is the LookupResponse schema. The metadata fields carry the
// names and meaning of the matching Job fields.
type lookupResponse struct {
	lookupLinkFields
	// StorefrontRead is the catalog storefront for artist shelves, even
	// when it matches the link. Other types report only a fallback.
	StorefrontRead      string   `json:"storefront_read,omitempty"`
	Title               string   `json:"title"`
	ArtistName          string   `json:"artist_name,omitempty"`
	ArtistID            string   `json:"artist_id,omitempty"`
	ArtistURL           string   `json:"artist_url,omitempty"`
	CuratorName         string   `json:"curator_name,omitempty"`
	AlbumName           string   `json:"album_name,omitempty"`
	AlbumID             string   `json:"album_id,omitempty"`
	ArtworkURL          string   `json:"artwork_url,omitempty"`
	ArtworkBgColor      string   `json:"artwork_bg_color,omitempty"`
	ArtworkTextColor1   string   `json:"artwork_text_color1,omitempty"`
	ArtworkTextColor2   string   `json:"artwork_text_color2,omitempty"`
	ArtworkTextColor3   string   `json:"artwork_text_color3,omitempty"`
	ArtworkTextColor4   string   `json:"artwork_text_color4,omitempty"`
	ReleaseDate         string   `json:"release_date,omitempty"`
	Genre               string   `json:"genre,omitempty"`
	TrackCount          int      `json:"track_count,omitempty"`
	DurationMS          int      `json:"duration_ms,omitempty"`
	ContentRating       string   `json:"content_rating,omitempty"`
	AppleDigitalMaster  bool     `json:"apple_digital_master,omitempty"`
	AudioTraits         []string `json:"audio_traits,omitempty"`
	NeedsMediaUserToken bool     `json:"needs_media_user_token,omitempty"`
	// ArtistCredits are the song or album's named artists in catalog order.
	ArtistCredits []applemusic.ArtistCredit `json:"artist_credits,omitempty"`
	// Resource is the record holding the link's album, playlist or song;
	// absent when none does.
	Resource *domain.ResourceMark `json:"resource,omitempty"`
}

func (r *lookupResponse) setArtwork(url string, colors applemusic.ArtworkColors) {
	r.ArtworkURL = url
	r.ArtworkBgColor = colors.BgColor
	r.ArtworkTextColor1 = colors.TextColor1
	r.ArtworkTextColor2 = colors.TextColor2
	r.ArtworkTextColor3 = colors.TextColor3
	r.ArtworkTextColor4 = colors.TextColor4
}

// notDownloadableError is a link that parses and resolves but that no job can
// download (a live radio station); the lookup answers 400 with its message.
type notDownloadableError struct{ message string }

func (e notDownloadableError) Error() string { return e.message }

// lookupLink previews one Apple Music link without creating a job: the link as
// a submission would parse it, plus the catalog metadata a job row shows.
func (s *Server) lookupLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	input := strings.TrimSpace(req.URL)
	if input == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "url is required")
		return
	}
	cfg := s.currentConfig()
	if parsedISRC, isISRC, err := applemusic.ParseISRC(input); isISRC {
		if err != nil {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
		defer cancel()
		sf, readSF := s.lookupISRCStorefront(ctx, cfg, parsedISRC.Storefront)
		if readSF == "" {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "cannot determine storefront for ISRC lookup; specify isrc:<storefront>:<code> or configure catalog.default_storefront")
			return
		}
		errDetails := map[string]any{"link": lookupLinkFields{Input: input, Type: applemusic.TypeSong, Storefront: sf, ID: parsedISRC.ISRC}}
		songs, err := s.catalog.SongsByISRC(ctx, readSF, parsedISRC.ISRC)
		if err != nil {
			s.writeCatalogError(ctx, w, r, err, lookupTimeout, errDetails, "lookup failed", "link", input)
			return
		}
		if len(songs) == 0 {
			s.writeCatalogError(ctx, w, r, applemusic.ErrISRCNotFound(readSF, parsedISRC.ISRC), lookupTimeout, errDetails, "lookup failed", "link", input)
			return
		}
		song := songs[0]
		s.rememberSongAlbumPreview(readSF, song)
		resp := songLookupResponse(song)
		resp.lookupLinkFields = lookupLinkFields{Input: input, Type: applemusic.TypeSong, Storefront: sf, ID: song.ID}
		if readSF != "" && !strings.EqualFold(readSF, sf) {
			resp.StorefrontRead = strings.ToLower(readSF)
		}
		resp.Resource = s.resourceMark(r.Context(), applemusic.TypeSong, song.ID)
		writeJSON(w, http.StatusOK, resp)
		return
	}
	parsed, err := applemusic.ParseWithAlbumTrackMode(input, cfg.Catalog.AlbumTrackURLMode)
	if err != nil {
		// Same split as the submission validator: a bad mode is the server's
		// config (validated at load, so unexpected), anything else the link.
		if strings.Contains(err.Error(), "album_track_url_mode") {
			writeError(w, http.StatusInternalServerError, CodeInternalError, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "not a supported Apple Music link: "+err.Error())
		return
	}
	link := lookupLinkFields{Input: input, Type: parsed.Type, Storefront: parsed.Storefront, ID: parsed.ID, TrackID: parsed.TrackID}
	details := map[string]any{"link": link}
	ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
	defer cancel()
	read := s.readStorefront(ctx, parsed)
	resp, err := s.previewLink(ctx, read)
	switch {
	case err == nil:
		resp.lookupLinkFields = link
		if parsed.Type == applemusic.TypeArtist || !strings.EqualFold(read.Storefront, parsed.Storefront) {
			resp.StorefrontRead = strings.ToLower(read.Storefront)
		}
		resp.Resource = s.resourceMark(r.Context(), parsed.Type, parsed.ID)
		writeJSON(w, http.StatusOK, resp)
	case errors.As(err, new(notDownloadableError)):
		writeErrorDetails(w, http.StatusBadRequest, CodeInvalidRequest, err.Error(), details)
	default:
		s.writeCatalogError(ctx, w, r, err, lookupTimeout, details, "lookup failed", "link", link.Input)
	}
}

// readStorefront returns parsed with the storefront its download reads in,
// so the preview shows what the run gets (or that it gets nothing): the
// link's for a station, or when an account serves it; the default account's
// for another song, album, playlist, music video or artist; the link's when
// that cannot be read.
func (s *Server) readStorefront(ctx context.Context, parsed applemusic.ParsedURL) applemusic.ParsedURL {
	if s.accountStorefront == nil || s.tokens.Serves(parsed.Storefront) {
		return parsed
	}
	switch parsed.Type {
	case applemusic.TypeSong, applemusic.TypeAlbum, applemusic.TypePlaylist, applemusic.TypeVideo, applemusic.TypeArtist:
		if account, err := s.accountStorefront(ctx); err == nil && account != "" {
			parsed.Storefront = account
		}
	}
	return parsed
}

// writeCatalogError answers a failed catalog read bounded by ctx: 504
// upstream_timeout when that bound ran out, 404 catalog_not_found when Apple
// has no such id, 429 upstream_rate_limited (with Retry-After when Apple sent
// one) when Apple throttled the request, else 502 upstream_error. The response
// carries only err.Error(); a raw upstream body an Apple error holds stays in
// the log line, which is skipped when the client has gone away (the console
// aborts a search the person typed past). A missing id is the caller's input,
// not an upstream fault, so it logs at Info.
func (s *Server) writeCatalogError(ctx context.Context, w http.ResponseWriter, r *http.Request, err error, timeout time.Duration, details any, logMsg string, logAttrs ...any) {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		writeErrorDetails(w, http.StatusGatewayTimeout, CodeUpstreamTimeout,
			fmt.Sprintf("the Apple Music catalog did not answer within %s", timeout), details)
		return
	}
	notFound := applemusic.IsNotFound(err)
	retryAfter, rateLimited := applemusic.IsRateLimited(err)
	if r.Context().Err() == nil {
		attrs := append(logAttrs, "error", err)
		if body := logging.UpstreamBody(err); body != "" && !notFound {
			attrs = append(attrs, "upstream_body", body)
		}
		logger := logging.FromContext(r.Context(), s.logger)
		if notFound {
			logger.Info(logMsg, attrs...)
		} else {
			logger.Warn(logMsg, attrs...)
		}
	}
	if notFound {
		writeErrorDetails(w, http.StatusNotFound, CodeCatalogNotFound, "read Apple Music catalog: "+err.Error(), details)
		return
	}
	if rateLimited {
		if retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(retryAfter.Seconds())))))
		}
		writeErrorDetails(w, http.StatusTooManyRequests, CodeUpstreamRateLimited, "read Apple Music catalog: "+err.Error(), details)
		return
	}
	writeErrorDetails(w, http.StatusBadGateway, CodeUpstreamError, "read Apple Music catalog: "+err.Error(), details)
}

func (s *Server) lookupISRCStorefront(ctx context.Context, cfg config.Config, explicit string) (reported, read string) {
	if explicit != "" {
		r := s.readStorefront(ctx, applemusic.ParsedURL{Type: applemusic.TypeSong, Storefront: explicit})
		return explicit, r.Storefront
	}
	sf := s.defaultStorefront(cfg)
	if s.accountStorefront != nil {
		if account, err := s.accountStorefront(ctx); err == nil && account != "" {
			sf = account
		}
	}
	return sf, sf
}

func songLookupResponse(song applemusic.Song) lookupResponse {
	var resp lookupResponse
	resp.Title, resp.ArtistName, resp.ArtistID, resp.ArtistURL, resp.AlbumName, resp.AlbumID = song.Name, song.ArtistName, song.ArtistID, song.ArtistURL, song.AlbumName, song.AlbumID
	resp.ArtistCredits = song.ArtistCredits
	if resp.ArtistID == "" {
		resp.ArtistID = applemusic.ArtistIDFromURL(song.ArtistURL)
	}
	resp.setArtwork(song.DisplayArtwork())
	resp.ReleaseDate, resp.Genre = song.ReleaseDate, applemusic.PrimaryGenre(song.GenreNames)
	resp.TrackCount, resp.DurationMS = 1, song.DurationInMillis
	resp.ContentRating, resp.AppleDigitalMaster, resp.AudioTraits = song.ContentRating, song.AppleDigitalMaster, song.AudioTraits
	return resp
}

// previewLink reads the catalog metadata of parsed, filling the display fields
// the way the job pipeline fills a job's (internal/media resolveCollection),
// but from the lightest read that has them.
func (s *Server) previewLink(ctx context.Context, parsed applemusic.ParsedURL) (lookupResponse, error) {
	var resp lookupResponse
	switch parsed.Type {
	case applemusic.TypeSong:
		var (
			song applemusic.Song
			err  error
		)
		if applemusic.IsLibrarySongID(parsed.ID) {
			reader, ok := s.catalog.(interface {
				LibrarySongMetadata(ctx context.Context, mediaUserToken, librarySongID string) (applemusic.Song, error)
			})
			if !ok || s.tokens == nil {
				return resp, notDownloadableError{"library song preview requires a signed-in account"}
			}
			pass := s.tokens.BeginPass(ctx, s.tokens.AccountFor(parsed.Storefront))
			if pass == nil {
				return resp, notDownloadableError{"library song preview requires a media-user-token"}
			}
			callCtx, release := pass.Bind(ctx)
			song, err = reader.LibrarySongMetadata(callCtx, pass.Initial(), parsed.ID)
			release()
		} else {
			song, err = s.catalog.SongMetadata(ctx, parsed.Storefront, parsed.ID)
		}
		if err != nil {
			return resp, err
		}
		s.rememberSongAlbumPreview(parsed.Storefront, song)
		resp = songLookupResponse(song)
	case applemusic.TypeAlbum:
		var (
			album applemusic.Collection
			err   error
		)
		if applemusic.IsLibraryAlbumID(parsed.ID) {
			reader, ok := s.catalog.(libraryAlbumReader)
			if !ok || s.tokens == nil {
				return resp, notDownloadableError{"library album preview requires a signed-in account"}
			}
			pass := s.tokens.BeginPass(ctx, s.tokens.AccountFor(parsed.Storefront))
			if pass == nil {
				return resp, notDownloadableError{"library album preview requires a media-user-token"}
			}
			callCtx, release := pass.Bind(ctx)
			album, err = reader.LibraryAlbum(callCtx, pass.Initial(), parsed.ID)
			release()
		} else {
			album, err = s.catalog.Album(ctx, parsed.Storefront, parsed.ID)
		}
		if err != nil {
			return resp, err
		}
		s.rememberAlbumPreview(parsed.Storefront, parsed.ID, album)
		resp.Title, resp.ArtistName, resp.ArtistID, resp.ArtistURL = album.Name, album.Artist, album.ArtistID, album.ArtistURL
		resp.ArtistCredits = album.ArtistCredits
		if resp.ArtistID == "" {
			resp.ArtistID = applemusic.ArtistIDFromURL(album.ArtistURL)
		}
		resp.setArtwork(album.ArtworkURL, album.ArtworkColors)
		resp.ReleaseDate, resp.Genre = album.ReleaseDate, applemusic.PrimaryGenre(album.GenreNames)
		resp.TrackCount = len(album.Tracks)
		resp.ContentRating, resp.AppleDigitalMaster, resp.AudioTraits = album.ContentRating, album.AppleDigitalMaster, album.AudioTraits
	case applemusic.TypePlaylist:
		var (
			playlist applemusic.Collection
			err      error
		)
		if applemusic.IsLibraryPlaylistID(parsed.ID) {
			reader, ok := s.catalog.(libraryPlaylistReader)
			if !ok || s.tokens == nil {
				return resp, notDownloadableError{"library playlist preview requires a signed-in account"}
			}
			account := ""
			if s.store != nil {
				if owner, found, oerr := s.store.AppleLibraryItemOwner(ctx, "playlists", parsed.ID); oerr == nil && found {
					account = owner
				}
			}
			if account == "" {
				account = s.tokens.AccountFor(parsed.Storefront)
			}
			pass := s.tokens.BeginPass(ctx, account)
			if pass == nil {
				return resp, notDownloadableError{"library playlist preview requires a media-user-token"}
			}
			callCtx, release := pass.Bind(ctx)
			playlist, err = reader.LibraryPlaylist(callCtx, pass.Initial(), parsed.ID)
			if err != nil && applemusic.IsUserTokenRejected(err) && pass.Reject() {
				if refreshed, rerr := pass.Refresh(callCtx, pass.Initial()); rerr == nil && refreshed != "" && refreshed != pass.Initial() {
					playlist, err = reader.LibraryPlaylist(callCtx, refreshed, parsed.ID)
				}
			}
			release()
		} else {
			playlist, err = s.catalog.Playlist(ctx, parsed.Storefront, parsed.ID, s.tokens.PlaylistCoverToken(ctx, parsed.Storefront, parsed.ID))
		}
		if err != nil {
			return resp, err
		}
		s.rememberPlaylistPreview(parsed.Storefront, parsed.ID, playlist)
		resp.Title, resp.CuratorName = playlist.Name, playlist.Artist
		resp.setArtwork(playlist.ArtworkURL, playlist.ArtworkColors)
		resp.TrackCount = len(playlist.Tracks)
	case applemusic.TypeStation:
		// Station metadata only: the track list comes from next-tracks, a
		// rolling feed that needs the media-user-token and that a preview
		// must not advance.
		station, err := s.catalog.Station(ctx, parsed.Storefront, parsed.ID)
		if err != nil {
			return resp, err
		}
		if !station.Downloadable() {
			return resp, notDownloadableError{fmt.Sprintf("station %q is a live radio stream; only track-based stations download", station.Name)}
		}
		s.rememberStationPreview(parsed.Storefront, station)
		resp.Title, resp.CuratorName = station.Name, applemusic.StationCuratorName
		resp.setArtwork(station.ArtworkURL, station.ArtworkColors)
		resp.NeedsMediaUserToken = true
	case applemusic.TypeArtist:
		// The artist alone: counting its tracks would read every album.
		artist, err := s.catalog.Artist(ctx, parsed.Storefront, parsed.ID)
		if err != nil {
			return resp, err
		}
		resp.Title, resp.ArtistName, resp.ArtistID, resp.ArtistURL = artist.Name, artist.Name, artist.ID, artist.URL
		resp.setArtwork(artist.ArtworkURL, artist.ArtworkColors)
		resp.Genre = applemusic.PrimaryGenre(artist.GenreNames)
	case applemusic.TypeVideo:
		mc, ok := s.catalog.(interface {
			MusicVideo(ctx context.Context, storefront, id string) (applemusic.Song, error)
		})
		if !ok {
			return resp, notDownloadableError{fmt.Sprintf("%s links have no preview", parsed.Type)}
		}
		mv, err := mc.MusicVideo(ctx, parsed.Storefront, parsed.ID)
		if err != nil {
			return resp, err
		}
		s.rememberMusicVideoPreview(parsed.Storefront, mv)
		resp = songLookupResponse(mv)
	default:
		return resp, notDownloadableError{fmt.Sprintf("%s links have no preview", parsed.Type)}
	}
	return resp, nil
}
