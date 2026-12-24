package media

import (
	"context"
	"fmt"

	"amdl/internal/applemusic"
)

type resolvedCollection struct {
	Tracks []applemusic.Song
	// Placements parallels Tracks for a song, album or artist: each track's
	// album and position, from which its library path follows. Nil for
	// playlists and stations, and for a song resolved without place.
	Placements []libraryPlacement
	ID         string
	Name       string
	ArtworkURL string
	// Display metadata backfilled onto the job next to Name/ArtworkURL.
	// Populated per type in resolveCollection; empty when the catalog has no
	// suitable value (never an error).
	ArtistName string
	// ArtistURL is the artist's own music.apple.com page. Only the types whose
	// ArtistName is a real artist carry one — album, song and artist; playlists
	// and stations leave it empty along with ArtistName.
	ArtistURL   string
	CuratorName string
	ReleaseDate string
	Genre       string
	// ArtworkColors is the palette Apple attaches to the artwork behind
	// ArtworkURL; zero-valued when the catalog omits it.
	ArtworkColors applemusic.ArtworkColors
}

// resolveCollection reads the link's resource and the tracks it downloads.
// With place, a song is placed in the library: its album is read to find its
// position there, and a failed read, a song without an album or one missing
// from its album's track list fails the resolve. Without place (a quality
// query) that album read only enriches the song and degrades to nothing.
func (d *Downloader) resolveCollection(ctx context.Context, parsed applemusic.ParsedURL, place bool) (resolvedCollection, error) {
	switch parsed.Type {
	case applemusic.TypeSong:
		song, placements, err := d.resolveSong(ctx, parsed.Storefront, parsed.ID, place)
		if err != nil {
			return resolvedCollection{}, err
		}
		artworkURL, colors := song.DisplayArtwork()
		return resolvedCollection{
			Tracks: []applemusic.Song{song}, Placements: placements, Name: song.Name, ArtworkURL: artworkURL,
			ArtistName: song.ArtistName, ArtistURL: song.ArtistURL, ReleaseDate: song.ReleaseDate, Genre: applemusic.PrimaryGenre(song.GenreNames),
			ArtworkColors: colors,
		}, nil
	case applemusic.TypeAlbum:
		var (
			album applemusic.Collection
			err   error
		)
		if applemusic.IsLibraryAlbumID(parsed.ID) {
			album, err = d.readLibraryAlbum(ctx, parsed.Storefront, parsed.ID)
		} else {
			album, err = d.catalog.Album(ctx, parsed.Storefront, parsed.ID)
		}
		if err != nil {
			return resolvedCollection{}, err
		}
		return albumCollection(album), nil
	case applemusic.TypePlaylist:
		if applemusic.IsLibraryPlaylistID(parsed.ID) {
			playlist, err := d.readLibraryPlaylist(ctx, parsed.Storefront, parsed.ID)
			if err != nil {
				return resolvedCollection{}, err
			}
			return playlistCollection(playlist), nil
		}
		token := d.tokens.PlaylistCoverToken(ctx, parsed.Storefront, parsed.ID)
		if place {
			token = d.tokens.PlaylistCoverTokenWait(ctx, parsed.Storefront, parsed.ID)
		}
		playlist, err := d.catalog.Playlist(ctx, parsed.Storefront, parsed.ID, token)
		if err != nil {
			return resolvedCollection{}, err
		}
		return playlistCollection(playlist), nil
	case applemusic.TypeStation:
		var token string
		if pass := d.tokens.BeginPass(ctx, d.tokens.AccountFor(parsed.Storefront)); pass != nil {
			var release context.CancelFunc
			ctx, release = pass.Bind(ctx)
			defer release()
			token = pass.Initial()
		}
		station, err := d.catalog.StationTracks(ctx, parsed.Storefront, parsed.ID, token)
		if ctx.Err() != nil {
			return resolvedCollection{}, ctx.Err()
		}
		if err != nil {
			return resolvedCollection{}, err
		}
		return resolvedCollection{
			Tracks: station.Tracks, ID: station.ID, Name: station.Name, ArtworkURL: station.ArtworkURL,
			// Artist holds applemusic.StationCuratorName.
			CuratorName:   station.Artist,
			ArtworkColors: station.ArtworkColors,
		}, nil
	case applemusic.TypeVideo:
		song, err := d.resolveMusicVideo(ctx, parsed.Storefront, parsed.ID)
		if err != nil {
			return resolvedCollection{}, err
		}
		return musicVideoCollection(song), nil
	case applemusic.TypeArtist:
		artist, err := d.catalog.ArtistAlbums(ctx, parsed.Storefront, parsed.ID)
		if err != nil {
			return resolvedCollection{}, err
		}
		tracks, placements, err := d.artistTracks(ctx, parsed.Storefront, artist.Albums)
		if err != nil {
			return resolvedCollection{}, err
		}
		return resolvedCollection{
			Tracks: tracks, Placements: placements, ID: artist.ID, Name: artist.Name, ArtworkURL: artist.ArtworkURL,
			// For artist jobs the artist's own name doubles as the display
			// artist.
			ArtistName:    artist.Name,
			ArtistURL:     artist.URL,
			ArtworkColors: artist.ArtworkColors,
		}, nil
	default:
		return resolvedCollection{}, fmt.Errorf("unsupported input type %s", parsed.Type)
	}
}

