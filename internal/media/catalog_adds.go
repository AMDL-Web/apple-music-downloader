package media

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/jobs"
)

var (
	_ jobs.Catalog                  = (*Downloader)(nil)
	_ jobs.JobMetadataCatalog       = (*Downloader)(nil)
	_ jobs.JobMetadataBatchCatalog  = (*Downloader)(nil)
	_ jobs.CachedJobMetadataCatalog = (*Downloader)(nil)
)

type cachedPreviewCatalog interface {
	CachedAlbum(storefront, id string) (applemusic.Collection, bool)
	CachedMusicVideo(storefront, id string) (applemusic.Song, bool)
	CachedStation(storefront, id string) (applemusic.StationInfo, bool)
}

type cachedCollectionPreviewCatalog interface {
	CachedAlbumPreview(storefront, id string) (applemusic.Collection, bool)
	CachedPlaylistPreview(storefront, id string) (applemusic.Collection, bool)
}

type playlistSummaryCatalog interface {
	PlaylistSummary(ctx context.Context, storefront, id, mediaUserToken string) (applemusic.Collection, error)
}

// AccountStorefront implements jobs.Catalog: the storefront of the default
// account. It takes the account's region, then asks Apple with
// its media-user-token, then takes the wrapper's single region, then
// catalog.default_storefront.
func (d *Downloader) AccountStorefront(ctx context.Context) (string, error) {
	if region := d.tokens.DefaultRegion(); region != "" {
		return region, nil
	}
	cfg := d.baseConfig()
	cd := d.withConfig(cfg)
	cd.storefront = ""
	if pass := cd.playbackPass(ctx); pass != nil {
		bound, cancel := pass.Bind(ctx)
		storefront, err := cd.playback.AccountStorefront(bound, pass.Initial())
		cancel()
		if applemusic.IsUserTokenRejected(err) {
			pass.Reject()
		}
		if !pass.Current() {
			return "", context.Canceled
		}
		if err == nil && storefront != "" {
			return storefront, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	if !cfg.Simulate.Enabled && cd.wrapper != nil {
		if status, err := cd.wrapper.Status(ctx); err == nil && len(status.Regions) == 1 {
			return status.Regions[0], nil
		}
	}
	if cfg.Catalog.DefaultStorefront == "" {
		return "", errors.New("no account storefront: no media-user-token, no single signed-in region and no catalog.default_storefront")
	}
	return cfg.Catalog.DefaultStorefront, nil
}

// RunStorefront is the storefront a record pinned to pin is read in: the pin,
// else the default account's (AccountStorefront).
func (d *Downloader) RunStorefront(ctx context.Context, pin string) (string, error) {
	if pin != "" {
		return pin, nil
	}
	return d.AccountStorefront(ctx)
}

// otherStorefronts are the storefronts of the logged-in accounts other
// than storefront, in account order, each once.
func (d *Downloader) otherStorefronts(storefront string) []string {
	seen := map[string]bool{strings.ToLower(storefront): true}
	var out []string
	for _, a := range d.tokens.Accounts() {
		region := strings.ToLower(a.Region)
		if !a.Active || region == "" || seen[region] {
			continue
		}
		seen[region] = true
		out = append(out, region)
	}
	return out
}

// SongAlbumID implements jobs.Catalog with the song's required metadata read.
func (d *Downloader) SongAlbumID(ctx context.Context, storefront, songID string) (string, error) {
	var (
		song applemusic.Song
		err  error
	)
	if applemusic.IsLibrarySongID(songID) {
		song, err = d.readLibrarySong(ctx, storefront, songID)
	} else {
		song, err = d.catalog.SongMetadata(ctx, storefront, songID)
	}
	if err != nil {
		return "", err
	}
	if song.AlbumID == "" {
		return "", placementError{fmt.Sprintf("song %s has no album to place it in", songID)}
	}
	return song.AlbumID, nil
}

// SongAlbumIDs implements jobs.SongAlbumBatchCatalog using SongsBatch when the
// underlying catalog supports batch reads. Library song IDs (i.*) are omitted
// so the resolver resolves them individually via the user's library API.
func (d *Downloader) SongAlbumIDs(ctx context.Context, storefront string, songIDs []string) (map[string]string, error) {
	bc, ok := d.catalog.(songBatchCatalog)
	if !ok {
		return nil, nil
	}
	catalogIDs := make([]string, 0, len(songIDs))
	for _, id := range songIDs {
		if !applemusic.IsLibrarySongID(id) {
			catalogIDs = append(catalogIDs, id)
		}
	}
	if len(catalogIDs) == 0 {
		return nil, nil
	}
	songs, err := bc.SongsBatch(ctx, storefront, catalogIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(songs))
	for id, s := range songs {
		if s.AlbumID != "" {
			out[id] = s.AlbumID
		}
	}
	return out, nil
}

// ArtistAlbumIDs implements jobs.Catalog with the artist's native Apple Music
// shelves: include selects a single shelf (albums, singles, live, compilations,
// appears_on), "all"/empty selects the deduplicated union of the four primary
// shelves (excluding appears_on), and "raw" reads Apple's unfiltered
// /artists/{id}/albums relationship directly (alternate editions and guest
// credits included).
func (d *Downloader) ArtistAlbumIDs(ctx context.Context, storefront, artistID, include string) ([]string, error) {
	if include == domain.ArtistIncludeRaw {
		artist, err := d.catalog.ArtistAlbums(ctx, storefront, artistID)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(artist.Albums))
		for _, album := range artist.Albums {
			ids = append(ids, album.ID)
		}
		return ids, nil
	}
	disc, err := d.catalog.ArtistDiscography(ctx, storefront, artistID)
	if err != nil {
		return nil, err
	}
	if strings.Contains(include, ",") {
		seen := make(map[string]bool)
		var merged []applemusic.Collection
		for _, part := range strings.Split(include, ",") {
			for _, album := range disc.AlbumsFor(part) {
				if album.ID == "" || seen[album.ID] {
					continue
				}
				seen[album.ID] = true
				merged = append(merged, album)
			}
		}
		slices.SortStableFunc(merged, func(a, b applemusic.Collection) int {
			return strings.Compare(b.ReleaseDate, a.ReleaseDate)
		})
		ids := make([]string, 0, len(merged))
		for _, album := range merged {
			ids = append(ids, album.ID)
		}
		return ids, nil
	}
	albums := disc.AlbumsFor(include)
	ids := make([]string, 0, len(albums))
	for _, album := range albums {
		ids = append(ids, album.ID)
	}
	return ids, nil
}

// ArtistMusicVideoIDs implements jobs.ArtistMusicVideosCatalog with the artist's
// catalog music videos.
func (d *Downloader) ArtistMusicVideoIDs(ctx context.Context, storefront, artistID string) ([]string, error) {
	disc, err := d.catalog.ArtistDiscography(ctx, storefront, artistID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(disc.MusicVideos))
	for _, mv := range disc.MusicVideos {
		if mv.ID != "" {
			ids = append(ids, mv.ID)
		}
	}
	return ids, nil
}

// AlbumMetadataBatch implements jobs.JobMetadataBatchCatalog using AlbumsBatch
// when the underlying catalog supports batch reads. Returned albums also warm
// the catalog cache so workers claiming these runs reuse the read.
func (d *Downloader) AlbumMetadataBatch(ctx context.Context, storefront string, albumIDs []string) (map[string]jobs.JobMetadata, error) {
	bc, ok := d.catalog.(albumBatchCatalog)
	if !ok {
		return nil, nil
	}
	catalogIDs := make([]string, 0, len(albumIDs))
	for _, id := range albumIDs {
		if !applemusic.IsLibraryAlbumID(id) {
			catalogIDs = append(catalogIDs, id)
		}
	}
	if len(catalogIDs) == 0 {
		return nil, nil
	}
	albums, err := bc.AlbumsBatch(ctx, storefront, catalogIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]jobs.JobMetadata, len(albums))
	for id, col := range albums {
		out[id] = albumPreviewMetadata(col, storefront)
	}
	return out, nil
}

