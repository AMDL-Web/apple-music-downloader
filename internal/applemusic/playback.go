package applemusic

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
func (c *CatalogClient) SongLyricsWithHint(ctx context.Context, mediaUserToken, storefront, id, language string, plainOnly bool) (string, error) {
	if language == "" {
		language = "en"
	}
	params := url.Values{
		"l[lyrics]": {language},
		"extend":    {"ttmlLocalizations"},
		"l[script]": {"en-Latn"},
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

// AccountStorefront returns the storefront of the account mediaUserToken
// belongs to, cached per SHA-256 token hash so concurrent multi-account
// workloads never thrash a single slot. Concurrent misses on the same token
// coalesce into one upstream request.
func (c *CatalogClient) AccountStorefront(ctx context.Context, mediaUserToken string) (string, error) {
	key := sha256.Sum256([]byte(mediaUserToken))
	c.accountMu.RLock()
	storefront := c.accountStorefronts[key]
	flight := c.accountFlight
	c.accountMu.RUnlock()
	if storefront != "" {
		return storefront, nil
	}
	if flight == nil {
		c.accountMu.Lock()
		if c.accountFlight == nil {
			c.accountFlight = newFlightGroup[[sha256.Size]byte, string]()
		}
		flight = c.accountFlight
		c.accountMu.Unlock()
	}
	return flight.do(ctx, key, func(fetchCtx context.Context) (string, error) {
		c.accountMu.RLock()
		cached := c.accountStorefronts[key]
		c.accountMu.RUnlock()
		if cached != "" {
			return cached, nil
		}
		var out struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := c.getWithUserToken(fetchCtx, ampAPIBase+"/v1/me/storefront", nil, mediaUserToken, &out); err != nil {
			return "", fmt.Errorf("read the account storefront: %w", err)
		}
		if len(out.Data) == 0 || out.Data[0].ID == "" {
			return "", errors.New("read the account storefront: Apple named none")
		}
		sf := out.Data[0].ID
		c.accountMu.Lock()
		if c.accountStorefronts == nil {
			c.accountStorefronts = make(map[[sha256.Size]byte]string)
		}
		c.accountStorefronts[key] = sf
		c.accountMu.Unlock()
		return sf, nil
	})
}