// albumCollection is an album read as the tracks it downloads, each placed in
// the album.
func albumCollection(album applemusic.Collection) resolvedCollection {
	return resolvedCollection{
		Tracks: album.Tracks, Placements: albumPlacements(album), ID: album.ID, Name: album.Name, ArtworkURL: album.ArtworkURL,
		ArtistName: album.Artist, ArtistURL: album.ArtistURL, ReleaseDate: album.ReleaseDate, Genre: applemusic.PrimaryGenre(album.GenreNames),
		ArtworkColors: album.ArtworkColors,
	}
}

// playlistCollection is a playlist read as the tracks it downloads.
func playlistCollection(playlist applemusic.Collection) resolvedCollection {
	return resolvedCollection{
		Tracks: playlist.Tracks, ID: playlist.ID, Name: playlist.Name, ArtworkURL: playlist.ArtworkURL,
		// Playlist collections carry curatorName (falling back to
		// artistName) in Artist.
		CuratorName:   playlist.Artist,
		ArtworkColors: playlist.ArtworkColors,
	}
}

// musicVideoCollection is a standalone music-video read as a single-item collection.
func musicVideoCollection(song applemusic.Song) resolvedCollection {
	song.Kind = applemusic.TypeVideo
	artworkURL, colors := song.DisplayArtwork()
	return resolvedCollection{
		Tracks:        []applemusic.Song{song},
		ID:            song.ID,
		Name:          song.Name,
		ArtworkURL:    artworkURL,
		ArtistName:    song.ArtistName,
		ArtistURL:     song.ArtistURL,
		ReleaseDate:   song.ReleaseDate,
		Genre:         applemusic.PrimaryGenre(song.GenreNames),
		ArtworkColors: colors,
	}
}

// resolveSong reads a single song. The song URL carries no album id, so
// SongMetadata runs first to discover AlbumID and fetch extendedAssetUrls;
// with place, the album read adds the album-wide values and the song's
// position for its library path. Without place (quality queries), SongMetadata
// already carries everything needed so the extra album round-trip is skipped.
func (d *Downloader) resolveSong(ctx context.Context, storefront, id string, place bool) (applemusic.Song, []libraryPlacement, error) {
	var (
		song applemusic.Song
		err  error
	)
	if applemusic.IsLibrarySongID(id) {
		song, err = d.readLibrarySong(ctx, storefront, id)
	} else {
		song, err = d.catalog.SongMetadata(ctx, storefront, id)
	}
	if err != nil {
		return applemusic.Song{}, nil, err
	}
	if !place {
		return song, nil, nil
	}
	if song.AlbumID == "" {
		return applemusic.Song{}, nil, placementError{fmt.Sprintf("song %s has no album to place it in", song.ID)}
	}
	var album applemusic.Collection
	if applemusic.IsLibraryAlbumID(song.AlbumID) {
		album, err = d.readLibraryAlbum(ctx, storefront, song.AlbumID)
	} else {
		album, err = d.catalog.Album(ctx, storefront, song.AlbumID)
	}
	if err != nil {
		return applemusic.Song{}, nil, fmt.Errorf("read album %s to place song %s: %w", song.AlbumID, song.ID, err)
	}
	if len(album.Tracks) > 0 {
		song = applemusic.EnrichWithAlbum(song, album)
	}
	placement, ok := placeInAlbum(album, song.ID)
	if !ok {
		return applemusic.Song{}, nil, placementError{fmt.Sprintf("song %s is not in its album's track list (album %s)", song.ID, song.AlbumID)}
	}
	return song, []libraryPlacement{placement}, nil
}

// artistTracks reads every album of an artist, batching album fetches when the
// catalog supports AlbumsBatch while preserving exact album order. Each track
// is placed in its own album, so an album credited to another artist (a
// compilation, a collaboration) lands under that album's artist.
func (d *Downloader) artistTracks(ctx context.Context, storefront string, albums []applemusic.Collection) ([]applemusic.Song, []libraryPlacement, error) {
	var batched map[string]applemusic.Collection
	if len(albums) > 1 {
		if bc, ok := d.catalog.(albumBatchCatalog); ok {
			ids := make([]string, 0, len(albums))
			for _, summary := range albums {
				if summary.ID != "" {
					ids = append(ids, summary.ID)
				}
			}
			if got, err := bc.AlbumsBatch(ctx, storefront, ids); err == nil {
				batched = got
			}
		}
	}
	tracks := make([]applemusic.Song, 0)
	placements := make([]libraryPlacement, 0)
	for _, summary := range albums {
		album, ok := batched[summary.ID]
		if !ok {
			var err error
			album, err = d.catalog.Album(ctx, storefront, summary.ID)
			if err != nil {
				return nil, nil, err
			}
		}
		// Keep the complete track list of every album. A catalog song may be
		// related to more than one album with the same Adam ID; artist downloads
		// still need one output in each album directory.
		tracks = append(tracks, album.Tracks...)
		placements = append(placements, albumPlacements(album)...)
	}
	return tracks, placements, nil
}
