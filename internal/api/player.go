package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/lyrics"

	"amdl/internal/webplayer"
)

// PlayerService backs the /api/v1/player/* routes for the Wasm browser console.
type PlayerService interface {
	Resolve(ctx context.Context, req webplayer.ResolveRequest) (webplayer.ResolveResult, error)
	ServeAudio(w http.ResponseWriter, r *http.Request, token string)
	Lyrics(ctx context.Context, songID, language string) ([]lyrics.ResolvedLine, error)
	SongCredits(ctx context.Context, storefront, songID string) (webplayer.SongCredits, error)
	SongMotion(ctx context.Context, storefront, songID string) (string, error)
	RecordActivity(e webplayer.ActivityEvent)
	RevokeActivity()
	CacheStatus() (webplayer.CacheStatus, error)
	SetCacheLimit(limitBytes int64) (webplayer.CacheStatus, error)
	ClearCache() (webplayer.CacheStatus, error)
}

func (s *Server) requirePlayer(w http.ResponseWriter) bool {
	if s.player == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "browser playback is not enabled on this server")
		return false
	}
	return true
}

func (s *Server) resolvePlayer(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	var req webplayer.ResolveRequest
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	res, err := s.player.Resolve(r.Context(), req)
	if err != nil {
		if errors.Is(err, webplayer.ErrInvalidSongID) {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id must be an Apple Music catalog id")
			return
		}
		var re *webplayer.ResolveError
		if errors.As(err, &re) {
			status := re.Status
			if status == 0 {
				status = http.StatusBadGateway
			}
			code := CodeUpstreamError
			switch re.Category {
			case "account":
				code = CodeAuthenticationFailed
			case "rateLimited":
				code = CodeUpstreamRateLimited
			case "quality", "unavailable":
				code = CodeFeatureUnavailable
			}
			writeErrorDetails(w, status, code, re.Category, map[string]any{"category": re.Category})
			return
		}
		writeErrorDetails(w, http.StatusBadGateway, CodeUpstreamError, "play", map[string]any{"category": "play"})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) playerAudio(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	token := strings.TrimSpace(r.PathValue("token"))
	if token == "" {
		writeError(w, http.StatusNotFound, CodeResourceNotFound, "audio stream not found")
		return
	}
	s.player.ServeAudio(w, r, token)
}

func (s *Server) playerLyrics(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	songID := r.PathValue("song_id")
	if !catalogIDPattern.MatchString(songID) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id must be an Apple Music catalog id (digits)")
		return
	}
	lang := strings.TrimSpace(r.URL.Query().Get("lang"))
	lines, err := s.player.Lyrics(r.Context(), songID, lang)
	if err != nil {
		writeError(w, http.StatusBadGateway, CodeUpstreamError, "failed to load lyrics")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Lines []lyrics.ResolvedLine `json:"lines"`
	}{Lines: lines})
}

func (s *Server) playerSongCredits(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	songID := r.PathValue("song_id")
	if !catalogIDPattern.MatchString(songID) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id must be an Apple Music catalog id (digits)")
		return
	}
	storefront, err := s.browseStorefront(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	credits, err := s.player.SongCredits(r.Context(), storefront, songID)
	if err != nil {
		writeError(w, http.StatusBadGateway, CodeUpstreamError, "failed to resolve song credits")
		return
	}
	writeJSON(w, http.StatusOK, credits)
}

func (s *Server) playerSongMotion(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	songID := r.PathValue("song_id")
	if !catalogIDPattern.MatchString(songID) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id must be an Apple Music catalog id (digits)")
		return
	}
	storefront, err := s.browseStorefront(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	master, err := s.player.SongMotion(r.Context(), storefront, songID)
	if err != nil {
		writeError(w, http.StatusBadGateway, CodeUpstreamError, "failed to resolve motion artwork")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		MotionArtworkURL string `json:"motion_artwork_url,omitempty"`
	}{MotionArtworkURL: master})
}

func (s *Server) recordPlayerActivity(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	var ev webplayer.ActivityEvent
	if !decodeJSONBody(w, r, &ev, true) {
		return
	}
	if !catalogIDPattern.MatchString(ev.SongID) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id must be an Apple Music catalog id (digits)")
		return
	}
	switch ev.Kind {
	case "start", "end", "seek":
	default:
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "kind must be start, end, or seek")
		return
	}
	s.player.RecordActivity(ev)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) revokePlayerActivity(w http.ResponseWriter, _ *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	s.player.RevokeActivity()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getPlayerCache(w http.ResponseWriter, _ *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	st, err := s.player.CacheStatus()
	if err != nil {
		writeError(w, http.StatusInternalServerError, CodeInternalError, "failed to inspect playback cache")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) updatePlayerCache(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	var req struct {
		LimitBytes int64 `json:"limit_bytes"`
	}
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	if req.LimitBytes < 0 {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "limit_bytes must be >= 0")
		return
	}
	st, err := s.player.SetCacheLimit(req.LimitBytes)
	if err != nil {
		writeError(w, http.StatusInternalServerError, CodeInternalError, "failed to update playback cache limit")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) clearPlayerCache(w http.ResponseWriter, _ *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	st, err := s.player.ClearCache()
	if err != nil {
		writeError(w, http.StatusInternalServerError, CodeInternalError, "failed to clear playback cache")
		return
	}
	writeJSON(w, http.StatusOK, st)
}
