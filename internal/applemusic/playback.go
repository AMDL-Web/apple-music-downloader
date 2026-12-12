package applemusic

import (
	"context"
	"crypto/sha256"
	"strings"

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
	lang := strings.TrimSpace(language)
	if lang == "" && !c.hasCachedLyricsLanguage(mediaUserToken, storefront) {
		lang = omitLanguageSentinel
	}
	doc, err := c.api.SongLyricsWithHint(ctx, storefront, id, mediaUserToken, ampapi.LyricsOptions{
		Language:  lang,
		Script:    ampapi.DefaultLyricsScript,
		PlainOnly: plainOnly,
	})
	if err != nil {
		return "", cleanAMPAPIError(err)
	}
	return doc, nil
}

func (c *CatalogClient) hasCachedLyricsLanguage(mediaUserToken, storefront string) bool {
	c.langMu.RLock()
	defer c.langMu.RUnlock()
	if mediaUserToken != "" {
		if c.accountLangs[sha256.Sum256([]byte(mediaUserToken))] != "" {
			return true
		}
	}
	if sf := strings.ToLower(strings.TrimSpace(storefront)); sf != "" {
		if c.storefrontLangs[sf] != "" {
			return true
		}
	}
	return false
}

// StorefrontDefaultLanguage returns Apple Music's defaultLanguageTag for
// storefront (for example "zh-Hans-CN" for "cn" or "ja" for "jp") via the
// public /v1/storefronts/{storefront} endpoint, cached per storefront for the
// lifetime of the client.
func (c *CatalogClient) StorefrontDefaultLanguage(ctx context.Context, storefront string) (string, error) {
	tag, err := c.api.StorefrontDefaultLanguage(ctx, storefront)
	if err != nil {
		return "", cleanAMPAPIError(err)
	}
	if sf := strings.ToLower(strings.TrimSpace(storefront)); sf != "" && tag != "" {
		c.langMu.Lock()
		c.storefrontLangs[sf] = tag
		c.langMu.Unlock()
	}
	return tag, nil
}

// AccountStorefront returns the storefront of the account mediaUserToken
// belongs to, cached per SHA-256 token hash with waiter-isolated singleflight
// coalescing. The storefront's defaultLanguageTag from the same response is
// cached alongside it for SongLyricsWithHint when catalog.language is empty.
func (c *CatalogClient) AccountStorefront(ctx context.Context, mediaUserToken string) (string, error) {
	info, err := c.api.AccountStorefrontInfo(ctx, mediaUserToken)
	if err != nil {
		return "", cleanAMPAPIError(err)
	}
	if info.DefaultLanguageTag != "" {
		c.langMu.Lock()
		if mediaUserToken != "" {
			c.accountLangs[sha256.Sum256([]byte(mediaUserToken))] = info.DefaultLanguageTag
		}
		if info.ID != "" {
			c.storefrontLangs[strings.ToLower(info.ID)] = info.DefaultLanguageTag
		}
		c.langMu.Unlock()
	}
	return info.ID, nil
}
