// Package webplayer provides the stateless playback control plane for browser
// Wasm and remote desktop clients: Apple Music HLS manifest + FairPlay key
// resolution for direct client-to-CDN playback, lyrics, credits, motion
// artwork, and opt-in listening history. It never relays or serves audio bytes.
package webplayer

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/internal/db"
	"amdl/internal/wrapper"
)

// Config wires backend services into Service.
type Config struct {
	Store                *db.Store
	Pool                 *wrapper.Client
	Song                 func(context.Context, string, string) (ampapi.Song, error)
	SongMotion           func(context.Context, string, string) (string, error)
	MusicVideoPreview    func(context.Context, string, string) (string, error)
	EnhancedVideo        func(context.Context, VideoResolveRequest) (VideoResolveResult, error)
	ClassicDispatch      func(context.Context, string) (*amcore.ClassicDispatch, error)
	Hints                *playback.HintStore
	NewPlaybackTransport func() *cdnhttp.EdgeTransport
	Logger               *slog.Logger
}

// Service serves the stateless playback control plane over the HTTP API.
type Service struct {
	cfg     Config
	ctx     context.Context
	cancel  context.CancelFunc
	unsub   func()
	online  onlineSource
	video   videoCatalog
	histMu  sync.Mutex
	history *playHistory
}

// New creates a Service backed by cfg. Call Close on server shutdown.
func New(cfg Config) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		cfg:    cfg,
		ctx:    ctx,
		cancel: cancel,
	}
	if cfg.Pool != nil {
		s.unsub = cfg.Pool.AddPlaybackChangeHandler(s.recheckAccount)
	}
	return s
}

// Close releases active playback account bindings and listening-history workers.
func (s *Service) Close() {
	if s.unsub != nil {
		s.unsub()
	}
	s.cancel()
	s.video.clear()
	s.RevokeActivity()
	s.online.close()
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

// Resolve resolves an Apple Music catalog song into a direct Apple CDN HLS
// stream manifest and FairPlay keys for client-side fetching and decryption.
func (s *Service) Resolve(ctx context.Context, req ResolveRequest) (ResolveResult, error) {
	songID := normalizeSongID(req.SongID)
	if songID == "" {
		return ResolveResult{}, ErrInvalidSongID
	}

	owner, err := s.selectAccount()
	if err != nil {
		return ResolveResult{}, &ResolveError{Category: "account", Status: http.StatusServiceUnavailable, Err: err}
	}
	if owner == nil {
		return ResolveResult{}, &ResolveError{Category: "account", Status: http.StatusForbidden}
	}
	return s.resolveOnline(ctx, owner, songID, req)
}

// Lyrics returns parsed synced/plain lyrics for songID, checking local
// sidecars first before falling back to Apple Music.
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
		switch amcore.ErrorCategory(err) {
		case amcore.ErrorCategorySignIn, amcore.ErrorCategorySetup, "auth", "subscription":
			category = "account"
			status = http.StatusForbidden
		case amcore.ErrorCategoryUnavailable:
			category = "quality"
			status = http.StatusNotAcceptable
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
