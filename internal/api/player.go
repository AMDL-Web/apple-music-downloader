package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/playback/stereo"
	"github.com/SyngUp/amcore-hiro-go/schedule"

	"amdl/internal/applemusic"
	"amdl/internal/logging"
	"amdl/internal/playerrpc"
	"amdl/internal/webplayer"
)

type playerCall func(*Server, context.Context, json.RawMessage) (any, error)
type invalidPlayerParams struct{ error }

// The outer decoder has already bounded the body and consumed exactly one
// value. Decode its params strictly against the selected method, not a union
// of all fields that any method might understand.
func bindPlayer[P, R any](calls map[string]playerCall, method playerrpc.Method[P, R], invoke func(*Server, context.Context, P) (R, error)) {
	calls[string(method)] = func(s *Server, ctx context.Context, raw json.RawMessage) (any, error) {
		var params P
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&params); err != nil {
			return nil, invalidPlayerParams{errors.New(describeJSONError(err))}
		}
		result, err := invoke(s, ctx, params)
		return playerrpc.Reply[R]{Method: string(method), Result: result}, err
	}
}

var playerCalls = newPlayerCalls()

func newPlayerCalls() map[string]playerCall {
	calls := make(map[string]playerCall)
	bindPlayer(calls, playerrpc.Resolve, func(s *Server, ctx context.Context, p playerrpc.ResolveRequest) (playerrpc.ResolveResult, error) {
		if !applemusic.IsPlayableSongID(p.SongID) {
			return playerrpc.ResolveResult{}, webplayer.ErrInvalidSongID
		}
		sf, err := normalizeOptionalStorefront(p.Storefront)
		if err != nil {
			return playerrpc.ResolveResult{}, invalidPlayerParams{err}
		}
		p.Account = strings.TrimSpace(p.Account)
		p.Storefront = sf
		return s.player.Resolve(playerRequestContext(ctx, p.Ahead), p)
	})
	bindPlayer(calls, playerrpc.ResolveVideo, func(s *Server, ctx context.Context, p playerrpc.VideoResolveRequest) (playerrpc.VideoResolveResult, error) {
		if !catalogIDPattern.MatchString(p.VideoID) {
			return playerrpc.VideoResolveResult{}, webplayer.ErrInvalidSongID
		}
		sf, err := normalizeOptionalStorefront(p.Storefront)
		if err != nil {
			return playerrpc.VideoResolveResult{}, invalidPlayerParams{err}
		}
		p.Account = strings.TrimSpace(p.Account)
		p.Storefront = sf
		p.Quality = strings.TrimSpace(p.Quality)
		return s.player.ResolveVideo(ctx, p)
	})
	bindPlayer(calls, playerrpc.Streams, func(s *Server, ctx context.Context, p playerrpc.SongRequest) ([]stereo.Stream, error) {
		if !applemusic.IsPlayableSongID(p.SongID) {
			return nil, webplayer.ErrInvalidSongID
		}
		sf, err := normalizeOptionalStorefront(p.Storefront)
		if err != nil {
			return nil, invalidPlayerParams{err}
		}
		p.Account = strings.TrimSpace(p.Account)
		p.Storefront = sf
		streams, err := s.player.Streams(ctx, p)
		if streams == nil {
			streams = []stereo.Stream{}
		}
		return streams, err
	})
	bindPlayer(calls, playerrpc.Lyrics, func(s *Server, ctx context.Context, p playerrpc.LyricsRequest) ([]lyrics.ResolvedLine, error) {
		if !applemusic.IsPlayableSongID(p.SongID) {
			return nil, webplayer.ErrInvalidSongID
		}
		sf, err := normalizeOptionalStorefront(p.Storefront)
		if err != nil {
			return nil, invalidPlayerParams{err}
		}
		p.Account = strings.TrimSpace(p.Account)
		p.Storefront = sf
		p.Language = strings.TrimSpace(p.Language)
		lines, err := s.player.Lyrics(playerRequestContext(ctx, p.Ahead), p)
		if lines == nil {
			lines = []lyrics.ResolvedLine{}
		}
		return lines, err
	})
	bindPlayer(calls, playerrpc.Credits, catalogCall(playerrpc.Service.SongCredits))
	bindPlayer(calls, playerrpc.Motion, catalogCall(playerrpc.Service.SongMotion))
	bindPlayer(calls, playerrpc.RecordActivity, func(s *Server, ctx context.Context, e playerrpc.ActivityEvent) (struct{}, error) {
		if err := validatePlayerActivity(&e); err != nil {
			return struct{}{}, invalidPlayerParams{err}
		}
		return struct{}{}, s.player.RecordActivity(ctx, e)
	})
	bindPlayer(calls, playerrpc.RevokeActivity, func(s *Server, ctx context.Context, _ struct{}) (struct{}, error) {
		return struct{}{}, s.player.RevokeActivity(ctx)
	})
	return calls
}

