package applemusic

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ErrNoLyrics is a lyrics answer that holds neither a TTML document nor
// plain text.
var ErrNoLyrics error = nonRetryableError("Apple Music returned no lyrics")

// UserTokenRejected reports an HTTP 401 or 403, which doWithWebAuth returns
// only after a freshly scraped web JWT was refused too.
func (e catalogRequestError) UserTokenRejected() bool {
	return e.statusCode == http.StatusUnauthorized || e.statusCode == http.StatusForbidden
}

// IsUserTokenRejected reports whether err, or an error it wraps, is Apple
// refusing the media-user-token a SongLyrics or account request carried.
func IsUserTokenRejected(err error) bool {
	var marker interface{ UserTokenRejected() bool }
	return errors.As(err, &marker) && marker.UserTokenRejected()
}

// SongLyrics returns song id's lyrics in storefront, which must be the
// storefront of the account mediaUserToken belongs to (AccountStorefront):
// Apple's word-timed TTML from syllable-lyrics, with the translation in
// language and the romanization, or plain text when that is all Apple has. A
// song without lyrics, a token from another storefront and a rejected token
// all get Apple's 404 (IsNotFound); an answer with no document is ErrNoLyrics.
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
	if language == "" {
		language = c.cachedAccountLanguage(mediaUserToken)
	}
	if language == "" {
		language = c.cachedStorefrontLanguage(storefront)
	}
	params := url.Values{
		"extend":    {"ttmlLocalizations"},
		"l[script]": {"en-Latn"},
	}
	if language != "" {
		params.Set("l[lyrics]", language)
	}
	if plainOnly {
		return c.fetchSongLyricsEndpoint(ctx, mediaUserToken, fmt.Sprintf("%s/v1/catalog/%s/songs/%s/lyrics", ampAPIBase, storefront, id), params)
	}
	doc, err := c.fetchSongLyricsEndpoint(ctx, mediaUserToken, fmt.Sprintf("%s/v1/catalog/%s/songs/%s/syllable-lyrics", ampAPIBase, storefront, id), params)
	if err == nil {
		return doc, nil
	}
	if IsNotFound(err) || errors.Is(err, ErrNoLyrics) {
		fallback, fbErr := c.fetchSongLyricsEndpoint(ctx, mediaUserToken, fmt.Sprintf("%s/v1/catalog/%s/songs/%s/lyrics", ampAPIBase, storefront, id), params)
		if fbErr == nil {
			return fallback, nil
		}
		if !IsNotFound(fbErr) && !errors.Is(fbErr, ErrNoLyrics) {
			return "", fbErr
		}
		return "", err
	}
	return "", err
}