// CachedJobMetadata implements jobs.CachedJobMetadataCatalog: it returns
// already-warm display metadata from the process-wide catalog cache without
// performing any network I/O.
func (d *Downloader) CachedJobMetadata(target jobs.JobMetadataTarget) (jobs.JobMetadata, bool) {
	if target.ID == "" || d.catalog == nil {
		return jobs.JobMetadata{}, false
	}
	cc, ok := d.catalog.(cachedPreviewCatalog)
	if !ok {
		return jobs.JobMetadata{}, false
	}
	sf := strings.ToLower(strings.TrimSpace(target.Storefront))
	if sf == "" {
		sf = strings.ToLower(strings.TrimSpace(d.tokens.DefaultRegion()))
	}
	if sf == "" {
		sf = strings.ToLower(strings.TrimSpace(d.baseConfig().Catalog.DefaultStorefront))
	}
	candidates := make([]string, 0, 4)
	if sf != "" {
		candidates = append(candidates, sf)
		candidates = append(candidates, d.otherStorefronts(sf)...)
	}
	switch target.Kind {
	case string(domain.ResourceAlbum):
		if cp, ok := d.catalog.(cachedCollectionPreviewCatalog); ok {
			for _, region := range candidates {
				if album, hit := cp.CachedAlbumPreview(region, target.ID); hit {
					return albumPreviewMetadata(album, region), true
				}
			}
			if album, hit := cp.CachedAlbumPreview("", target.ID); hit {
				return albumPreviewMetadata(album, sf), true
			}
			return jobs.JobMetadata{}, false
		}
		if applemusic.IsLibraryAlbumID(target.ID) {
			return jobs.JobMetadata{}, false
		}
		for _, region := range candidates {
			if album, hit := cc.CachedAlbum(region, target.ID); hit {
				return albumPreviewMetadata(album, region), true
			}
		}
	case string(domain.ResourcePlaylist):
		if cp, ok := d.catalog.(cachedCollectionPreviewCatalog); ok {
			for _, region := range candidates {
				if pl, hit := cp.CachedPlaylistPreview(region, target.ID); hit {
					return playlistPreviewMetadata(pl, region), true
				}
			}
			if pl, hit := cp.CachedPlaylistPreview("", target.ID); hit {
				return playlistPreviewMetadata(pl, sf), true
			}
		}
	case string(domain.ResourceMusicVideo):
		for _, region := range candidates {
			if mv, hit := cc.CachedMusicVideo(region, target.ID); hit {
				artworkURL, colors := mv.DisplayArtwork()
				return jobs.JobMetadata{
					Storefront:    region,
					Title:         mv.Name,
					ArtworkURL:    artworkURL,
					ArtistName:    mv.ArtistName,
					ArtistID:      mv.ArtistID,
					ArtistURL:     mv.ArtistURL,
					AlbumName:     mv.AlbumName,
					ReleaseDate:   mv.ReleaseDate,
					Genre:         applemusic.PrimaryGenre(mv.GenreNames),
					DurationMS:    mv.DurationInMillis,
					ContentRating: mv.ContentRating,
					ArtworkColors: artworkColors(colors),
				}, true
			}
		}
	case string(applemusic.TypeStation):
		for _, region := range candidates {
			if info, hit := cc.CachedStation(region, target.ID); hit {
				return jobs.JobMetadata{
					Storefront:    region,
					Title:         info.Name,
					ArtworkURL:    info.ArtworkURL,
					CuratorName:   applemusic.StationCuratorName,
					ArtworkColors: artworkColors(info.ArtworkColors),
				}, true
			}
		}
	}
	return jobs.JobMetadata{}, false
}

