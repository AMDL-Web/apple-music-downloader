// Package webplayer provides server-side playback resolution, lossless ALAC-to-FLAC
// browser compatibility transcoding, streaming cache, lyrics, credits, and
// opt-in listening history for the Wasm browser console.
package webplayer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/internal/db"
	"amdl/internal/wrapper"
)

const (
	maxActiveTokens = 128
	tokenTTL        = 30 * time.Minute
)

// Config wires backend services into Service.
type Config struct {
	Store                *db.Store
	Pool                 *wrapper.Client
	Song                 func(context.Context, string, string) (ampapi.Song, error)
	SongMotion           func(context.Context, string, string) (string, error)
	Hints                *playback.HintStore
	NewPlaybackTransport func() *cdnhttp.EdgeTransport
	CacheDir             string
	CacheLimitBytes      int64
	Logger               *slog.Logger
}

type tokenEntry struct {
	token       string
	createdAt   time.Time
	localPath   string
	contentType string
	progressive *progressiveEntry
	ownerCtx    context.Context // nil for local files; revokes online tokens on account change
}

// Service serves browser Wasm playback over the HTTP API.
type Service struct {
	cfg      Config
	ctx      context.Context
	cancel   context.CancelFunc
	unsub    func()
	cache    *streamCache
	online   onlineSource
	histMu   sync.Mutex
	history  *playHistory
	tokMu    sync.Mutex
	tokens   map[string]*tokenEntry
	tokOrder []string
}

// New creates a Service backed by cfg. Call Close on server shutdown.
func New(cfg Config) *Service {
	limit := cfg.CacheLimitBytes
	if limit == 0 {
		limit = DefaultCacheLimitBytes
	} else if limit < 0 {
		limit = 0
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		cfg:    cfg,
		ctx:    ctx,
		cancel: cancel,
		cache:  newStreamCache(cfg.CacheDir, limit),
		tokens: map[string]*tokenEntry{},
	}
	if cfg.Pool != nil {
		s.unsub = cfg.Pool.AddPlaybackChangeHandler(s.recheckAccount)
	}
	return s
}

// Close releases active sessions, background downloads, and transient files.
func (s *Service) Close() {
	if s.unsub != nil {
		s.unsub()
	}
	s.cancel()
	s.RevokeActivity()
	s.online.close()
	s.cache.Close()
	s.tokMu.Lock()
	entries := make([]*tokenEntry, 0, len(s.tokens))
	for _, e := range s.tokens {
		entries = append(entries, e)
	}
	s.tokens = map[string]*tokenEntry{}
	s.tokOrder = nil
	s.tokMu.Unlock()
	for _, e := range entries {
		if e.progressive != nil {
			e.progressive.cleanupTransient()
		}
	}
}

func (s *Service) issueToken(e *tokenEntry) string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	tok := hex.EncodeToString(raw[:])
	e.token = tok
	e.createdAt = time.Now()

	s.tokMu.Lock()
	s.tokens[tok] = e
	s.tokOrder = append(s.tokOrder, tok)
	now := time.Now()
	var evicted []*tokenEntry
	for len(s.tokOrder) > 0 {
		oldest := s.tokOrder[0]
		cur := s.tokens[oldest]
		if cur == nil {
			s.tokOrder = s.tokOrder[1:]
			continue
		}
		if len(s.tokOrder) <= maxActiveTokens && now.Sub(cur.createdAt) < tokenTTL {
			break
		}
		s.tokOrder = s.tokOrder[1:]
		delete(s.tokens, oldest)
		evicted = append(evicted, cur)
	}
	s.tokMu.Unlock()

	for _, old := range evicted {
		if old.progressive != nil {
			old.progressive.cleanupTransient()
		}
	}
	return tok
}

func (s *Service) lookupToken(tok string) (*tokenEntry, bool) {
	s.tokMu.Lock()
	e := s.tokens[tok]
	s.tokMu.Unlock()
	if e == nil || time.Since(e.createdAt) > tokenTTL {
		return nil, false
	}
	if e.ownerCtx != nil && e.ownerCtx.Err() != nil {
		return nil, false
	}
	return e, true
}

