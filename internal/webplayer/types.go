package webplayer

import "errors"

// ErrInvalidSongID reports an empty or malformed song identifier.
var ErrInvalidSongID = errors.New("webplayer: invalid song id")

// ResolveError wraps a playback resolution failure with an HTTP status and a
// normalized category ("account", "quality", "network", "play") matching the
// desktop player's failure taxonomy.
type ResolveError struct {
	Category string
	Status   int
	Err      error
}

func (e *ResolveError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "webplayer: " + e.Category
}

func (e *ResolveError) Unwrap() error { return e.Err }

// ResolveRequest asks the server control plane to resolve a catalog song into a
// direct Apple CDN HLS manifest and FairPlay content keys.
type ResolveRequest struct {
	SongID  string `json:"song_id"`
	Slot    string `json:"slot,omitempty"`
	Level   string `json:"level,omitempty"`
	Policy  string `json:"policy,omitempty"`
	Atmos   string `json:"atmos,omitempty"`
	Ahead   bool   `json:"ahead,omitempty"`
	Refresh bool   `json:"refresh,omitempty"`
}

// StreamOption describes one concrete playable online audio rendition advertised
// by Apple Music for a song. Signed URLs are never exposed.
type StreamOption struct {
	Slot       string `json:"slot"`
	Codec      string `json:"codec"`
	BitDepth   int    `json:"bit_depth,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	BitRate    int    `json:"bitrate,omitempty"`
	Quality    string `json:"quality,omitempty"`
	AudioGroup string `json:"audio_group,omitempty"`
}

// ByteRange is an inclusive start offset and byte length within a media resource.
type ByteRange struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

// Segment describes one HLS media segment for direct client CDN fetching.
type Segment struct {
	URI        string `json:"uri,omitempty"` // omitted when identical to ResolveResult.MediaURL
	Offset     int64  `json:"offset,omitempty"`
	Length     int64  `json:"length,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	KeyURI     string `json:"key_uri,omitempty"`
}

// KeyMaterial carries a FairPlay AES-128-CBC content key and IV (base64-encoded
// 16-byte slices) aligned with the HLS media playlist's sample description order.
type KeyMaterial struct {
	URI string `json:"uri"`
	Key string `json:"key"`
	IV  string `json:"iv"`
}

// ResolveResult describes a direct Apple CDN playback stream resolved by the
// stateless control plane. Clients always fetch encrypted media bytes directly
// from Apple CDN and decrypt locally.
type ResolveResult struct {
	ContentType      string        `json:"content_type,omitempty"`
	Codec            string        `json:"codec"`
	BitDepth         int           `json:"bit_depth,omitempty"`
	SampleRate       int           `json:"sample_rate,omitempty"`
	BitRate          int           `json:"bitrate,omitempty"`
	DurationMS       int64         `json:"duration_ms,omitempty"`
	Quality          string        `json:"quality,omitempty"`
	RequestedQuality string        `json:"requested_quality,omitempty"`
	FallbackReason   string        `json:"fallback_reason,omitempty"`
	MediaURL         string        `json:"media_url,omitempty"`
	InitRange        *ByteRange    `json:"init_range,omitempty"`
	Segments         []Segment     `json:"segments,omitempty"`
	Keys             []KeyMaterial `json:"keys,omitempty"`
}

// VideoResolveRequest asks the server control plane to resolve a catalog music
// video into a direct Apple CDN Classic stream (URL + size + FairPlay Classic
// per-track keys) or an official preview URL.
type VideoResolveRequest struct {
	VideoID    string `json:"video_id"`
	Storefront string `json:"storefront,omitempty"`
	Quality    string `json:"quality,omitempty"` // "best", "1080p", "720p", "480p", "sd"
	Preview    bool   `json:"preview,omitempty"`
}

// VideoTrackKey carries a base64-encoded AES-128-CBC key and IV for one
// Classic MP4 track ("video", "audio", "subtitle").
type VideoTrackKey struct {
	Track string `json:"track"`
	Key   string `json:"key"`
	IV    string `json:"iv"`
}

// VideoResolveResult describes a direct Apple CDN video stream resolved by the
// stateless control plane. Clients fetch video bytes directly from Apple CDN
// and decrypt locally; the server never relays or serves video bytes.
type VideoResolveResult struct {
	Protocol   string          `json:"protocol"` // "classic" or "preview"
	Flavor     string          `json:"flavor,omitempty"`
	Quality    string          `json:"quality,omitempty"`
	Codec      string          `json:"codec,omitempty"`
	DurationMS int64           `json:"duration_ms,omitempty"`
	MediaURL   string          `json:"media_url"`
	FileSize   int64           `json:"file_size,omitempty"`
	Keys       []VideoTrackKey `json:"keys,omitempty"`
	PreviewURL string          `json:"preview_url,omitempty"`
	Available  []string        `json:"available,omitempty"`
}

// SongCredits carries clickable artist/album catalog links for Now Playing.
type SongCredits struct {
	ArtistID   string `json:"artist_id,omitempty"`
	AlbumID    string `json:"album_id,omitempty"`
	ArtistName string `json:"artist_name,omitempty"`
	AlbumName  string `json:"album_name,omitempty"`
}

// ActivityContainer identifies the Apple Music container a song is played from
// (album, playlist, station, or artist), aligned with MusicKit / Ringo
// play-activity reporting.
type ActivityContainer struct {
	Kind      string `json:"kind"`                 // "album", "playlist", "station", "artist"
	ID        string `json:"id,omitempty"`         // catalog ID or library ID (l.…, p.…)
	CatalogID string `json:"catalog_id,omitempty"` // paired catalog playlist ID for library playlists
	Version   string `json:"version,omitempty"`    // optional playlist versionHash
}

// ActivityEvent reports a discrete playback lifecycle event for Apple Music
// Listening History (only sent when the user has enabled it).
type ActivityEvent struct {
	Kind       string             `json:"kind"` // "start", "end", "seek"
	SongID     string             `json:"song_id"`
	PositionMS int64              `json:"position_ms"`
	FromMS     int64              `json:"from_ms,omitempty"`
	DurationMS int64              `json:"duration_ms,omitempty"`
	Resumed    bool               `json:"resumed,omitempty"`
	Reason     int                `json:"reason,omitempty"`
	Shuffle    bool               `json:"shuffle,omitempty"`
	Repeat     int                `json:"repeat,omitempty"`
	Container  *ActivityContainer `json:"container,omitempty"`
}
