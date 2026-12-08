package applemusic

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// isrcPattern matches the canonical 12-character ISO 3901 ISRC without hyphens:
// 2-letter country code, 3-character alphanumeric registrant, 2-digit year,
// 5-digit designation.
var isrcPattern = regexp.MustCompile(`^[A-Z]{2}[A-Z0-9]{3}[0-9]{7}$`)

// ParsedISRC is one normalized isrc: input: "isrc:USUG11901472" (default/account
// storefront) or "isrc:jp:JPP302300157" (explicit two-letter storefront).
type ParsedISRC struct {
	Raw        string
	Storefront string
	ISRC       string
}

// Canonical returns the normalized isrc: string (uppercase 12-character ISRC,
// lowercase storefront when present, no hyphens).
func (p ParsedISRC) Canonical() string {
	if p.Storefront != "" {
		return "isrc:" + p.Storefront + ":" + p.ISRC
	}
	return "isrc:" + p.ISRC
}

// ParseISRC checks whether raw uses the isrc: prefix (case-insensitive) and
// validates its ISO 3901 code (with optional hyphens and optional two-letter
// storefront prefix as isrc:<sf>:<code>).
//
// ok is false when raw does not start with "isrc:", leaving the caller to parse
// raw as a URL or search query. When ok is true and err is non-nil, the caller
// should surface err rather than falling through.
func ParseISRC(raw string) (ParsedISRC, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < len("isrc:") || !strings.EqualFold(trimmed[:len("isrc:")], "isrc:") {
		return ParsedISRC{}, false, nil
	}
	body := strings.TrimSpace(trimmed[len("isrc:"):])
	if body == "" {
		return ParsedISRC{}, true, fmt.Errorf("invalid ISRC %q (expected 12-character ISO 3901 code such as isrc:USUG11901472)", trimmed)
	}
	var storefront, code string
	switch parts := strings.Split(body, ":"); len(parts) {
	case 1:
		code = parts[0]
	case 2:
		storefront = strings.ToLower(strings.TrimSpace(parts[0]))
		if !storefrontPattern.MatchString(storefront) {
			return ParsedISRC{}, true, fmt.Errorf("invalid storefront %q in %q (expected two-letter storefront such as isrc:jp:JPP302300157)", parts[0], trimmed)
		}
		code = parts[1]
	default:
		return ParsedISRC{}, true, fmt.Errorf("invalid ISRC %q (expected isrc:<code> or isrc:<storefront>:<code>)", trimmed)
	}
	normalized := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
	if !isrcPattern.MatchString(normalized) {
		return ParsedISRC{}, true, fmt.Errorf("invalid ISRC %q (expected 12-character ISO 3901 code such as isrc:USUG11901472)", trimmed)
	}
	return ParsedISRC{Raw: trimmed, Storefront: storefront, ISRC: normalized}, true, nil
}

type isrcNotFoundError struct {
	storefront string
	isrc       string
}

func (e isrcNotFoundError) Error() string {
	return fmt.Sprintf("Apple Music has no song with ISRC %s in storefront %s", e.isrc, e.storefront)
}

// NotFound lets applemusic.IsNotFound classify an unmatched ISRC as 404
// catalog_not_found, even though Apple's filter[isrc] endpoint answers HTTP 200
// with an empty data array.
func (e isrcNotFoundError) NotFound() bool { return true }

// ErrISRCNotFound builds a catalog-not-found error for an ISRC that returned no
// songs in storefront.
func ErrISRCNotFound(storefront, isrc string) error {
	return isrcNotFoundError{storefront: storefront, isrc: isrc}
}

// SongsByISRC reads every catalog song matching isrc in storefront through
// Apple's native GET /v1/catalog/{storefront}/songs?filter[isrc]={isrc}
// endpoint (Apple's /search endpoint returns zero hits for raw ISRC strings,
// and /songs rejects extend=inLibrary without a fields query parameter, so
// library marks come from the local Apple Library cache as in ArtistAlbums).
//
// Live amp-api verification showed that a single ISRC frequently matches
// multiple catalog releases (original album, single, deluxe edition, and
// Various Artists compilations) and Apple sometimes lists compilations first
// (for example USUM71703861). SongsByISRC partitions results stably using only
// Apple's native relationships.albums.data[0].attributes.isCompilation flag so
// non-compilation releases rank ahead of compilations while preserving Apple's
// own order within each tier (no title-suffix heuristics).
//
// Apple returns HTTP 200 with an empty data array when no song matches;
// SongsByISRC returns an empty slice with nil error so search callers can
// render zero hits while single-target callers (lookup, download, quality)
// treat an empty slice as ErrISRCNotFound.
func (c *CatalogClient) SongsByISRC(ctx context.Context, storefront, isrc string) ([]Song, error) {
	code := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(isrc), "-", ""))
	key := catalogCacheKey{
		kind:       "isrc",
		storefront: storefront,
		language:   c.cfg.Language,
		id:         code,
	}
	val, err := c.cache.do(ctx, key, searchCacheTTL, songSliceCacheBytes, func(fetchCtx context.Context) (any, error) {
		return c.fetchSongsByISRC(fetchCtx, storefront, code)
	})
	if err != nil {
		return nil, err
	}
	return cloneSongSlice(val.([]Song)), nil
}

func (c *CatalogClient) fetchSongsByISRC(ctx context.Context, storefront, isrc string) ([]Song, error) {
	params := url.Values{
		"filter[isrc]": []string{isrc},
		"include":      []string{"albums,artists"},
		"extend":       []string{"extendedAssetUrls"},
		"l":            []string{c.cfg.Language},
	}
	endpoint := fmt.Sprintf("%s/v1/catalog/%s/songs", ampAPIBase, storefront)
	var resp catalogSongResponse
	if err := c.get(ctx, endpoint, params, &resp); err != nil {
		return nil, err
	}

	var primary, compilations []Song
	seen := make(map[string]struct{}, len(resp.Data))
	for _, raw := range resp.Data {
		if raw.ID == "" || (raw.Type != "" && raw.Type != "songs") {
			continue
		}
		if _, dup := seen[raw.ID]; dup {
			continue
		}
		seen[raw.ID] = struct{}{}
		song := mapSong(raw)
		song.ExtendedAssetURLsResolved = true
		songKey := catalogCacheKey{kind: "song", storefront: storefront, language: c.cfg.Language, id: song.ID}
		c.cache.put(songKey, song, songCacheBytes(song), songCacheTTL)
		isCompilation := len(raw.Relationships.Albums.Data) > 0 && raw.Relationships.Albums.Data[0].Attributes.IsCompilation
		if isCompilation {
			compilations = append(compilations, song)
		} else {
			primary = append(primary, song)
		}
	}
	songs := make([]Song, 0, len(primary)+len(compilations))
	songs = append(songs, primary...)
	songs = append(songs, compilations...)
	return songs, nil
}
