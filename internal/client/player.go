package client

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/lyrics"
)

// PlayerResolveRequest asks the backend to resolve a catalog song for browser playback.
type PlayerResolveRequest struct {
	SongID        string `json:"song_id"`
	Level         string `json:"level,omitempty"`
	Policy        string `json:"policy,omitempty"`
	Atmos         string `json:"atmos,omitempty"`
	ALACSupported bool   `json:"alac_supported,omitempty"`
	Ahead         bool   `json:"ahead,omitempty"`
	Refresh       bool   `json:"refresh,omitempty"`
}

// PlayerResolveResponse carries the resolved stream URL and measured audio properties.
type PlayerResolveResponse struct {
	Token          string  `json:"token"`
	StreamURL      string  `json:"stream_url"`
	ContentType    string  `json:"content_type"`
	Local          bool    `json:"local"`
	Complete       bool    `json:"complete"`
	Codec          string  `json:"codec"`
	BitDepth       int     `json:"bit_depth,omitempty"`
	SampleRate     int     `json:"sample_rate,omitempty"`
	Bitrate        int     `json:"bitrate,omitempty"`
	DurationMS     int64   `json:"duration_ms,omitempty"`
	Quality        string  `json:"quality,omitempty"`
	Fallback       string  `json:"fallback,omitempty"`
	LoudnessGainDB float64 `json:"loudness_gain_db,omitempty"`
	LoudnessPeak   float64 `json:"loudness_peak,omitempty"`
	HasLoudness    bool    `json:"has_loudness,omitempty"`
}

// PlayerSongCredits holds resolved catalog links for a song.
type PlayerSongCredits struct {
	ArtistID   string `json:"artist_id,omitempty"`
	AlbumID    string `json:"album_id,omitempty"`
	ArtistName string `json:"artist_name,omitempty"`
	AlbumName  string `json:"album_name,omitempty"`
}

// PlayerActivityEvent is a discrete playback history event reported when opted in.
type PlayerActivityEvent struct {
	Kind       string `json:"kind"`
	SongID     string `json:"song_id"`
	PositionMS int64  `json:"position_ms,omitempty"`
	FromMS     int64  `json:"from_ms,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Reason     int    `json:"reason,omitempty"`
	Repeat     int    `json:"repeat,omitempty"`
	Shuffle    bool   `json:"shuffle,omitempty"`
	Resumed    bool   `json:"resumed,omitempty"`
}

// PlayerCacheStatus reports server-side playback cache usage and limit.
type PlayerCacheStatus struct {
	Bytes      int64 `json:"bytes"`
	LimitBytes int64 `json:"limit_bytes"`
}

// ResolvePlayer resolves a song into a browser-playable audio stream.
func (c *Client) ResolvePlayer(ctx context.Context, req PlayerResolveRequest) (PlayerResolveResponse, error) {
	var out PlayerResolveResponse
	err := c.do(ctx, http.MethodPost, "/api/v1/player/resolve", nil, req, &out, http.StatusOK)
	return out, err
}

// PlayerStreamURL turns a server-returned stream path (e.g. /api/v1/player/audio/<tok>)
// into a full URL against this client's base URL.
func (c *Client) PlayerStreamURL(streamPath string) string {
	if strings.HasPrefix(streamPath, "http://") || strings.HasPrefix(streamPath, "https://") {
		return streamPath
	}
	return c.url(streamPath, nil)
}

// PlayerLyrics fetches resolved timed/plain lyrics for songID.
func (c *Client) PlayerLyrics(ctx context.Context, songID, lang string) ([]lyrics.ResolvedLine, error) {
	var q url.Values
	if lang = strings.TrimSpace(lang); lang != "" {
		q = url.Values{"lang": {lang}}
	}
	var out struct {
		Lines []lyrics.ResolvedLine `json:"lines"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/player/songs/"+url.PathEscape(songID)+"/lyrics", q, nil, &out, http.StatusOK); err != nil {
		return nil, err
	}
	return out.Lines, nil
}

// PlayerSongCredits resolves artist and album catalog links for songID.
func (c *Client) PlayerSongCredits(ctx context.Context, storefront, songID string) (PlayerSongCredits, error) {
	var q url.Values
	if sf := strings.TrimSpace(storefront); sf != "" {
		q = url.Values{"storefront": {sf}}
	}
	var out PlayerSongCredits
	err := c.do(ctx, http.MethodGet, "/api/v1/player/songs/"+url.PathEscape(songID)+"/credits", q, nil, &out, http.StatusOK)
	return out, err
}

// PlayerSongMotion resolves the animated cover HLS master URL for songID.
func (c *Client) PlayerSongMotion(ctx context.Context, storefront, songID string) (string, error) {
	var q url.Values
	if sf := strings.TrimSpace(storefront); sf != "" {
		q = url.Values{"storefront": {sf}}
	}
	var out struct {
		MotionArtworkURL string `json:"motion_artwork_url"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/player/songs/"+url.PathEscape(songID)+"/motion", q, nil, &out, http.StatusOK); err != nil {
		return "", err
	}
	return out.MotionArtworkURL, nil
}

// RecordPlayerActivity reports a discrete opt-in listening history event.
func (c *Client) RecordPlayerActivity(ctx context.Context, ev PlayerActivityEvent) error {
	return c.do(ctx, http.MethodPost, "/api/v1/player/activity", nil, ev, nil, http.StatusNoContent)
}

// RevokePlayerActivity cancels any queued server-side listening history reports.
func (c *Client) RevokePlayerActivity(ctx context.Context) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/player/activity", nil, nil, nil, http.StatusNoContent)
}

// PlayerCache returns server-side playback cache usage and limit.
func (c *Client) PlayerCache(ctx context.Context) (PlayerCacheStatus, error) {
	var out PlayerCacheStatus
	err := c.do(ctx, http.MethodGet, "/api/v1/player/cache", nil, nil, &out, http.StatusOK)
	return out, err
}

// SetPlayerCacheLimit updates the server-side playback cache byte limit.
func (c *Client) SetPlayerCacheLimit(ctx context.Context, limitBytes int64) (PlayerCacheStatus, error) {
	var out PlayerCacheStatus
	body := struct {
		LimitBytes int64 `json:"limit_bytes"`
	}{LimitBytes: limitBytes}
	err := c.do(ctx, http.MethodPut, "/api/v1/player/cache", nil, body, &out, http.StatusOK)
	return out, err
}

// ClearPlayerCache clears the server-side playback cache without touching downloads.
func (c *Client) ClearPlayerCache(ctx context.Context) (PlayerCacheStatus, error) {
	var out PlayerCacheStatus
	err := c.do(ctx, http.MethodDelete, "/api/v1/player/cache", nil, nil, &out, http.StatusOK)
	return out, err
}
