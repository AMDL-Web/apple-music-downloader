package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/lyrics"

	"amdl/internal/webplayer"
)

// PlayerService backs the /api/v1/player/* stateless control-plane routes for
// Wasm and remote desktop playback.
type PlayerService interface {
	Resolve(ctx context.Context, req webplayer.ResolveRequest) (webplayer.ResolveResult, error)
	ResolveVideo(ctx context.Context, req webplayer.VideoResolveRequest) (webplayer.VideoResolveResult, error)
	Streams(ctx context.Context, songID string) ([]webplayer.StreamOption, error)
	Lyrics(ctx context.Context, songID, language string) ([]lyrics.ResolvedLine, error)
	SongCredits(ctx context.Context, storefront, songID string) (webplayer.SongCredits, error)
	SongMotion(ctx context.Context, storefront, songID string) (string, error)
	RecordActivity(e webplayer.ActivityEvent)
	RevokeActivity()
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
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) resolvePlayerVideo(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	var req webplayer.VideoResolveRequest
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	res, err := s.player.ResolveVideo(r.Context(), req)
	if err != nil {
		if errors.Is(err, webplayer.ErrInvalidSongID) {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "video_id must be an Apple Music catalog id")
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

func (s *Server) playerStreams(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlayer(w) {
		return
	}
	songID := r.PathValue("song_id")
	if !catalogIDPattern.MatchString(songID) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id must be an Apple Music catalog id (digits)")
		return
	}
	streams, err := s.player.Streams(r.Context(), songID)
	if err != nil {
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
	if streams == nil {
		streams = []webplayer.StreamOption{}
	}
	writeJSON(w, http.StatusOK, struct {
		Streams []webplayer.StreamOption `json:"streams"`
	}{Streams: streams})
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
	if ev.Container != nil {
		ev.Container.Kind = strings.TrimSpace(ev.Container.Kind)
		ev.Container.ID = strings.TrimSpace(ev.Container.ID)
		ev.Container.CatalogID = strings.TrimSpace(ev.Container.CatalogID)
		ev.Container.Version = strings.TrimSpace(ev.Container.Version)
		switch ev.Container.Kind {
		case "":
			ev.Container = nil
		case "album", "playlist", "station", "artist":
		default:
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "container.kind must be album, playlist, station, or artist")
			return
		}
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
