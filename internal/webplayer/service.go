// Package webplayer provides the thin server-side playback control plane for
// the browser Wasm player: local downloaded file serving, online Apple Music
// HLS manifest + FairPlay key resolution for direct browser CDN fetching,
// allowlisted fallback proxy, lyrics, credits, motion artwork, and opt-in
// listening history.
package webplayer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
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
	Logger               *slog.Logger
}

type tokenEntry struct {
	token       string
	createdAt   time.Time
	localPath   string
	contentType string
	owner       *playbackOwner
	ownerCtx    context.Context // nil for local files; revokes online tokens on account change
	mediaURL    string
	allowedURLs []string
}

// Service serves the browser Wasm player control plane over the HTTP API.
type Service struct {
	cfg      Config
	ctx      context.Context
	cancel   context.CancelFunc
	unsub    func()
	online   onlineSource
	histMu   sync.Mutex
	history  *playHistory
	tokMu    sync.Mutex
	tokens   map[string]*tokenEntry
	tokOrder []string
}

// New creates a Service backed by cfg. Call Close on server shutdown.
func New(cfg Config) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		cfg:    cfg,
		ctx:    ctx,
		cancel: cancel,
		tokens: map[string]*tokenEntry{},
	}
	if cfg.Pool != nil {
		s.unsub = cfg.Pool.AddPlaybackChangeHandler(s.recheckAccount)
	}
	return s
}

// Close releases active sessions and revokes active tokens.
func (s *Service) Close() {
	if s.unsub != nil {
		s.unsub()
	}
	s.cancel()
	s.RevokeActivity()
	s.online.close()
	s.tokMu.Lock()
	s.tokens = map[string]*tokenEntry{}
	s.tokOrder = nil
	s.tokMu.Unlock()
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
	}
	s.tokMu.Unlock()
	return tok
}

func (s *Service) lookupToken(token string) (*tokenEntry, bool) {
	s.tokMu.Lock()
	e, ok := s.tokens[token]
	s.tokMu.Unlock()
	if !ok || e == nil {
		return nil, false
	}
	if time.Since(e.createdAt) >= tokenTTL {
		return nil, false
	}
	if e.ownerCtx != nil && e.ownerCtx.Err() != nil {
		return nil, false
	}
	return e, true
}

func normalizeSongID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 64 {
		return ""
	}
	for _, r := range id {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '.' || r == '-' || r == '_' {
			continue
		}
		return ""
	}
	return id
}

func normalizeLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "efficient", "high", "lossless", "hires":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "hires"
	}
}

func normalizeAtmos(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "headphones", "speakers":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func normalizePolicyMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "strict":
		return "strict"
	case "stable":
		return "stable"
	default:
		return ""
	}
}

// Resolve locates a completed local download or resolves an Apple Music HLS
// stream manifest and FairPlay keys for direct client CDN playback. When
// req.PreferRemote is true, direct Apple streaming is attempted first with
// automatic fallback to any completed local download if online resolution fails.
func (s *Service) Resolve(ctx context.Context, req ResolveRequest) (ResolveResult, error) {
	songID := normalizeSongID(req.SongID)
	if songID == "" {
		return ResolveResult{}, ErrInvalidSongID
	}

	findLocal := func() (ResolveResult, bool) {
		if s.cfg.Store == nil {
			return ResolveResult{}, false
		}
		files, rates, err := s.cfg.Store.CompletedPaths(ctx, []string{songID})
		if err != nil {
			return ResolveResult{}, false
		}
		for _, p := range files[songID] {
			probe, ok := probeLocalTrack(p, rates[p])
			if !ok {
				continue
			}
			return s.resolveLocal(probe), true
		}
		return ResolveResult{}, false
	}

	if !req.PreferRemote {
		if res, ok := findLocal(); ok {
			return res, nil
		}
	}

	// Control-plane resolution against the eligible Apple Music account.
	owner, err := s.selectAccount()
	if err != nil {
		if req.PreferRemote {
			if res, ok := findLocal(); ok {
				return res, nil
			}
		}
		return ResolveResult{}, &ResolveError{Category: "account", Status: http.StatusServiceUnavailable, Err: err}
	}
	if owner == nil {
		if req.PreferRemote {
			if res, ok := findLocal(); ok {
				return res, nil
			}
		}
		return ResolveResult{}, &ResolveError{Category: "account", Status: http.StatusForbidden}
	}
	res, err := s.resolveOnline(ctx, owner, songID, req)
	if err != nil && req.PreferRemote && ctx.Err() == nil {
		if localRes, ok := findLocal(); ok {
			return localRes, nil
		}
	}
	return res, err
}

