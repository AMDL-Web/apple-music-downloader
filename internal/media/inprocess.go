package media

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/logging"

	amcore "github.com/SyngUp/amcore-hiro-go"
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

// playbackClient sends lyrics requests through applemusic.CatalogClient using
// the account's media-user-token (internal/usertoken, afresh on every request),
// sharing the catalog RequestGate and proxy transport. When Apple refuses the
// token (applemusic.IsUserTokenRejected) or returns an unproven 404, the call
// falls back to the in-process native engine (amcore.Manager.Lyrics), which can
// force-refresh the media-user-token and retry once. Every other failure (Apple
// 5xx, 429, timeout) is returned for the pipeline's retries.
type playbackClient interface {
	AccountStorefront(ctx context.Context, mediaUserToken string) (string, error)
	SongLyrics(ctx context.Context, mediaUserToken, storefront, id, language string) (string, error)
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

type remoteRoutingWrapper interface {
	UsesRemoteFor(ctx context.Context) bool
}

// lyricsInProcess fetches songID's lyrics document from Apple. handled is
// false when the wrapper should be asked instead.
func (d *Downloader) lyricsInProcess(ctx context.Context, songID, language string, plainOnly bool) (doc string, handled bool, err error) {
	if rr, ok := d.wrapper.(remoteRoutingWrapper); ok && rr.UsesRemoteFor(amcore.WithAccount(ctx, d.storefront)) {
		return "", false, nil
	}
	token := d.inProcessToken()
	if token == "" {
		return "", false, nil
	}
	storefront, err := d.playback.AccountStorefront(ctx, token)
	if err != nil {
		if ctx.Err() != nil {
			return "", true, ctx.Err()
		}
		d.noteWrapperFallback(ctx, "lyrics", songID, token, err)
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
		d.noteWrapperFallback(ctx, "lyrics", songID, token, err)
		return "", false, nil
	case applemusic.IsNotFound(err), errors.Is(err, applemusic.ErrNoLyrics):
		if d.storefront != "" && storefront != "" && !strings.EqualFold(storefront, d.storefront) {
			// Local token belongs to a different storefront than this cross-region
			// track (e.g. served via remote wrapper): let wrapper.Lyrics answer.
			return "", false, nil
		}
		if d.lyricsTokens.trustMiss(token) {
			return "", true, lyricsNotFoundError{err}
		}
		d.noteWrapperFallback(ctx, "lyrics", songID, token, err)
		return "", false, nil
	default:
		return "", true, err
	}
}

// noteWrapperFallback logs an in-process request handed to the native engine's
// fallback lyrics path, and when Apple refused token marks it for immediate
// native force-refresh. err comes from applemusic, whose messages never carry
// a token.
func (d *Downloader) noteWrapperFallback(ctx context.Context, request, songID, token string, err error) {
	if applemusic.IsUserTokenRejected(err) {
		d.tokens.NoteRejected(token)
	}
	logging.FromContext(ctx, d.logger).Info("in-process request not answered; asking native engine fallback",
		"request", request, "song_id", songID, "error", err)
}