func (c *CatalogClient) fetchSongLyricsEndpoint(ctx context.Context, mediaUserToken, endpoint string, params url.Values) (string, error) {
	var out struct {
		Data []struct {
			Attributes struct {
				TTMLLocalizations string `json:"ttmlLocalizations"`
				Text              string `json:"text"`
				TTML              string `json:"ttml"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := c.getWithUserToken(ctx, endpoint, params, mediaUserToken, &out); err != nil {
		return "", err
	}
	if len(out.Data) == 0 {
		return "", ErrNoLyrics
	}
	attrs := out.Data[0].Attributes
	if attrs.TTMLLocalizations != "" {
		return attrs.TTMLLocalizations, nil
	}
	if attrs.TTML != "" {
		return attrs.TTML, nil
	}
	if attrs.Text != "" {
		return attrs.Text, nil
	}
	return "", ErrNoLyrics
}

type accountStorefront struct {
	id              string
	defaultLanguage string
}

// cachedAccountLanguage returns the defaultLanguageTag Apple reported for
// mediaUserToken's storefront on an earlier AccountStorefront call, or "".
func (c *CatalogClient) cachedAccountLanguage(mediaUserToken string) string {
	if mediaUserToken == "" {
		return ""
	}
	key := sha256.Sum256([]byte(mediaUserToken))
	c.accountMu.RLock()
	lang := c.accountStorefronts[key].defaultLanguage
	c.accountMu.RUnlock()
	return lang
}

// cachedStorefrontLanguage returns the cached defaultLanguageTag for storefront,
// or "" if none has been fetched yet.
func (c *CatalogClient) cachedStorefrontLanguage(storefront string) string {
	sf := strings.ToLower(strings.TrimSpace(storefront))
	if sf == "" {
		return ""
	}
	c.accountMu.RLock()
	lang := c.storefrontLangs[sf]
	c.accountMu.RUnlock()
	return lang
}

// StorefrontDefaultLanguage returns Apple Music's defaultLanguageTag for
// storefront (for example "zh-Hans-CN" for "cn" or "ja" for "jp") via the
// public /v1/storefronts/{storefront} endpoint, cached per storefront for the
// lifetime of the client. Concurrent misses on the same storefront coalesce
// into one upstream request.
func (c *CatalogClient) StorefrontDefaultLanguage(ctx context.Context, storefront string) (string, error) {
	sf := strings.ToLower(strings.TrimSpace(storefront))
	if !ValidStorefront(sf) {
		return "", fmt.Errorf("invalid storefront %q", storefront)
	}
	c.accountMu.RLock()
	lang := c.storefrontLangs[sf]
	flight := c.storefrontLangFlight
	c.accountMu.RUnlock()
	if lang != "" {
		return lang, nil
	}
	if flight == nil {
		c.accountMu.Lock()
		if c.storefrontLangFlight == nil {
			c.storefrontLangFlight = newFlightGroup[string, string]()
		}
		flight = c.storefrontLangFlight
		c.accountMu.Unlock()
	}
	return flight.do(ctx, sf, func(fetchCtx context.Context) (string, error) {
		c.accountMu.RLock()
		cached := c.storefrontLangs[sf]
		c.accountMu.RUnlock()
		if cached != "" {
			return cached, nil
		}
		var out struct {
			Data []struct {
				Attributes struct {
					DefaultLanguageTag string `json:"defaultLanguageTag"`
				} `json:"attributes"`
			} `json:"data"`
		}
		if err := c.get(fetchCtx, fmt.Sprintf("%s/v1/storefronts/%s", ampAPIBase, sf), nil, &out); err != nil {
			return "", fmt.Errorf("read storefront %s default language: %w", sf, err)
		}
		if len(out.Data) == 0 {
			return "", fmt.Errorf("read storefront %s default language: Apple returned none", sf)
		}
		tag := strings.TrimSpace(out.Data[0].Attributes.DefaultLanguageTag)
		if tag == "" {
			return "", fmt.Errorf("read storefront %s default language: Apple named none", sf)
		}
		c.accountMu.Lock()
		if c.storefrontLangs == nil {
			c.storefrontLangs = make(map[string]string)
		}
		c.storefrontLangs[sf] = tag
		c.accountMu.Unlock()
		return tag, nil
	})
}

// AccountStorefront returns the storefront of the account mediaUserToken
// belongs to, cached per SHA-256 token hash so concurrent multi-account
// workloads never thrash a single slot. Concurrent misses on the same token
// coalesce into one upstream request. The storefront's defaultLanguageTag from
// the same response is cached alongside it for SongLyricsWithHint when
// catalog.language is empty.
func (c *CatalogClient) AccountStorefront(ctx context.Context, mediaUserToken string) (string, error) {
	key := sha256.Sum256([]byte(mediaUserToken))
	c.accountMu.RLock()
	entry := c.accountStorefronts[key]
	flight := c.accountFlight
	c.accountMu.RUnlock()
	if entry.id != "" {
		return entry.id, nil
	}
	if flight == nil {
		c.accountMu.Lock()
		if c.accountFlight == nil {
			c.accountFlight = newFlightGroup[[sha256.Size]byte, accountStorefront]()
		}
		flight = c.accountFlight
		c.accountMu.Unlock()
	}
	got, err := flight.do(ctx, key, func(fetchCtx context.Context) (accountStorefront, error) {
		c.accountMu.RLock()
		cached := c.accountStorefronts[key]
		c.accountMu.RUnlock()
		if cached.id != "" {
			return cached, nil
		}
		var out struct {
			Data []struct {
				ID         string `json:"id"`
				Attributes struct {
					DefaultLanguageTag string `json:"defaultLanguageTag"`
				} `json:"attributes"`
			} `json:"data"`
		}
		if err := c.getWithUserToken(fetchCtx, ampAPIBase+"/v1/me/storefront", nil, mediaUserToken, &out); err != nil {
			return accountStorefront{}, fmt.Errorf("read the account storefront: %w", err)
		}
		if len(out.Data) == 0 || out.Data[0].ID == "" {
			return accountStorefront{}, errors.New("read the account storefront: Apple named none")
		}
		sf := accountStorefront{
			id:              out.Data[0].ID,
			defaultLanguage: strings.TrimSpace(out.Data[0].Attributes.DefaultLanguageTag),
		}
		c.accountMu.Lock()
		if c.accountStorefronts == nil {
			c.accountStorefronts = make(map[[sha256.Size]byte]accountStorefront)
		}
		c.accountStorefronts[key] = sf
		if sf.defaultLanguage != "" {
			if c.storefrontLangs == nil {
				c.storefrontLangs = make(map[string]string)
			}
			c.storefrontLangs[strings.ToLower(sf.id)] = sf.defaultLanguage
		}
		c.accountMu.Unlock()
		return sf, nil
	})
	if err != nil {
		return "", err
	}
	return got.id, nil
}
