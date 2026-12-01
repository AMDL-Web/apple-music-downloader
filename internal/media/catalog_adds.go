package media

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/jobs"
)

var _ jobs.Catalog = (*Downloader)(nil)

// AccountStorefront implements jobs.Catalog: the storefront of the default
// account (design §3.2). It takes the account's region, then asks Apple with
// its media-user-token, then takes the wrapper's single region, then
// catalog.default_storefront.
func (d *Downloader) AccountStorefront(ctx context.Context) (string, error) {
	if region := d.tokens.DefaultRegion(); region != "" {
		return region, nil
	}
	cfg := d.baseConfig()
	cd := d.withConfig(cfg)
	cd.storefront = ""
	if token := cd.inProcessToken(); token != "" {
		storefront, err := cd.playback.AccountStorefront(ctx, token)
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
		return "", errors.New("no account storefront: no media-user-token, no single wrapper region and no catalog.default_storefront")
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
	song, err := d.catalog.SongMetadata(ctx, storefront, songID)
	if err != nil {
		return "", err
	}
	if song.AlbumID == "" {
		return "", placementError{fmt.Sprintf("song %s has no album to place it in", songID)}
	}
	return song.AlbumID, nil
}

// ArtistAlbumIDs implements jobs.Catalog with the artist's album list:
// include domain.ArtistIncludeAll keeps every album the artist read returns,
// domain.ArtistIncludeAlbums only the full-length ones, and
// domain.ArtistIncludeSingles only singles and EPs (singleOrEP).
func (d *Downloader) ArtistAlbumIDs(ctx context.Context, storefront, artistID, include string) ([]string, error) {
	artist, err := d.catalog.ArtistAlbums(ctx, storefront, artistID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(artist.Albums))
	for _, album := range artist.Albums {
		switch include {
		case domain.ArtistIncludeAlbums:
			if singleOrEP(album) {
				continue
			}
		case domain.ArtistIncludeSingles:
			if !singleOrEP(album) {
				continue
			}
		}
		ids = append(ids, album.ID)
	}
	return ids, nil
}

// singleOrEP reports whether album is a single or an EP: what
// domain.ArtistIncludeSingles adds and domain.ArtistIncludeAlbums leaves out.
// attributes.isSingle is set on singles, but Apple does not set it on EPs —
// an EP arrives as an ordinary album whose storefront title ends in " - EP"
// (a single's title ends in " - Single", which is the second witness for a
// single whose isSingle is missing). The title suffix is the only EP witness
// the catalog API gives, so a release Apple titles without it reads as a
// full-length album.
func singleOrEP(album applemusic.Collection) bool {
	if album.IsSingle {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(album.Name))
	return strings.HasSuffix(name, " - single") || strings.HasSuffix(name, " - ep")
}