// JobMetadata implements jobs.JobMetadataCatalog: it fetches basic display
// metadata (title, artist/curator, artwork, palette) for a queued album,
// playlist or station without downloading audio or mutating record pins/state.
func (d *Downloader) JobMetadata(ctx context.Context, target jobs.JobMetadataTarget) (jobs.JobMetadata, error) {
	if target.ID == "" {
		return jobs.JobMetadata{}, nil
	}
	sf := strings.ToLower(strings.TrimSpace(target.Storefront))
	if sf == "" {
		var err error
		sf, err = d.AccountStorefront(ctx)
		if err != nil {
			return jobs.JobMetadata{}, err
		}
	}
	switch target.Kind {
	case string(domain.ResourceAlbum):
		readAlbum := func(storefront string) (applemusic.Collection, error) {
			if applemusic.IsLibraryAlbumID(target.ID) {
				return d.readLibraryAlbum(ctx, storefront, target.ID)
			}
			return d.catalog.Album(ctx, storefront, target.ID)
		}
		album, err := readAlbum(sf)
		if err != nil && ctx.Err() == nil && isCatalogNotFound(err) {
			for _, other := range d.otherStorefronts(sf) {
				found, otherErr := readAlbum(other)
				if otherErr != nil {
					continue
				}
				sf, album, err = other, found, nil
				break
			}
		}
		if err != nil {
			return jobs.JobMetadata{}, err
		}
		return albumPreviewMetadata(album, sf), nil
	case string(domain.ResourcePlaylist):
		readPlaylist := func(storefront string) (applemusic.Collection, error) {
			if applemusic.IsLibraryPlaylistID(target.ID) {
				return d.readLibraryPlaylist(ctx, storefront, target.ID)
			}
			token := d.tokens.PlaylistCoverToken(ctx, storefront, target.ID)
			if sc, ok := d.catalog.(playlistSummaryCatalog); ok {
				return sc.PlaylistSummary(ctx, storefront, target.ID, token)
			}
			return d.catalog.Playlist(ctx, storefront, target.ID, token)
		}
		playlist, err := readPlaylist(sf)
		if err != nil && ctx.Err() == nil && isCatalogNotFound(err) && !applemusic.IsLibraryPlaylistID(target.ID) {
			for _, other := range d.otherStorefronts(sf) {
				found, otherErr := readPlaylist(other)
				if otherErr != nil {
					continue
				}
				sf, playlist, err = other, found, nil
				break
			}
		}
		if err != nil {
			return jobs.JobMetadata{}, err
		}
		return playlistPreviewMetadata(playlist, sf), nil
	case string(domain.ResourceMusicVideo):
		mc, ok := d.catalog.(musicVideoCatalog)
		if !ok {
			return jobs.JobMetadata{}, nil
		}
		mv, err := mc.MusicVideo(ctx, sf, target.ID)
		if err != nil && ctx.Err() == nil && isCatalogNotFound(err) {
			for _, other := range d.otherStorefronts(sf) {
				found, otherErr := mc.MusicVideo(ctx, other, target.ID)
				if otherErr != nil {
					continue
				}
				sf, mv, err = other, found, nil
				break
			}
		}
		if err != nil {
			return jobs.JobMetadata{}, err
		}
		artworkURL, colors := mv.DisplayArtwork()
		return jobs.JobMetadata{
			Storefront:    sf,
			Title:         mv.Name,
			ArtworkURL:    artworkURL,
			ArtistName:    mv.ArtistName,
			ArtistID:      mv.ArtistID,
			ArtistURL:     mv.ArtistURL,
			AlbumName:     mv.AlbumName,
			ReleaseDate:   mv.ReleaseDate,
			Genre:         applemusic.PrimaryGenre(mv.GenreNames),
			DurationMS:    mv.DurationInMillis,
			ContentRating: mv.ContentRating,
			ArtworkColors: artworkColors(colors),
		}, nil
	case string(applemusic.TypeStation):
		sc, ok := d.catalog.(stationInfoCatalog)
		if !ok {
			return jobs.JobMetadata{}, nil
		}
		info, err := sc.Station(ctx, sf, target.ID)
		if err != nil {
			return jobs.JobMetadata{}, err
		}
		return jobs.JobMetadata{
			Storefront:    sf,
			Title:         info.Name,
			ArtworkURL:    info.ArtworkURL,
			CuratorName:   applemusic.StationCuratorName,
			ArtworkColors: artworkColors(info.ArtworkColors),
		}, nil
	default:
		return jobs.JobMetadata{}, nil
	}
}

func albumPreviewMetadata(album applemusic.Collection, storefront string) jobs.JobMetadata {
	return jobs.JobMetadata{
		Storefront:        storefront,
		Title:             album.Name,
		ArtworkURL:        album.ArtworkURL,
		ArtistName:        album.Artist,
		ArtistID:          album.ArtistID,
		ArtistURL:         album.ArtistURL,
		ReleaseDate:       album.ReleaseDate,
		Genre:             applemusic.PrimaryGenre(album.GenreNames),
		ContentRating:     album.ContentRating,
		ReleaseTrackCount: album.TrackCount,
		ArtworkColors:     artworkColors(album.ArtworkColors),
	}
}

func playlistPreviewMetadata(playlist applemusic.Collection, storefront string) jobs.JobMetadata {
	return jobs.JobMetadata{
		Storefront:    storefront,
		Title:         playlist.Name,
		ArtworkURL:    playlist.ArtworkURL,
		CuratorName:   playlist.Artist,
		ArtworkColors: artworkColors(playlist.ArtworkColors),
	}
}
