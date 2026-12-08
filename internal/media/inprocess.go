package media

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/logging"
)

const (
	// tokenLyricsFreshTTL is how long a media-user-token that recently
	// succeeded on Apple's lyrics endpoint is trusted to distinguish genuine
	// missing-lyrics 404s from a stale/rejected token.
	tokenLyricsFreshTTL     = 5 * time.Minute
	maxConsecutiveLyrics404 = 3
)

type tokenLyricsRecord struct {
	lastOK time.Time
	misses int
}

// lyricsTokenState tracks recently validated media-user-tokens across jobs so
// genuine lyrics 404s do not trigger a 2x wrapper fallback waterfall once the
// current token has proven accepted by Apple's lyrics endpoint.
type lyricsTokenState struct {
	mu      sync.Mutex
	records map[[sha256.Size]byte]tokenLyricsRecord
}

func newLyricsTokenState() *lyricsTokenState {
	return &lyricsTokenState{records: make(map[[sha256.Size]byte]tokenLyricsRecord)}
}

func (s *lyricsTokenState) noteOK(token string) {
	if s == nil || token == "" {
		return
	}
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	if s.records == nil {
		s.records = make(map[[sha256.Size]byte]tokenLyricsRecord)
	}
	s.records[key] = tokenLyricsRecord{lastOK: time.Now(), misses: 0}
	s.mu.Unlock()
}

func (s *lyricsTokenState) forget(token string) {
	if s == nil || token == "" {
		return
	}
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	delete(s.records, key)
	s.mu.Unlock()
}

// trustMiss reports whether token recently succeeded on SongLyrics and has not
// hit too many consecutive 404s, meaning a 404 is almost certainly a song
// without lyrics rather than a rejected token.
func (s *lyricsTokenState) trustMiss(token string) bool {
	if s == nil || token == "" {
		return false
	}
	key := sha256.Sum256([]byte(token))
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	if !ok || now.Sub(rec.lastOK) >= tokenLyricsFreshTTL {
		delete(s.records, key)
		return false
	}
	rec.misses++
	if rec.misses >= maxConsecutiveLyrics404 {
		// Re-probe via wrapper after several consecutive misses in case the
		// token was revoked mid-session.
		delete(s.records, key)
		return false
	}
	s.records[key] = rec
	return true
}

// playbackClient sends the lyrics, WebPlayback and license requests that
// wrapper-lite would otherwise make for us with the account's
// media-user-token (applemusic.CatalogClient). The Downloader uses it whenever
// it can read a media-user-token (internal/usertoken, afresh on every
// request), and the wrapper when it cannot, as before. These requests take
// the Apple request gate, not the wrapper's permits.
//
// A failed in-process request goes to the wrapper only when Apple refused the
// token (applemusic.IsUserTokenRejected): amdl's copy may be older than the
// token the wrapper has in memory, which still works. Lyrics also go
// to the wrapper on a 404 when the token has not yet been proven valid for
// lyrics (or after consecutive misses), because Apple answers a rejected token
// there with the same 404 as a song without lyrics, and on an account
// storefront that cannot be read. Every other failure (Apple 5xx, 429, a
// timeout) is returned for the pipeline's retries: the wrapper would meet it
// too.
type playbackClient interface {
	AccountStorefront(ctx context.Context, mediaUserToken string) (string, error)
	SongLyrics(ctx context.Context, mediaUserToken, storefront, id, language string) (string, error)
	WebPlayback(ctx context.Context, mediaUserToken, adamID string) (string, error)
	License(ctx context.Context, mediaUserToken, adamID, challenge, uri string) (string, error)
}

type hintedLyricsClient interface {
	SongLyricsWithHint(ctx context.Context, mediaUserToken, storefront, id, language string, plainOnly bool) (string, error)
}

type storefrontLanguageLookup interface {
	StorefrontDefaultLanguage(ctx context.Context, storefront string) (string, error)
}

