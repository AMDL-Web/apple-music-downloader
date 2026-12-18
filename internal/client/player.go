package client

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/lyrics"
)

// PlayerResolveRequest asks the backend control plane to resolve a catalog song
// into a direct Apple CDN HLS manifest and FairPlay keys.
type PlayerResolveRequest struct {
	SongID  string `json:"song_id"`
	Slot    string `json:"slot,omitempty"`
	Level   string `json:"level,omitempty"`
	Policy  string `json:"policy,omitempty"`
	Atmos   string `json:"atmos,omitempty"`
	Ahead   bool   `json:"ahead,omitempty"`
	Refresh bool   `json:"refresh,omitempty"`
}

// PlayerStreamOption describes one concrete playable online rendition for a song.
type PlayerStreamOption struct {
	Slot       string `json:"slot"`
	Codec      string `json:"codec"`
	BitDepth   int    `json:"bit_depth,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	BitRate    int    `json:"bitrate,omitempty"`
	Quality    string `json:"quality,omitempty"`
	AudioGroup string `json:"audio_group,omitempty"`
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

// PlayerResolveResponse carries a direct Apple CDN HLS manifest and FairPlay
// content keys resolved by the stateless server control plane.
type PlayerResolveResponse struct {
	ContentType      string              `json:"content_type,omitempty"`
	Codec            string              `json:"codec"`
	BitDepth         int                 `json:"bit_depth,omitempty"`
	SampleRate       int                 `json:"sample_rate,omitempty"`
	Bitrate          int                 `json:"bitrate,omitempty"`
	DurationMS       int64               `json:"duration_ms,omitempty"`
	Quality          string              `json:"quality,omitempty"`
	RequestedQuality string              `json:"requested_quality,omitempty"`
	FallbackReason   string              `json:"fallback_reason,omitempty"`
	MediaURL         string              `json:"media_url,omitempty"`
	InitRange        *PlayerByteRange    `json:"init_range,omitempty"`
	Segments         []PlayerSegment     `json:"segments,omitempty"`
	Keys             []PlayerKeyMaterial `json:"keys,omitempty"`
}

// PlayerVideoResolveRequest asks the backend control plane to resolve a
// catalog music video into a direct Apple CDN Classic stream or preview URL.
type PlayerVideoResolveRequest struct {
	VideoID    string `json:"video_id"`
	Storefront string `json:"storefront,omitempty"`
	Quality    string `json:"quality,omitempty"`
	Preview    bool   `json:"preview,omitempty"`
}

// PlayerVideoTrackKey carries a base64-encoded FairPlay Classic AES-128-CBC
// key and IV for one MP4 track ("video", "audio", "subtitle").
type PlayerVideoTrackKey struct {
	Track string `json:"track"`
	Key   string `json:"key"`
	IV    string `json:"iv"`
}

// PlayerVideoResolveResponse carries a direct Apple CDN Classic video stream
// (or official preview URL) resolved by the stateless server control plane.
type PlayerVideoResolveResponse struct {
	Protocol   string                `json:"protocol"`
	Flavor     string                `json:"flavor,omitempty"`
	Quality    string                `json:"quality,omitempty"`
	Codec      string                `json:"codec,omitempty"`
	DurationMS int64                 `json:"duration_ms,omitempty"`
	MediaURL   string                `json:"media_url"`
	FileSize   int64                 `json:"file_size,omitempty"`
	Keys       []PlayerVideoTrackKey `json:"keys,omitempty"`
	PreviewURL string                `json:"preview_url,omitempty"`
	Available  []string              `json:"available,omitempty"`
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

// ResolvePlayerVideo resolves a catalog music video via the server control plane.
func (c *Client) ResolvePlayerVideo(ctx context.Context, req PlayerVideoResolveRequest) (PlayerVideoResolveResponse, error) {
	var out PlayerVideoResolveResponse
	err := c.do(ctx, http.MethodPost, "/api/v1/player/video/resolve", nil, req, &out, http.StatusOK)
	return out, err
}

// PlayerStreams fetches the concrete playable online streams for songID.
func (c *Client) PlayerStreams(ctx context.Context, songID string) ([]PlayerStreamOption, error) {
	var out struct {
		Streams []PlayerStreamOption `json:"streams"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/player/songs/"+url.PathEscape(songID)+"/streams", nil, nil, &out, http.StatusOK); err != nil {
		return nil, err
	}
	return out.Streams, nil
}

// BaseURL returns the normalized base URL configured for this client.
func (c *Client) BaseURL() string {
	return c.base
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