func normalizeLevel(level string) string {
	switch level {
	case "efficient", "high", "lossless":
		return level
	default:
		return "hires"
	}
}

func normalizePolicy(policy string) playback.QualityPolicy {
	if policy == "stable" || policy == "strict" {
		return playback.QualityPolicy{Mode: playback.QualityMode(policy)}
	}
	return playback.QualityPolicy{}
}

func normalizeAtmos(atmos string) string {
	if atmos == "headphones" || atmos == "speakers" {
		return atmos
	}
	return ""
}

// Resolve locates a playable local download first, or resolves an Apple Music
// subscription stream, and returns a short-lived streaming token and metadata.
func (s *Service) Resolve(ctx context.Context, req ResolveRequest) (ResolveResult, error) {
	songID := strings.TrimSpace(req.SongID)
	if !ampapi.IsCatalogID(songID) {
		return ResolveResult{}, ErrInvalidSongID
	}

	// 1. Completed downloads take priority and work offline.
	if s.cfg.Store != nil {
		files, rates, err := s.cfg.Store.CompletedPaths(ctx, []string{songID})
		if err == nil {
			for _, p := range files[songID] {
				probe, ok := probeLocalTrack(p, rates[p])
				if !ok {
					continue
				}
				return s.resolveLocal(probe, req.ALACSupported)
			}
		}
	}

	// 2. Fall back to an eligible Apple Music subscription account.
	owner, err := s.selectAccount()
	if err != nil {
		return ResolveResult{}, &ResolveError{Category: "account", Status: http.StatusServiceUnavailable, Err: err}
	}
	if owner == nil {
		return ResolveResult{}, &ResolveError{Category: "account", Status: http.StatusForbidden}
	}
	bypassDisk := s.cache.limitBytes.Load() <= 0
	sess, err := s.sessionFor(ctx, owner, bypassDisk)
	if err != nil {
		return ResolveResult{}, &ResolveError{Category: "account", Status: http.StatusServiceUnavailable, Err: err}
	}

	level := normalizeLevel(req.Level)
	atmos := normalizeAtmos(req.Atmos)
	policy := normalizePolicy(req.Policy)
	ask := playback.Ask(level, atmos)
	pbReq := playback.Request{
		ID:      songID,
		Kind:    playback.KindCatalog,
		Quality: ask,
		Policy:  policy,
		Ahead:   req.Ahead,
	}
	if req.Refresh {
		sess.Invalidate(pbReq)
	}
	stream, err := sess.Resolve(ctx, pbReq)
	if err != nil {
		return ResolveResult{}, classifyResolveError(err)
	}

	transcodeFLAC := strings.EqualFold(stream.Codec, "alac") && !req.ALACSupported
	ext, contentType := ".m4a", "audio/mp4"
	if transcodeFLAC {
		ext, contentType = ".flac", "audio/flac"
	}
	cacheKey := s.cache.cacheKey("online", owner.scope.Key(), songID, stream.Quality, string(policy.Mode), ext)
	httpClient := sess.HTTPClient()
	streamURL := stream.URL
	streamHeaders := stream.Headers.Clone()
	ownerCtx := owner.ctx

	entry, err := s.cache.getOrStart(cacheKey, ext, contentType, func(bgCtx context.Context, pw *progressiveWriter) error {
		fetchCtx, cancel := context.WithCancel(bgCtx)
		defer cancel()
		stopOwner := context.AfterFunc(ownerCtx, cancel)
		defer stopOwner()

		httpReq, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, streamURL, nil)
		if err != nil {
			return err
		}
		for k, v := range streamHeaders {
			httpReq.Header[k] = v
		}
		res, err := httpClient.Do(httpReq)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusPartialContent {
			return playback.HTTPFailure(res)
		}
		if transcodeFLAC {
			return transcodeFragmentedALACToFLAC(fetchCtx, res.Body, pw, pw.Notify)
		}
		_, err = io.Copy(pw, res.Body)
		return err
	})
	if err != nil {
		return ResolveResult{}, &ResolveError{Category: "play", Status: http.StatusBadGateway, Err: err}
	}

	tok := s.issueToken(&tokenEntry{
		contentType: contentType,
		progressive: entry,
		ownerCtx:    ownerCtx,
	})
	codec := strings.ToLower(strings.TrimSpace(stream.Codec))
	if codec == "" {
		codec = "aac"
	}
	res := ResolveResult{
		Token:       tok,
		StreamURL:   "/api/v1/player/audio/" + tok,
		ContentType: contentType,
		Local:       false,
		Complete:    entry.isComplete(),
		Codec:       codec,
		BitDepth:    stream.BitDepth,
		SampleRate:  stream.SampleRate,
		Bitrate:     stream.BitRate,
		DurationMS:  durationToMS(stream.Duration),
		Quality:     stream.Quality,
		Fallback:    string(stream.FallbackReason),
	}
	if stream.Loudness != nil && stream.Loudness.LKFS != 0 {
		res.LoudnessGainDB = stream.Loudness.SoundCheckGain()
		res.LoudnessPeak = stream.Loudness.Peak
		res.HasLoudness = true
	}
	return res, nil
}

