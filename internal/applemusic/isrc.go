package applemusic

import (
	"context"
	"fmt"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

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
	if sf, code, ok := ampapi.ParseISRC(trimmed); ok {
		return ParsedISRC{Raw: trimmed, Storefront: sf, ISRC: code}, true, nil
	}
	body := strings.TrimSpace(trimmed[len("isrc:"):])
	if parts := strings.Split(body, ":"); len(parts) == 2 {
		sf := strings.ToLower(strings.TrimSpace(parts[0]))
		if !ValidStorefront(sf) {
			return ParsedISRC{}, true, fmt.Errorf("invalid storefront %q in %q (expected two-letter storefront such as isrc:jp:JPP302300157)", parts[0], trimmed)
		}
	} else if len(parts) > 2 {
		return ParsedISRC{}, true, fmt.Errorf("invalid ISRC %q (expected isrc:<code> or isrc:<storefront>:<code>)", trimmed)
	}
	return ParsedISRC{}, true, fmt.Errorf("invalid ISRC %q (expected 12-character ISO 3901 code such as isrc:USUG11901472)", trimmed)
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
// ampapi.Client.SongsByISRC, caching both the ISRC result slice and each
// returned song in the process-wide catalog metadata cache.
func (c *CatalogClient) SongsByISRC(ctx context.Context, storefront, isrc string) ([]Song, error) {
	code := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(isrc), "-", ""))
	key := catalogCacheKey{
		kind:       "isrc",
		storefront: storefront,
		language:   c.cfg.Language,
		id:         code,
	}
	load := func() (any, error) {
		return c.cache.Do(ctx, key, searchCacheTTL, songSliceCacheBytes, func(fetchCtx context.Context) (any, error) {
			songs, err := c.api.SongsByISRC(fetchCtx, storefront, code)
			if err != nil {
				return nil, cleanAMPAPIError(err)
			}
			for _, song := range songs {
				if song.ID == "" {
					continue
				}
				c.notePlayback(storefront, song)
				songKey := catalogCacheKey{kind: "song", storefront: storefront, language: c.cfg.Language, id: song.ID}
				c.cache.Put(songKey, song, songCacheBytes(song), songCacheTTL)
			}
			return songs, nil
		})
	}
	val, err := load()
	if _, fromBatch := unwrapBatchError(err); fromBatch && ctx.Err() == nil {
		val, err = load()
	}
	if err != nil {
		err, _ = unwrapBatchError(err)
		return nil, err
	}
	return cloneSongSlice(val.([]Song)), nil
}

// SongsByISRCBatch reads catalog songs for multiple ISRCs in storefront using
// ampapi.Client.SongsByISRCBatch (chunked at 25 ISRCs per request with bounded
// concurrency), sharing the process-wide catalog cache with SongsByISRC —
// including negative misses — and warming the song cache for every returned track.
func (c *CatalogClient) SongsByISRCBatch(ctx context.Context, storefront string, isrcs []string) (map[string][]Song, error) {
	keys := make([]catalogCacheKey, 0, len(isrcs))
	for _, raw := range isrcs {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		code, ok := ampapi.NormalizeISRC(raw)
		if !ok {
			return nil, fmt.Errorf("ampapi: invalid ISRC %q", raw)
		}
		keys = append(keys, catalogCacheKey{
			kind:       "isrc",
			storefront: storefront,
			language:   c.cfg.Language,
			id:         code,
		})
	}
	if len(keys) == 0 {
		return map[string][]Song{}, nil
	}
	values, err := c.cache.DoBatch(ctx, keys, searchCacheTTL, songSliceCacheBytes, func(fetchCtx context.Context, missing []catalogCacheKey) (map[catalogCacheKey]any, error) {
		byISRC, err := c.api.SongsByISRCBatch(fetchCtx, storefront, catalogIDs(missing))
		if err != nil {
			return nil, wrapBatchError(cleanAMPAPIError(err))
		}
		fetched := make(map[catalogCacheKey]any, len(missing))
		for _, k := range missing {
			songs := byISRC[k.id]
			if songs == nil {
				songs = []Song{}
			}
			for _, song := range songs {
				if song.ID == "" {
					continue
				}
				c.notePlayback(storefront, song)
				songKey := catalogCacheKey{kind: "song", storefront: storefront, language: c.cfg.Language, id: song.ID}
				c.cache.Put(songKey, song, songCacheBytes(song), songCacheTTL)
			}
			fetched[k] = songs
		}
		return fetched, nil
	})
	err, _ = unwrapBatchError(err)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]Song, len(values))
	for k, v := range values {
		out[k.id] = cloneSongSlice(v.([]Song))
	}
	return out, nil
}
