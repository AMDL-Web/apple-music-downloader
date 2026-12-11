// Package applemusic parses Apple Music links (ParseWithAlbumTrackMode) and
// reads catalog, artwork and library metadata through CatalogClient, built
// once by NewCatalogClient: Song, Album, Playlist, StationTracks, ArtistAlbums,
// ArtistDiscography, FetchCover, LibrarySongsNewestFirst,
// LibraryAlbumCatalogURL, LibraryItems, Search, and ArtistAlbumsPage.
//
// Core AMP API protocol transport, token scraping/refresh, storefront/language
// caching, JSON:API decoding, library reads, and hedged artwork CDN fetches are
// delegated to github.com/SyngUp/amcore-hiro-go/{ampapi,ampapi/library,cdnhttp}.
// CatalogClient layers amdl's process-wide bounded metadata cache (cgroup-aware
// byte budget via ampapi.Cache), empty-language omission semantics, and concise
// UI-compatible error messages (keeping raw upstream excerpts on UpstreamBody).
package applemusic