func (s *Service) resolveLocal(probe localTrackProbe, alacSupported bool) (ResolveResult, error) {
	var (
		tok         string
		contentType string
		complete    = true
	)
	switch {
	case probe.codec == "flac":
		contentType = "audio/flac"
		tok = s.issueToken(&tokenEntry{localPath: probe.path, contentType: contentType})
	case probe.codec == "aac" || (probe.codec == "alac" && alacSupported):
		contentType = "audio/mp4"
		tok = s.issueToken(&tokenEntry{localPath: probe.path, contentType: contentType})
	default:
		// Browser cannot decode ALAC natively (Chrome/Firefox/Edge): transcode
		// losslessly to FLAC into the server playback cache.
		contentType = "audio/flac"
		key := s.cache.cacheKey("local-alac-flac", probe.path, strconv.FormatInt(probe.size, 10), strconv.FormatInt(probe.modTime.UnixNano(), 10))
		entry, err := s.cache.getOrStart(key, ".flac", contentType, func(ctx context.Context, pw *progressiveWriter) error {
			return transcodeLocalALACToFLAC(ctx, probe.path, pw)
		})
		if err != nil {
			return ResolveResult{}, &ResolveError{Category: "play", Status: http.StatusInternalServerError, Err: err}
		}
		complete = entry.isComplete()
		tok = s.issueToken(&tokenEntry{contentType: contentType, progressive: entry})
	}
	return ResolveResult{
		Token:          tok,
		StreamURL:      "/api/v1/player/audio/" + tok,
		ContentType:    contentType,
		Local:          true,
		Complete:       complete,
		Codec:          probe.codec,
		BitDepth:       probe.bitDepth,
		SampleRate:     probe.sampleRate,
		Bitrate:        probe.bitrate,
		DurationMS:     durationToMS(probe.duration),
		Quality:        "local",
		LoudnessGainDB: probe.gainDB,
		LoudnessPeak:   probe.peak,
		HasLoudness:    probe.hasLoudness,
	}, nil
}

func classifyResolveError(err error) error {
	if errors.Is(err, playback.ErrQualityUnavailable) {
		return &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: err}
	}
	d := playback.Diagnose(err)
	switch d.Code {
	case "signIn", "setup":
		return &ResolveError{Category: "account", Status: http.StatusForbidden, Err: err}
	case "network", "timeout", "unavailable", "quality", "rateLimited":
		status := http.StatusBadGateway
		if d.Code == "quality" {
			status = http.StatusNotAcceptable
		} else if d.Code == "rateLimited" {
			status = http.StatusTooManyRequests
		}
		return &ResolveError{Category: d.Code, Status: status, Err: err}
	default:
		return &ResolveError{Category: "play", Status: http.StatusBadGateway, Err: err}
	}
}

