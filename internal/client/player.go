package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/lyrics"
)

// PlayerResolveRequest asks the backend control plane to resolve a catalog song
// for browser Wasm or remote desktop playback.
type PlayerResolveRequest struct {
	SongID       string `json:"song_id"`
	Level        string `json:"level,omitempty"`
	Policy       string `json:"policy,omitempty"`
	Atmos        string `json:"atmos,omitempty"`
	PreferRemote bool   `json:"prefer_remote,omitempty"`
	Ahead        bool   `json:"ahead,omitempty"`
	Refresh      bool   `json:"refresh,omitempty"`
}

// PlayerByteRange is an inclusive start offset and byte length within a media resource.
type PlayerByteRange struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

// PlayerSegment describes one HLS media segment for direct client CDN fetching.
type PlayerSegment struct {
	URI        string `json:"uri,omitempty"`
	Offset     int64  `json:"offset,omitempty"`
	Length     int64  `json:"length,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	KeyURI     string `json:"key_uri,omitempty"`
}

// PlayerKeyMaterial carries a FairPlay AES-128-CBC content key and IV (base64).
type PlayerKeyMaterial struct {
	URI string `json:"uri"`
	Key string `json:"key"`
	IV  string `json:"iv"`
}

// PlayerResolveResponse carries either a local file stream URL or a direct
// Apple CDN manifest + FairPlay content keys.
type PlayerResolveResponse struct {
	Mode             string              `json:"mode"`
	Token            string              `json:"token"`
	StreamURL        string              `json:"stream_url,omitempty"`
	ProxyURL         string              `json:"proxy_url,omitempty"`
	ContentType      string              `json:"content_type,omitempty"`
	Local            bool                `json:"local"`
	Codec            string              `json:"codec"`
	BitDepth         int                 `json:"bit_depth,omitempty"`
	SampleRate       int                 `json:"sample_rate,omitempty"`
	Bitrate          int                 `json:"bitrate,omitempty"`
	DurationMS       int64               `json:"duration_ms,omitempty"`
	Quality          string              `json:"quality,omitempty"`
	RequestedQuality string              `json:"requested_quality,omitempty"`
	FallbackReason   string              `json:"fallback_reason,omitempty"`
	LoudnessGainDB   float64             `json:"loudness_gain_db,omitempty"`
	LoudnessPeak     float64             `json:"loudness_peak,omitempty"`
	HasLoudness      bool                `json:"has_loudness,omitempty"`
	MediaURL         string              `json:"media_url,omitempty"`
	InitRange        *PlayerByteRange    `json:"init_range,omitempty"`
	Segments         []PlayerSegment     `json:"segments,omitempty"`
	Keys             []PlayerKeyMaterial `json:"keys,omitempty"`
}

// PlayerSongCredits holds resolved catalog links for a song.
type PlayerSongCredits struct {
	ArtistID   string `json:"artist_id,omitempty"`
	AlbumID    string `json:"album_id,omitempty"`
	ArtistName string `json:"artist_name,omitempty"`
	AlbumName  string `json:"album_name,omitempty"`
}

// PlayerActivityContainer identifies the Apple Music container a song is played
// from (album, playlist, station, or artist).
type PlayerActivityContainer struct {
	Kind      string `json:"kind"`
	ID        string `json:"id,omitempty"`
	CatalogID string `json:"catalog_id,omitempty"`
	Version   string `json:"version,omitempty"`
}

// PlayerActivityEvent is a discrete playback history event reported when opted in.
type PlayerActivityEvent struct {
	Kind       string                   `json:"kind"`
	SongID     string                   `json:"song_id"`
	PositionMS int64                    `json:"position_ms,omitempty"`
	FromMS     int64                    `json:"from_ms,omitempty"`
	DurationMS int64                    `json:"duration_ms,omitempty"`
	Reason     int                      `json:"reason,omitempty"`
	Repeat     int                      `json:"repeat,omitempty"`
	Shuffle    bool                     `json:"shuffle,omitempty"`
	Resumed    bool                     `json:"resumed,omitempty"`
	Container  *PlayerActivityContainer `json:"container,omitempty"`
}

// ResolvePlayer resolves a song via the server control plane.
func (c *Client) ResolvePlayer(ctx context.Context, req PlayerResolveRequest) (PlayerResolveResponse, error) {
	var out PlayerResolveResponse
	err := c.do(ctx, http.MethodPost, "/api/v1/player/resolve", nil, req, &out, http.StatusOK)
	return out, err
}

// BaseURL returns the normalized base URL configured for this client.
func (c *Client) BaseURL() string {
	return c.base
}

// FetchPlayerBytes reads a player audio or proxy endpoint using the client's
// underlying HTTP transport (including in-process browser transports), returning
// the response body, total resource length (when reported via Content-Range or
// Content-Length), and Content-Type.
func (c *Client) FetchPlayerBytes(ctx context.Context, rawURL, rangeHeader string) ([]byte, int64, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.PlayerStreamURL(rawURL), nil)
	if err != nil {
		return nil, 0, "", err
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	hc := c.stream
	if hc == nil {
		hc = c.api
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, 0, "", fmt.Errorf("http %d", resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, "", err
	}
	var total int64
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		if _, after, ok := strings.Cut(cr, "/"); ok {
			total, _ = strconv.ParseInt(strings.TrimSpace(after), 10, 64)
		}
	}
	if total <= 0 {
		if cl := resp.Header.Get("Content-Length"); cl != "" {
			total, _ = strconv.ParseInt(strings.TrimSpace(cl), 10, 64)
		}
	}
	if total <= 0 {
		total = int64(len(data))
	}
	return data, total, resp.Header.Get("Content-Type"), nil
}

// PlayerStreamURL turns a server-returned stream or proxy path into a full URL
// against this client's base URL.
func (c *Client) PlayerStreamURL(streamPath string) string {
	if strings.HasPrefix(streamPath, "http://") || strings.HasPrefix(streamPath, "https://") {
		return streamPath
	}
	return c.url(streamPath, nil)
}

// PlayerProxyURL builds the allowlisted fallback proxy URL for targetURL.
func (c *Client) PlayerProxyURL(proxyPath, targetURL string) string {
	base := c.PlayerStreamURL(proxyPath)
	if targetURL == "" {
		return base
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + "url=" + url.QueryEscape(targetURL)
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