// wrapperLyricsLanguage resolves the translation language to forward to
// wrapper.Lyrics when catalog.language is empty ("follow storefront").
// wrapper-lite defaults an omitted language parameter to "en", so resolving
// the serving storefront's defaultLanguageTag keeps non-English storefronts on
// localized translations even without GET /token or on wrapper fallback.
func (d *Downloader) wrapperLyricsLanguage(ctx context.Context, language string) string {
	if language != "" || ctx.Err() != nil {
		return language
	}
	lookup, ok := d.playback.(storefrontLanguageLookup)
	if !ok {
		lookup, ok = d.catalog.(storefrontLanguageLookup)
	}
	if !ok {
		return ""
	}
	var sf string
	if d.storefront != "" && d.tokens.Serves(d.storefront) {
		sf = d.storefront
	} else {
		var err error
		sf, err = d.AccountStorefront(ctx)
		if err != nil || sf == "" {
			return ""
		}
	}
	lang, err := lookup.StorefrontDefaultLanguage(ctx, sf)
	if err != nil {
		return ""
	}
	return lang
}

// inProcessToken is the media-user-token for an in-process request, or ""
// when the request goes to the wrapper.
func (d *Downloader) inProcessToken() string {
	if d.playback == nil {
		return ""
	}
	return d.mediaUserToken()
}

// lyricsInProcess fetches songID's lyrics document from Apple. handled is
// false when the wrapper should be asked instead.
func (d *Downloader) lyricsInProcess(ctx context.Context, songID, language string, plainOnly bool) (doc string, handled bool, err error) {
	token := d.inProcessToken()
	if token == "" {
		return "", false, nil
	}
	storefront, err := d.playback.AccountStorefront(ctx, token)
	if err != nil {
		if ctx.Err() != nil {
			return "", true, ctx.Err()
		}
		d.noteWrapperFallback(ctx, "lyrics", songID, err)
		return "", false, nil
	}
	if hinted, ok := d.playback.(hintedLyricsClient); ok && plainOnly {
		doc, err = hinted.SongLyricsWithHint(ctx, token, storefront, songID, language, true)
	} else {
		doc, err = d.playback.SongLyrics(ctx, token, storefront, songID, language)
	}
	switch {
	case err == nil:
		d.lyricsTokens.noteOK(token)
		return doc, true, nil
	case applemusic.IsUserTokenRejected(err):
		d.lyricsTokens.forget(token)
		d.noteWrapperFallback(ctx, "lyrics", songID, err)
		return "", false, nil
	case applemusic.IsNotFound(err), errors.Is(err, applemusic.ErrNoLyrics):
		if d.lyricsTokens.trustMiss(token) {
			return "", true, lyricsNotFoundError{err}
		}
		d.noteWrapperFallback(ctx, "lyrics", songID, err)
		return "", false, nil
	default:
		return "", true, err
	}
}

// webPlaybackURL returns songID's AAC-LC WebPlayback playlist URL.
func (d *Downloader) webPlaybackURL(ctx context.Context, songID string) (string, error) {
	if token := d.inProcessToken(); token != "" {
		playlistURL, err := d.playback.WebPlayback(ctx, token, songID)
		if err == nil || !applemusic.IsUserTokenRejected(err) {
			return playlistURL, err
		}
		d.lyricsTokens.forget(token)
		d.noteWrapperFallback(ctx, "webPlayback", songID, err)
	}
	return d.wrapper.WebPlayback(ctx, songID)
}

// aacLCLicense trades a base64 Widevine challenge for songID's base64
// license.
func (d *Downloader) aacLCLicense(ctx context.Context, songID, challenge, keyURI string) (string, error) {
	if token := d.inProcessToken(); token != "" {
		license, err := d.playback.License(ctx, token, songID, challenge, keyURI)
		if err == nil || !applemusic.IsUserTokenRejected(err) {
			return license, err
		}
		d.lyricsTokens.forget(token)
		d.noteWrapperFallback(ctx, "license", songID, err)
	}
	return d.wrapper.License(ctx, songID, challenge, keyURI)
}

// noteWrapperFallback logs an in-process request handed to the wrapper, and
// when Apple refused the token asks the token provider to fetch the wrapper's
// again. err comes from applemusic, whose messages never carry a token.
func (d *Downloader) noteWrapperFallback(ctx context.Context, request, songID string, err error) {
	if applemusic.IsUserTokenRejected(err) {
		d.tokens.NoteRejected(d.inProcessToken())
		d.tokens.RefreshSoon()
	}
	logging.FromContext(ctx, d.logger).Info("in-process request not answered; asking the wrapper",
		"request", request, "song_id", songID, "error", err)
}
