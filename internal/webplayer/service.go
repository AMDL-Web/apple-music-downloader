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
	"amdl/internal/playerrpc"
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
	_ = s.RevokeActivity(s.ctx)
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

func normalizePolicyMode(raw string) playback.QualityMode {
	switch mode := playback.QualityMode(strings.ToLower(strings.TrimSpace(raw))); mode {
	case playback.Strict, playback.PreferStability:
		return mode
	default:
		return playback.PreferQuality
	}
}

// Resolve resolves an Apple Music catalog song into a direct Apple CDN HLS
// stream manifest and FairPlay keys for client-side fetching and decryption.
func (s *Service) Resolve(ctx context.Context, req playerrpc.ResolveRequest) (playerrpc.ResolveResult, error) {
	songID := normalizeSongID(req.SongID)
	if songID == "" {
		return playerrpc.ResolveResult{}, ErrInvalidSongID
	}

	owner, storefront, err := s.selectAccount(ctx, req.Account, req.Storefront)
	if err != nil {
		return playerrpc.ResolveResult{}, &ResolveError{Category: "account", Status: http.StatusServiceUnavailable, Err: err}
	}
	if owner == nil {
		return playerrpc.ResolveResult{}, &ResolveError{Category: "account", Status: http.StatusForbidden}
	}
	return s.resolveOnline(ctx, owner, storefront, songID, req)
}

// Lyrics returns parsed synced/plain lyrics for req.SongID, checking local
// sidecars first before falling back to Apple Music.
func (s *Service) Lyrics(ctx context.Context, req playerrpc.LyricsRequest) ([]lyrics.ResolvedLine, error) {
	songID := normalizeSongID(req.SongID)
	if songID == "" {
		return nil, ErrInvalidSongID
	}
	language := strings.TrimSpace(req.Language)
	var localPaths []string
	if s.cfg.Store != nil {
		if files, _, err := s.cfg.Store.CompletedPaths(ctx, []string{songID}); err == nil {
			localPaths = files[songID]
		}
	}
	var fallback func(context.Context, string) (string, error)
	if s.cfg.Pool != nil && ampapi.IsCatalogID(songID) {
		fallback = func(callCtx context.Context, id string) (string, error) {
			owner, _, err := s.selectAccount(callCtx, req.Account, req.Storefront)
			if err != nil || owner == nil {
				return "", err
			}
			ctx, cancel := context.WithCancel(callCtx)
			defer cancel()
			defer context.AfterFunc(owner.ctx, cancel)()
			return owner.binding.Lyrics(ctx, id, amcore.LyricsOptions{Language: language, Script: ampapi.DefaultLyricsScript})
		}
	}
	lines, err := lyrics.ReadPlayback(ctx, songID, localPaths, language, fallback)
	// Preserve the existing optional-lyrics response on catalog misses.
	if err != nil && ctx.Err() == nil && s.cfg.Logger != nil {
		s.cfg.Logger.Debug("player lyrics unavailable", "song", songID)
	}
	if lines == nil {
		lines = []lyrics.ResolvedLine{}
	}
	return lines, nil
}

// SongCredits resolves artist and album catalog links for songID.
func (s *Service) SongCredits(ctx context.Context, storefront, songID string) (playerrpc.SongCredits, error) {
	songID = normalizeSongID(songID)
	if songID == "" {
		return playerrpc.SongCredits{}, ErrInvalidSongID
	}
	if s.cfg.Song == nil {
		return playerrpc.SongCredits{}, nil
	}
	song, err := s.cfg.Song(ctx, storefront, songID)
	if err != nil {
		return playerrpc.SongCredits{}, err
	}
	artistID := song.ArtistID
	if !ampapi.IsCatalogID(artistID) {
		artistID = ampapi.ArtistIDFromURL(song.ArtistURL)
	}
	return playerrpc.SongCredits{
		ArtistID:      artistID,
		AlbumID:       song.AlbumID,
		ArtistName:    song.ArtistName,
		AlbumName:     song.AlbumName,
		ArtistCredits: song.ArtistCredits,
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
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &ResolveError{Category: "timeout", Status: http.StatusGatewayTimeout, Err: err}
	}
	if errors.Is(err, playback.ErrNoEnhancedHLS) {
		return &ResolveError{Category: "quality", Status: http.StatusNotAcceptable, Err: err}
	}
	diag := playback.Diagnose(err)
	category := "play"
	status := http.StatusBadGateway
	switch diag.Code {
	case "account", "auth", "subscription", "session", "signIn", "setup":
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
