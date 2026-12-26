package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
)

// albumResponse is the AlbumResponse schema: the album's metadata under the
// names and meaning of the LookupResponse fields, how much of it is on disk,
// then its songs.
type albumResponse struct {
	Storefront         string   `json:"storefront"`
	ID                 string   `json:"id"`
	URL                string   `json:"url"`
	Title              string   `json:"title"`
	ArtistName         string   `json:"artist_name,omitempty"`
	ArtistID           string   `json:"artist_id,omitempty"`
	ArtistURL          string   `json:"artist_url,omitempty"`
	ArtworkURL         string   `json:"artwork_url,omitempty"`
	ArtworkBgColor     string   `json:"artwork_bg_color,omitempty"`
	ArtworkTextColor1  string   `json:"artwork_text_color1,omitempty"`
	ArtworkTextColor2  string   `json:"artwork_text_color2,omitempty"`
	ArtworkTextColor3  string   `json:"artwork_text_color3,omitempty"`
	ArtworkTextColor4  string   `json:"artwork_text_color4,omitempty"`
	ReleaseDate        string   `json:"release_date,omitempty"`
	Genre              string   `json:"genre,omitempty"`
	TrackCount         int      `json:"track_count"`
	DiscCount          int      `json:"disc_count,omitempty"`
	ContentRating      string   `json:"content_rating,omitempty"`
	AppleDigitalMaster bool     `json:"apple_digital_master,omitempty"`
	AudioTraits        []string `json:"audio_traits,omitempty"`
	// ArtistCredits keep each name paired with its own catalog id.
	ArtistCredits []applemusic.ArtistCredit `json:"artist_credits,omitempty"`
	// MotionArtwork* are the album's animated cover and its palette, with the
	// names and meaning of the Job fields of the same name, read alongside
	// the album (albumMotion): absent when it has none or the read did not
	// answer in time.
	MotionArtworkURL        string `json:"motion_artwork_url,omitempty"`
	MotionArtworkTallURL    string `json:"motion_artwork_tall_url,omitempty"`
	MotionArtworkBgColor    string `json:"motion_artwork_bg_color,omitempty"`
	MotionArtworkTextColor1 string `json:"motion_artwork_text_color1,omitempty"`
	MotionArtworkTextColor2 string `json:"motion_artwork_text_color2,omitempty"`
	MotionArtworkTextColor3 string `json:"motion_artwork_text_color3,omitempty"`
	MotionArtworkTextColor4 string `json:"motion_artwork_text_color4,omitempty"`
	// Resource is the album's record; absent when amdl has none.
	Resource *domain.ResourceMark `json:"resource,omitempty"`
	Tracks   []albumTrack         `json:"tracks"`
}

// albumTrack is the AlbumTrack schema: one song of the album. The metadata
// fields have the names and meaning of the SearchSong fields of the same name.
type albumTrack struct {
	ID                 string                    `json:"id"`
	Kind               string                    `json:"kind,omitempty"`
	URL                string                    `json:"url"`
	DiscNumber         int                       `json:"disc_number"`
	TrackNumber        int                       `json:"track_number"`
	Name               string                    `json:"name"`
	ArtistName         string                    `json:"artist_name,omitempty"`
	ArtistCredits      []applemusic.ArtistCredit `json:"artist_credits,omitempty"`
	AlbumName          string                    `json:"album_name,omitempty"`
	ArtworkURL         string                    `json:"artwork_url,omitempty"`
	ArtworkBgColor     string                    `json:"artwork_bg_color,omitempty"`
	DurationMS         int                       `json:"duration_ms,omitempty"`
	ContentRating      string                    `json:"content_rating,omitempty"`
	AppleDigitalMaster bool                      `json:"apple_digital_master,omitempty"`
	AudioTraits        []string                  `json:"audio_traits,omitempty"`
	HasLyrics          bool                      `json:"has_lyrics,omitempty"`
	// State is the main slot state the album's record keeps for the song;
	// absent when the record does not list it, or there is no record.
	State domain.AudioState `json:"state,omitempty"`
}

// getAlbum answers GET /albums/{album_id}: the album's metadata and its song
// list, the songs an album download takes, in disc and track order.
func (s *Server) getAlbum(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("album_id")
	if !catalogIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "album_id must be an Apple Music catalog id (digits)")
		return
	}
	storefront, err := s.browseStorefront(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
	defer cancel()
	motion := s.albumMotion(ctx, storefront, id)
	album, err := s.catalog.Album(ctx, storefront, id)
	if err != nil {
		s.writeCatalogError(ctx, w, r, err, lookupTimeout, nil, "album failed", "album_id", id, "storefront", storefront)
		return
	}
	resp := newAlbumResponse(storefront, id, album)
	fillWithheldAlbumTracks(&resp, album)
	if resp.Resource = s.resourceMark(ctx, applemusic.TypeAlbum, id); resp.Resource != nil {
		if states, err := s.store.AlbumTrackStates(ctx, id); err == nil {
			for i := range resp.Tracks {
				if st := states[resp.Tracks[i].ID]; st != "" {
					resp.Tracks[i].State = st
				}
			}
		}
	}
	if art := motion(); !art.IsZero() {
		resp.MotionArtworkURL, resp.MotionArtworkTallURL = art.Square, art.Tall
		resp.MotionArtworkBgColor, resp.MotionArtworkTextColor1 = art.SquareColors.BgColor, art.SquareColors.TextColor1
		resp.MotionArtworkTextColor2, resp.MotionArtworkTextColor3 = art.SquareColors.TextColor2, art.SquareColors.TextColor3
		resp.MotionArtworkTextColor4 = art.SquareColors.TextColor4
	}
	writeJSON(w, http.StatusOK, resp)
}

