package applemusic

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// ErrNoLyrics is a lyrics answer that holds neither a TTML document nor
// plain text.
var ErrNoLyrics = ampapi.ErrNoLyrics

// SongLyrics returns song id's lyrics in storefront (which must match the
// account storefront of mediaUserToken), trying /syllable-lyrics first and
// falling back to /lyrics on 404 or an empty payload.
func (c *CatalogClient) SongLyrics(ctx context.Context, mediaUserToken, storefront, id, language string) (string, error) {
	return c.SongLyricsWithHint(ctx, mediaUserToken, storefront, id, language, false)
}

// SongLyricsWithHint is SongLyrics with a catalog hint: when plainOnly is true
// (Apple explicitly reported hasLyrics=true and hasTimeSyncedLyrics=false), it
// skips the guaranteed 404 on /syllable-lyrics and queries /lyrics directly.
// When language is empty, it uses the account storefront's defaultLanguageTag
// cached by AccountStorefront or StorefrontDefaultLanguage (if known), or omits
// l[lyrics] otherwise.
func (c *CatalogClient) SongLyricsWithHint(ctx context.Context, mediaUserToken, storefront, id, language string, plainOnly bool) (string, error) {
	doc, err := c.api.SongLyricsWithHint(ctx, storefront, id, mediaUserToken, ampapi.LyricsOptions{
		Language:  language,
		Script:    ampapi.DefaultLyricsScript,
		PlainOnly: plainOnly,
	})
	if err != nil {
		return "", cleanAMPAPIError(err)
	}
	return doc, nil
}

// StorefrontDefaultLanguage returns Apple Music's defaultLanguageTag for
// storefront (for example "zh-Hans-CN" for "cn" or "ja" for "jp") via the
// public /v1/storefronts/{storefront} endpoint, cached per storefront for the
// lifetime of the client.
func (c *CatalogClient) StorefrontDefaultLanguage(ctx context.Context, storefront string) (string, error) {
	tag, err := c.api.StorefrontDefaultLanguage(ctx, storefront)
	return tag, cleanAMPAPIError(err)
}

// AccountStorefront returns the storefront of the account mediaUserToken
// belongs to, cached per SHA-256 token hash with waiter-isolated singleflight
// coalescing. The storefront's defaultLanguageTag from the same response is
// cached alongside it for SongLyricsWithHint when catalog.language is empty.
func (c *CatalogClient) AccountStorefront(ctx context.Context, mediaUserToken string) (string, error) {
	sf, err := c.api.AccountStorefront(ctx, mediaUserToken)
	return sf, cleanAMPAPIError(err)
}
