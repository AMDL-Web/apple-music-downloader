package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"amdl/internal/playback"
)

// PlaybackService backs the optional /api/v1/playback routes. Nil leaves those
// routes returning 503 feature_unavailable.
type PlaybackService interface {
	Resolve(ctx context.Context, songID string, opts playback.ResolveOptions) (*playback.Stream, error)
	ServeAudio(w http.ResponseWriter, r *http.Request, songID string, opts playback.ResolveOptions) error
	Lyrics(ctx context.Context, songID, storefront, language string) (*playback.LyricsResponse, error)
}

func parsePlaybackOptions(r *http.Request) (playback.ResolveOptions, error) {
	q := r.URL.Query()
	opts := playback.ResolveOptions{
		Quality:    strings.TrimSpace(q.Get("quality")),
		Online:     true,
		Storefront: strings.ToLower(strings.TrimSpace(q.Get("storefront"))),
		Source:     strings.ToLower(strings.TrimSpace(q.Get("source"))),
	}
	if v := strings.TrimSpace(q.Get("online")); v != "" {
		switch strings.ToLower(v) {
		case "1", "true", "yes":
			opts.Online = true
		case "0", "false", "no":
			opts.Online = false
		default:
			return opts, errors.New("online must be true or false")
		}
	}
	if opts.Source != "" && opts.Source != "local" && opts.Source != "online" {
		return opts, errors.New("source must be local or online")
	}
	return opts, nil
}

func (s *Server) writePlaybackError(w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	var pe *playback.Error
	if errors.As(err, &pe) {
		switch pe.Kind {
		case playback.KindInvalid:
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, pe.Error())
		case playback.KindSignIn:
			writeError(w, http.StatusUnauthorized, CodeAuthenticationFailed, pe.Error())
		case playback.KindNotFound:
			writeError(w, http.StatusNotFound, CodeResourceNotFound, pe.Error())
		case playback.KindUnsupported:
			writeError(w, http.StatusUnprocessableEntity, CodeInvalidRequest, pe.Error())
		case playback.KindSetup:
			writeError(w, http.StatusServiceUnavailable, CodeWrapperUnavailable, pe.Error())
		default:
			writeError(w, http.StatusBadGateway, CodeUpstreamError, pe.Error())
		}
		return
	}
	writeError(w, http.StatusInternalServerError, CodeInternalError, err.Error())
}

func (s *Server) resolvePlayback(w http.ResponseWriter, r *http.Request) {
	if s.playback == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "playback is not enabled on this server")
		return
	}
	id := r.PathValue("song_id")
	if !catalogIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id must be an Apple Music catalog id (digits)")
		return
	}
	opts, err := parsePlaybackOptions(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	st, err := s.playback.Resolve(r.Context(), id, opts)
	if err != nil {
		s.writePlaybackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) streamPlaybackAudio(w http.ResponseWriter, r *http.Request) {
	if s.playback == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "playback is not enabled on this server")
		return
	}
	id := r.PathValue("song_id")
	if !catalogIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id must be an Apple Music catalog id (digits)")
		return
	}
	opts, err := parsePlaybackOptions(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	if err := s.playback.ServeAudio(w, r, id, opts); err != nil {
		s.writePlaybackError(w, err)
	}
}

func (s *Server) playbackLyrics(w http.ResponseWriter, r *http.Request) {
	if s.playback == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "playback is not enabled on this server")
		return
	}
	id := r.PathValue("song_id")
	if !catalogIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id must be an Apple Music catalog id (digits)")
		return
	}
	q := r.URL.Query()
	resp, err := s.playback.Lyrics(r.Context(), id, q.Get("storefront"), q.Get("lang"))
	if err != nil {
		s.writePlaybackError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