// albumMotionWait is how long GET /albums/{id} waits for the album's
// animated cover once the album itself is read: the cover is decoration,
// read alongside, and never holds the answer up for long.
const albumMotionWait = 1500 * time.Millisecond

// motionArtworkReader reads an album's animated cover, an optional read
// (applemusic.CatalogClient.MotionArtworkViaWebToken).
type motionArtworkReader interface {
	MotionArtworkViaWebToken(ctx context.Context, storefront, id string) (applemusic.MotionArtwork, error)
}

// albumMotion starts reading album id's animated cover beside the album's
// own read and returns the wait for it. The wait gives the zero
// MotionArtwork, no cover, when catalog.motion_artwork_enabled is off, the
// catalog has no such read, the read fails, or it has not answered
// albumMotionWait after the wait starts, once the album is read: it is
// optional, and its failure is "not available", never the album's.
func (s *Server) albumMotion(ctx context.Context, storefront, id string) func() applemusic.MotionArtwork {
	reader, ok := s.catalog.(motionArtworkReader)
	if !ok || !s.currentConfig().Catalog.MotionArtworkEnabled {
		return func() applemusic.MotionArtwork { return applemusic.MotionArtwork{} }
	}
	got := make(chan applemusic.MotionArtwork, 1)
	go func() {
		// An album without an animated cover answers an error too; either
		// way there is none to show.
		art, err := reader.MotionArtworkViaWebToken(ctx, storefront, id)
		if err != nil {
			art = applemusic.MotionArtwork{}
		}
		got <- art
	}()
	return func() applemusic.MotionArtwork {
		wait := time.NewTimer(albumMotionWait)
		defer wait.Stop()
		select {
		case art := <-got:
			return art
		case <-wait.C:
		case <-ctx.Done():
		}
		return applemusic.MotionArtwork{}
	}
}

// SongMotion is the embedded player's lazy lookup for a song opened
// outside its album. Only Apple's song-to-album relationship can identify
// the cover. A playlist's own editorial video belongs to the playlist.
func (s *Server) SongMotion(ctx context.Context, storefront, songID string) (string, error) {
	reader, ok := s.catalog.(motionArtworkReader)
	if !ok || !s.currentConfig().Catalog.MotionArtworkEnabled {
		return "", nil
	}
	song, err := s.catalog.SongMetadata(ctx, storefront, songID)
	if err != nil || song.AlbumID == "" {
		return "", err
	}
	art, err := reader.MotionArtworkViaWebToken(ctx, storefront, song.AlbumID)
	return art.Square, err
}

// newAlbumResponse builds the answer.
func newAlbumResponse(storefront, id string, album applemusic.Collection) albumResponse {
	resp := albumResponse{
		Storefront: storefront, ID: id, URL: hitURL(applemusic.TypeAlbum, storefront, id, album.URL),
		Title: album.Name, ArtistName: album.Artist, ArtistID: cmp.Or(album.ArtistID, applemusic.ArtistIDFromURL(album.ArtistURL)), ArtistURL: album.ArtistURL,
		ArtistCredits: album.ArtistCredits,
		ArtworkURL:    album.ArtworkURL, ArtworkBgColor: album.ArtworkColors.BgColor,
		ArtworkTextColor1: album.ArtworkColors.TextColor1, ArtworkTextColor2: album.ArtworkColors.TextColor2,
		ArtworkTextColor3: album.ArtworkColors.TextColor3, ArtworkTextColor4: album.ArtworkColors.TextColor4,
		ReleaseDate: album.ReleaseDate, Genre: applemusic.PrimaryGenre(album.GenreNames),
		TrackCount: len(album.Tracks), ContentRating: album.ContentRating,
		AppleDigitalMaster: album.AppleDigitalMaster, AudioTraits: album.AudioTraits,
		Tracks: make([]albumTrack, 0, len(album.Tracks)),
	}
	for _, song := range album.Tracks {
		disc := max(1, song.DiscNumber)
		resp.DiscCount = max(resp.DiscCount, disc)
		urlType := applemusic.TypeSong
		trackKind := ""
		if song.IsMusicVideo() {
			urlType = applemusic.TypeVideo
			trackKind = string(song.MediaKind())
		}
		track := albumTrack{
			ID: song.ID, Kind: trackKind, URL: hitURL(urlType, storefront, song.ID, song.URL),
			DiscNumber: disc, TrackNumber: song.TrackNumber, Name: song.Name, ArtistName: song.ArtistName,
			ArtistCredits: song.ArtistCredits,
			DurationMS:    song.DurationInMillis, ContentRating: song.ContentRating,
			AppleDigitalMaster: song.AppleDigitalMaster, AudioTraits: song.AudioTraits, HasLyrics: song.HasLyrics,
		}
		if song.Unavailable {
			track.URL = ""
			track.State = domain.AudioUnavailable
		}
		resp.Tracks = append(resp.Tracks, track)
	}
	slices.SortStableFunc(resp.Tracks, func(a, b albumTrack) int {
		return cmp.Or(cmp.Compare(a.DiscNumber, b.DiscNumber), cmp.Compare(a.TrackNumber, b.TrackNumber))
	})
	return resp
}

