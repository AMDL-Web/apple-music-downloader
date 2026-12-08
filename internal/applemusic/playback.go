package applemusic

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// The web player's playback hosts. They are not catalog reads: webPlayback
// names the AAC-LC rendition of one song and acquireWebPlaybackLicense trades
// a Widevine challenge for its license. Both take the scraped web JWT (Apple
// refuses the license to the Android developer token) and the
// media-user-token in X-Apple-Music-User-Token.
const (
	webPlaybackURL = "https://play.music.apple.com/WebObjects/MZPlay.woa/wa/webPlayback"
	webLicenseURL  = "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/acquireWebPlaybackLicense"
	playUserHeader = "X-Apple-Music-User-Token"
	// webAACLCFlavor is the asset flavor of the 256 kbps AAC-LC rendition,
	// read when an answer carries no hls-playlist-url.
	webAACLCFlavor = "28:ctrp256"
)

// ErrNoLyrics is a lyrics answer that holds neither a TTML document nor
// plain text.
var ErrNoLyrics error = nonRetryableError("Apple Music returned no lyrics")

// errNoWebPlaybackAsset is a webPlayback answer without an AAC-LC rendition.
var errNoWebPlaybackAsset error = nonRetryableError("Apple Music webPlayback returned no AAC-LC asset")

// playbackRejectedError is a play.* answer that carries a failureType instead
// of a result, with HTTP 200. Apple answers failureType 2002 to a missing,
// invalid or expired media-user-token, and 3076/3077 when the track is
// unavailable in the account's storefront/region.
type playbackRejectedError struct {
	endpoint        string
	failureType     string
	customerMessage string
}

func (e playbackRejectedError) Error() string {
	if e.customerMessage != "" {
		return fmt.Sprintf("Apple Music %s refused request (failureType %s): %s", e.endpoint, e.failureType, e.customerMessage)
	}
	return fmt.Sprintf("Apple Music %s refused the media-user-token (failureType %s)", e.endpoint, e.failureType)
}

// NonRetryable reports true: the same token/track gets the same answer.
func (playbackRejectedError) NonRetryable() bool { return true }

// UserTokenRejected reports true only for failureType 2002 (expired/invalid
// media-user-token), NOT for region-unavailability codes 3076/3077.
func (e playbackRejectedError) UserTokenRejected() bool { return e.failureType == "2002" }

// UnavailableInRegion reports true for failureType 3076 or 3077.
func (e playbackRejectedError) UnavailableInRegion() bool {
	return e.failureType == "3076" || e.failureType == "3077"
}

// IsRegionUnavailable reports whether err indicates track unavailability in
// the account's storefront (Apple failureType 3076/3077).
func IsRegionUnavailable(err error) bool {
	var marker interface{ UnavailableInRegion() bool }
	return errors.As(err, &marker) && marker.UnavailableInRegion()
}

// UserTokenRejected reports an HTTP 401 or 403, which doWithWebAuth returns
// only after a freshly scraped web JWT was refused too.
func (e catalogRequestError) UserTokenRejected() bool {
	return e.statusCode == http.StatusUnauthorized || e.statusCode == http.StatusForbidden
}

// IsUserTokenRejected reports whether err, or an error it wraps, is Apple
// refusing the media-user-token a WebPlayback, License or SongLyrics request
// carried: HTTP 401 or 403, or a play.* failureType. Another token for the
// same account (the wrapper's own) may still be accepted.
func IsUserTokenRejected(err error) bool {
	var marker interface{ UserTokenRejected() bool }
	return errors.As(err, &marker) && marker.UserTokenRejected()
}

// WebPlayback returns the web player's playlist URL for song adamID, which
// carries its AAC-LC rendition, asking as the account mediaUserToken belongs
// to.
func (c *CatalogClient) WebPlayback(ctx context.Context, mediaUserToken, adamID string) (string, error) {
	body, err := json.Marshal(map[string]string{"salableAdamId": adamID})
	if err != nil {
		return "", err
	}
	var out struct {
		FailureType     json.RawMessage `json:"failureType"`
		CustomerMessage string          `json:"customerMessage"`
		SongList        []struct {
			HLSPlaylistURL string `json:"hls-playlist-url"`
			Assets         []struct {
				Flavor string `json:"flavor"`
				URL    string `json:"URL"`
			} `json:"assets"`
		} `json:"songList"`
	}
	if err := c.postPlayback(ctx, webPlaybackURL, mediaUserToken, body, &out); err != nil {
		return "", fmt.Errorf("webPlayback: %w", err)
	}
	if failure := failureType(out.FailureType); failure != "" {
		return "", playbackRejectedError{endpoint: "webPlayback", failureType: failure, customerMessage: out.CustomerMessage}
	}
	if len(out.SongList) == 0 {
		return "", errNoWebPlaybackAsset
	}
	song := out.SongList[0]
	if song.HLSPlaylistURL != "" {
		return song.HLSPlaylistURL, nil
	}
	for _, asset := range song.Assets {
		if asset.Flavor == webAACLCFlavor && asset.URL != "" {
			return asset.URL, nil
		}
	}
	return "", errNoWebPlaybackAsset
}

// License trades a base64 Widevine challenge for the base64 license of key
// uri in song adamID, asking as the account mediaUserToken belongs to.
func (c *CatalogClient) License(ctx context.Context, mediaUserToken, adamID, challenge, uri string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"challenge":      challenge,
		"uri":            uri,
		"key-system":     "com.widevine.alpha",
		"adamId":         adamID,
		"isLibrary":      false,
		"user-initiated": true,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		FailureType     json.RawMessage `json:"failureType"`
		CustomerMessage string          `json:"customerMessage"`
		Status          int             `json:"status"`
		License         string          `json:"license"`
	}
	if err := c.postPlayback(ctx, webLicenseURL, mediaUserToken, body, &out); err != nil {
		return "", fmt.Errorf("acquireWebPlaybackLicense: %w", err)
	}
	if failure := failureType(out.FailureType); failure != "" {
		return "", playbackRejectedError{endpoint: "acquireWebPlaybackLicense", failureType: failure, customerMessage: out.CustomerMessage}
	}
	if out.License == "" {
		return "", fmt.Errorf("acquireWebPlaybackLicense: no license in the answer (status %d)", out.Status)
	}
	return out.License, nil
}

func (c *CatalogClient) postPlayback(ctx context.Context, endpoint, mediaUserToken string, body []byte, out any) error {
	resp, err := c.doWithWebAuth(ctx, appleRequest{
		method: http.MethodPost, url: endpoint, body: body,
		mediaUserToken: mediaUserToken, userTokenHeader: playUserHeader,
	})
	if err != nil {
		return err
	}
	return decodeCatalogResponse(resp, out)
}

// failureType reads a failureType that Apple sends as a string or a number.
func failureType(raw json.RawMessage) string {
	v := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if v == "null" {
		return ""
	}
	return v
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