// ServeAudio streams the resolved audio identified by token.
func (s *Service) ServeAudio(w http.ResponseWriter, r *http.Request, token string) {
	e, ok := s.lookupToken(token)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if e.localPath != "" {
		serveFile(w, r, e.localPath, e.contentType)
		return
	}
	if e.progressive != nil {
		e.progressive.serveHTTP(w, r)
		return
	}
	http.NotFound(w, r)
}

// Lyrics returns resolved timed/plain lyrics for songID, preferring local
// sidecars before falling back to Apple Music catalog lyrics.
func (s *Service) Lyrics(ctx context.Context, songID, language string) ([]lyrics.ResolvedLine, error) {
	if !ampapi.IsCatalogID(songID) {
		return nil, ErrInvalidSongID
	}
	var paths []string
	if s.cfg.Store != nil {
		if files, _, err := s.cfg.Store.CompletedPaths(ctx, []string{songID}); err == nil {
			paths = files[songID]
		}
	}
	var catalogFn func(context.Context, string) (string, error)
	if owner, err := s.selectAccount(); err == nil && owner != nil && s.cfg.Pool != nil && s.cfg.Pool.Manager() != nil {
		accountID := owner.scope.AccountID
		catalogFn = func(ctx context.Context, song string) (string, error) {
			return s.cfg.Pool.Manager().Lyrics(amcore.WithAccount(ctx, accountID), song, amcore.LyricsOptions{
				Language: language,
				Script:   ampapi.DefaultLyricsScript,
			})
		}
	}
	lines := readLyrics(ctx, songID, paths, language, catalogFn)
	if lines == nil {
		lines = []lyrics.ResolvedLine{}
	}
	return lines, nil
}

// SongCredits resolves artist and album catalog links for songID.
func (s *Service) SongCredits(ctx context.Context, storefront, songID string) (SongCredits, error) {
	if !ampapi.IsCatalogID(songID) {
		return SongCredits{}, ErrInvalidSongID
	}
	if s.cfg.Song == nil {
		return SongCredits{}, nil
	}
	tctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	song, err := s.cfg.Song(tctx, storefront, songID)
	if err != nil || song.ID != songID {
		return SongCredits{}, nil
	}
	artistID := song.ArtistID
	if !ampapi.IsCatalogID(artistID) {
		artistID = ampapi.ArtistIDFromURL(song.ArtistURL)
	}
	return SongCredits{
		ArtistID:   artistID,
		AlbumID:    song.AlbumID,
		ArtistName: song.ArtistName,
		AlbumName:  song.AlbumName,
	}, nil
}

// SongMotion resolves the animated cover HLS master URL for songID.
func (s *Service) SongMotion(ctx context.Context, storefront, songID string) (string, error) {
	if !ampapi.IsCatalogID(songID) {
		return "", ErrInvalidSongID
	}
	if s.cfg.SongMotion == nil {
		return "", nil
	}
	tctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	master, err := s.cfg.SongMotion(tctx, storefront, songID)
	if err != nil {
		return "", nil
	}
	return master, nil
}

// CacheStatus returns current playback cache usage and limit.
func (s *Service) CacheStatus() (CacheStatus, error) {
	return s.cache.stats()
}

// SetCacheLimit updates the playback cache byte limit and trims excess files.
func (s *Service) SetCacheLimit(limitBytes int64) (CacheStatus, error) {
	if limitBytes <= 0 {
		_ = s.clearResolverCache()
	}
	return s.cache.setLimit(limitBytes)
}

// ClearCache removes cached playback streams and resolver metadata without
// touching user downloads.
func (s *Service) ClearCache() (CacheStatus, error) {
	resErr := s.clearResolverCache()
	st, cacheErr := s.cache.clear()
	if cacheErr != nil {
		return st, cacheErr
	}
	if resErr != nil {
		return st, fmt.Errorf("clear resolver cache: %w", resErr)
	}
	return st, nil
}