func catalogCall[R any](call func(playerrpc.Service, context.Context, string, string) (R, error)) func(*Server, context.Context, playerrpc.CatalogRequest) (R, error) {
	return func(s *Server, ctx context.Context, p playerrpc.CatalogRequest) (R, error) {
		var zero R
		if !catalogIDPattern.MatchString(p.SongID) {
			return zero, webplayer.ErrInvalidSongID
		}
		storefront, err := s.resolveStorefront(p.Storefront)
		if err != nil {
			return zero, invalidPlayerParams{err}
		}
		return call(s.player, ctx, storefront, p.SongID)
	}
}

func playerRequestContext(ctx context.Context, ahead bool) context.Context {
	if ahead {
		return schedule.WithPrefetch(ctx)
	}
	return ctx
}

func (s *Server) playerRPC(w http.ResponseWriter, r *http.Request) {
	if s.player == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "playback is not enabled on this server")
		return
	}
	var req playerrpc.Request[json.RawMessage]
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	call := playerCalls[req.Method]
	if call == nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "unknown player method")
		return
	}
	if len(req.Params) == 0 || req.Params[0] != '{' {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "params must be an object")
		return
	}
	started := time.Now()
	reply, err := call(s, r.Context(), req.Params)
	elapsed := time.Since(started)
	if err != nil {
		status, category := classifyPlayerRPCError(err)
		logging.FromContext(r.Context(), s.logger).Debug("player rpc failed",
			"rpc_method", req.Method,
			"duration_ms", elapsed.Milliseconds(),
			"status", status,
			"category", category,
			"error", playback.RedactURLs(err),
		)
		writePlayerError(w, err)
		return
	}
	if req.Method == string(playerrpc.Resolve) || elapsed >= time.Second {
		attrs := []any{
			"rpc_method", req.Method,
			"duration_ms", elapsed.Milliseconds(),
			"status", http.StatusOK,
		}
		if rr, ok := reply.(playerrpc.Reply[playerrpc.ResolveResult]); ok {
			res := rr.Result
			attrs = append(attrs,
				"quality", res.Quality,
				"requested_quality", res.RequestedQuality,
				"fallback", res.FallbackReason,
				"codec", res.Codec,
				"sample_rate", res.SampleRate,
				"bit_depth", res.BitDepth,
				"bitrate", res.BitRate,
				"segments", len(res.Segments),
			)
		}
		logging.FromContext(r.Context(), s.logger).Debug("player rpc", attrs...)
	}
	writeJSON(w, http.StatusOK, reply)
}

func classifyPlayerRPCError(err error) (int, string) {
	var invalid invalidPlayerParams
	if errors.As(err, &invalid) {
		return http.StatusBadRequest, "invalid_request"
	}
	if errors.Is(err, webplayer.ErrInvalidSongID) {
		return http.StatusBadRequest, "invalid_song_id"
	}
	status, category := http.StatusBadGateway, "play"
	var re *webplayer.ResolveError
	if errors.As(err, &re) {
		category = re.Category
		if re.Status != 0 {
			status = re.Status
		}
	}
	return status, category
}

func writePlayerError(w http.ResponseWriter, err error) {
	var invalid invalidPlayerParams
	if errors.As(err, &invalid) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, invalid.Error())
		return
	}
	if errors.Is(err, webplayer.ErrInvalidSongID) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "song_id must be an Apple Music catalog or library song id")
		return
	}
	status, category := http.StatusBadGateway, "play"
	var re *webplayer.ResolveError
	if errors.As(err, &re) {
		category = re.Category
		if re.Status != 0 {
			status = re.Status
		}
	}
	code := CodeUpstreamError
	switch category {
	case "account":
		code = CodeAuthenticationFailed
	case "rateLimited":
		code = CodeUpstreamRateLimited
	case "timeout":
		code = CodeUpstreamTimeout
	case "quality", "unavailable":
		code = CodeFeatureUnavailable
	}
	writeErrorDetails(w, status, code, category, map[string]any{"category": category})
}

func normalizeOptionalStorefront(raw string) (string, error) {
	sf := strings.ToLower(strings.TrimSpace(raw))
	if sf == "" {
		return "", nil
	}
	if !applemusic.ValidStorefront(sf) {
		return "", fmt.Errorf("storefront must be a two-letter Apple Music storefront code such as us or jp, got %q", sf)
	}
	return sf, nil
}

func validatePlayerActivity(e *playerrpc.ActivityEvent) error {
	if !catalogIDPattern.MatchString(e.SongID) {
		return errors.New("song_id must be an Apple Music catalog id (digits)")
	}
	sf, err := normalizeOptionalStorefront(e.Storefront)
	if err != nil {
		return err
	}
	e.Account = strings.TrimSpace(e.Account)
	e.Storefront = sf
	switch e.Kind {
	case "start", "end", "seek":
	default:
		return errors.New("kind must be start, end, or seek")
	}
	if c := e.Container; c != nil {
		c.Kind = strings.TrimSpace(c.Kind)
		c.ID = strings.TrimSpace(c.ID)
		c.CatalogID = strings.TrimSpace(c.CatalogID)
		c.Version = strings.TrimSpace(c.Version)
		switch c.Kind {
		case "":
			e.Container = nil
		case "album", "playlist", "station", "artist":
		default:
			return errors.New("container.kind must be album, playlist, station, or artist")
		}
	}
	return nil
}