func (s *Service) resolveLocal(probe localTrackProbe) ResolveResult {
	ct := "audio/mp4"
	if probe.codec == "flac" {
		ct = "audio/flac"
	}
	quality := "high"
	if probe.codec == "alac" || probe.codec == "flac" {
		if probe.sampleRate > losslessMaxRate {
			quality = "hires"
		} else {
			quality = "lossless"
		}
	}
	tok := s.issueToken(&tokenEntry{
		localPath:   probe.path,
		contentType: ct,
	})
	return ResolveResult{
		Mode:           "local",
		Token:          tok,
		StreamURL:      "/api/v1/player/audio/" + tok,
		ContentType:    ct,
		Local:          true,
		Codec:          probe.codec,
		BitDepth:       probe.bitDepth,
		SampleRate:     probe.sampleRate,
		BitRate:        probe.bitrate,
		DurationMS:     probe.duration.Milliseconds(),
		Quality:        quality,
		LoudnessGainDB: probe.gainDB,
		LoudnessPeak:   probe.peak,
		HasLoudness:    probe.hasLoudness,
	}
}

// ServeAudio streams a resolved local audio file with full HTTP 206 byte-range support.
func (s *Service) ServeAudio(w http.ResponseWriter, r *http.Request, token string) {
	e, ok := s.lookupToken(token)
	if !ok || e.localPath == "" {
		http.Error(w, "stream token not found", http.StatusNotFound)
		return
	}
	f, err := os.Open(e.localPath)
	if err != nil {
		http.Error(w, "audio file unavailable", http.StatusNotFound)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "audio file unavailable", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", e.contentType)
	w.Header().Set("Cache-Control", "private, max-age=60")
	w.Header().Set("Accept-Ranges", "bytes")
	http.ServeContent(w, r, filepath.Base(e.localPath), st.ModTime(), f)
}

// ServeProxy is an optional emergency fallback for direct browser CDN fetches
// (for example when a browser network cannot reach Apple CDN directly). It only
// proxies URLs strictly allowlisted inside the issued playback token.
func (s *Service) ServeProxy(w http.ResponseWriter, r *http.Request, token string) {
	e, ok := s.lookupToken(token)
	if !ok || e.owner == nil || len(e.allowedURLs) == 0 {
		http.Error(w, "stream token not found", http.StatusNotFound)
		return
	}
	requested := strings.TrimSpace(r.URL.Query().Get("url"))
	trustedURL := ""
	if requested == "" {
		trustedURL = e.mediaURL
	} else {
		for _, candidate := range e.allowedURLs {
			if candidate == requested {
				trustedURL = candidate
				break
			}
		}
	}
	if trustedURL == "" {
		http.Error(w, "proxy url not allowed", http.StatusForbidden)
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if e.ownerCtx != nil {
		stop := context.AfterFunc(e.ownerCtx, cancel)
		defer stop()
	}

	upReq, err := http.NewRequestWithContext(ctx, http.MethodGet, trustedURL, nil)
	if err != nil {
		http.Error(w, "invalid target url", http.StatusBadRequest)
		return
	}
	if rng := r.Header.Get("Range"); rng != "" {
		upReq.Header.Set("Range", rng)
	}
	resp, err := e.owner.httpClient.Do(upReq)
	if err != nil {
		http.Error(w, "upstream media fetch failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// Lyrics returns parsed synced/plain lyrics for songID, checking local
// sidecars and embedded MP4 tags first before falling back to Apple Music.
func (s *Service) Lyrics(ctx context.Context, songID, language string) ([]lyrics.ResolvedLine, error) {
	songID = normalizeSongID(songID)
	if songID == "" {
		return nil, ErrInvalidSongID
	}
	var localPaths []string
	if s.cfg.Store != nil {
		if files, _, err := s.cfg.Store.CompletedPaths(ctx, []string{songID}); err == nil {
			localPaths = files[songID]
		}
	}
	var fallback func(context.Context, string) (string, error)
	if s.cfg.Pool != nil {
		if mgr := s.cfg.Pool.Manager(); mgr != nil {
			fallback = func(callCtx context.Context, id string) (string, error) {
				return mgr.Lyrics(callCtx, id, amcore.LyricsOptions{Language: language, Script: ampapi.DefaultLyricsScript})
			}
		}
	}
	lines := readLyrics(ctx, songID, localPaths, language, fallback)
	if lines == nil {
		lines = []lyrics.ResolvedLine{}
	}
	return lines, nil
}

// SongCredits resolves artist and album catalog links for songID.
func (s *Service) SongCredits(ctx context.Context, storefront, songID string) (SongCredits, error) {
	songID = normalizeSongID(songID)
	if songID == "" {
		return SongCredits{}, ErrInvalidSongID
	}
	if s.cfg.Song == nil {
		return SongCredits{}, nil
	}
	song, err := s.cfg.Song(ctx, storefront, songID)
	if err != nil {
		return SongCredits{}, err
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

// SongMotion looks up an animated artwork HLS video URL for songID.
func (s *Service) SongMotion(ctx context.Context, storefront, songID string) (string, error) {
	songID = normalizeSongID(songID)
	if songID == "" {
		return "", ErrInvalidSongID
	}
	if s.cfg.SongMotion == nil {
		return "", nil
	}
	return s.cfg.SongMotion(ctx, storefront, songID)
}

func classifyOnlineError(err error) error {
	if err == nil {
		return &ResolveError{Category: "play", Status: http.StatusBadGateway}
	}
	var re *ResolveError
	if errors.As(err, &re) {
		return re
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if isCandidateMissingErr(err) {
		return &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: err}
	}
	diag := playback.Diagnose(err)
	category := "play"
	status := http.StatusBadGateway
	switch diag.Code {
	case "account", "auth", "subscription", "session":
		category = "account"
		status = http.StatusForbidden
	case "quality", "unavailable":
		category = "quality"
		status = http.StatusNotAcceptable
	case "rate_limited", "rateLimited":
		category = "rateLimited"
		status = http.StatusTooManyRequests
	case "network", "timeout":
		category = "network"
		status = http.StatusServiceUnavailable
	default:
		if cat := amcore.ErrorCategory(err); cat == "auth" || cat == "subscription" {
			category = "account"
			status = http.StatusForbidden
		}
	}
	return &ResolveError{Category: category, Status: status, Err: err}
}

// StatusCode returns the HTTP status code associated with err.
func StatusCode(err error) int {
	var re *ResolveError
	if errors.As(err, &re) && re.Status > 0 {
		return re.Status
	}
	if errors.Is(err, ErrInvalidSongID) {
		return http.StatusBadRequest
	}
	if errors.Is(err, ErrTokenNotFound) {
		return http.StatusNotFound
	}
	if errors.Is(err, ErrProxyURLNotAllowed) {
		return http.StatusForbidden
	}
	return http.StatusInternalServerError
}

// Category returns the UI failure taxonomy category for err ("account", "quality", "network", "play").
func Category(err error) string {
	var re *ResolveError
	if errors.As(err, &re) && re.Category != "" {
		return re.Category
	}
	return "play"
}

// FormatInt64 formats an integer safely for HTTP headers.
func FormatInt64(v int64) string { return strconv.FormatInt(v, 10) }