// maxWithheldPlaceholderSlots caps synthesized unavailable slots so a corrupt
// upstream trackCount cannot allocate unbounded memory.
const maxWithheldPlaceholderSlots = 500

// fillWithheldAlbumTracks preserves catalog release track positions when a
// storefront withholds region-restricted or delisted songs from the album's
// tracks relationship, avoiding silent track-number jumps and count mismatches
// without fabricating song titles. Only used for catalog albums (getAlbum),
// never personal library albums where a user may intentionally keep a subset.
func fillWithheldAlbumTracks(resp *albumResponse, album applemusic.Collection) {
	if resp == nil {
		return
	}
	discCount := resp.DiscCount
	for _, s := range album.Tracks {
		if s.DiscCount > discCount {
			discCount = s.DiscCount
		}
	}
	if discCount == 0 && album.TrackCount > 0 {
		discCount = 1
	}

	present := make(map[[2]int]bool, len(resp.Tracks))
	discMax := make(map[int]int, discCount)
	discHasNumbered := make(map[int]bool, discCount)
	for _, tr := range resp.Tracks {
		if tr.TrackNumber <= 0 {
			continue
		}
		disc := max(1, tr.DiscNumber)
		present[[2]int{disc, tr.TrackNumber}] = true
		discHasNumbered[disc] = true
		if tr.TrackNumber > discMax[disc] {
			discMax[disc] = tr.TrackNumber
		}
	}
	for _, s := range album.Tracks {
		disc := max(1, s.DiscNumber)
		if s.DiscTrackCount > discMax[disc] {
			discMax[disc] = s.DiscTrackCount
		}
		if discCount == 1 && s.TrackCount > discMax[disc] {
			discMax[disc] = s.TrackCount
		}
	}
	if discCount == 1 && album.TrackCount > discMax[1] {
		discMax[1] = album.TrackCount
	}

	added := 0
	for disc := 1; disc <= discCount; disc++ {
		limit := discMax[disc]
		if limit <= 0 {
			continue
		}
		// Only fill discs that either have numbered tracks or represent the sole
		// disc of an all-withheld release.
		if !discHasNumbered[disc] && !(discCount == 1 && len(resp.Tracks) == 0) {
			continue
		}
		for n := 1; n <= limit && added < maxWithheldPlaceholderSlots; n++ {
			if present[[2]int{disc, n}] {
				continue
			}
			resp.Tracks = append(resp.Tracks, albumTrack{
				ID:          fmt.Sprintf("withheld:%d:%d", disc, n),
				URL:         "",
				DiscNumber:  disc,
				TrackNumber: n,
				Name:        "",
				State:       domain.AudioUnavailable,
			})
			present[[2]int{disc, n}] = true
			added++
		}
	}

	// If a multi-disc release still has trailing withheld tracks beyond the
	// highest returned track on the final disc, append them onto the last disc
	// so the track list matches Apple's release trackCount.
	if discCount > 1 && album.TrackCount > len(resp.Tracks) {
		lastDisc := discCount
		n := discMax[lastDisc] + 1
		if n < 1 {
			n = 1
		}
		for len(resp.Tracks) < album.TrackCount && added < maxWithheldPlaceholderSlots {
			if !present[[2]int{lastDisc, n}] {
				resp.Tracks = append(resp.Tracks, albumTrack{
					ID:          fmt.Sprintf("withheld:%d:%d", lastDisc, n),
					URL:         "",
					DiscNumber:  lastDisc,
					TrackNumber: n,
					Name:        "",
					State:       domain.AudioUnavailable,
				})
				present[[2]int{lastDisc, n}] = true
				added++
			}
			n++
		}
	}

	if added > 0 {
		if discCount > resp.DiscCount {
			resp.DiscCount = discCount
		}
		slices.SortStableFunc(resp.Tracks, func(a, b albumTrack) int {
			return cmp.Or(cmp.Compare(a.DiscNumber, b.DiscNumber), cmp.Compare(a.TrackNumber, b.TrackNumber))
		})
	}
	resp.TrackCount = max(len(resp.Tracks), album.TrackCount)
}
