package webplayer

import "errors"

var (
	// ErrInvalidSongID reports an empty or malformed song identifier.
	ErrInvalidSongID = errors.New("webplayer: invalid song id")
	// ErrTokenNotFound reports an unknown or expired playback token.
	ErrTokenNotFound = errors.New("webplayer: stream token not found")
	// ErrProxyURLNotAllowed reports a fallback proxy URL outside the token allowlist.
	ErrProxyURLNotAllowed = errors.New("webplayer: proxy url not allowed for token")
)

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

// ResolveRequest asks the server control plane to resolve a song into either a
// local file stream or a direct Apple CDN manifest with FairPlay content keys.
type ResolveRequest struct {
	SongID       string `json:"song_id"`
	Level        string `json:"level,omitempty"`
	Policy       string `json:"policy,omitempty"`
	Atmos        string `json:"atmos,omitempty"`
	PreferRemote bool   `json:"prefer_remote,omitempty"`
	Ahead        bool   `json:"ahead,omitempty"`
	Refresh      bool   `json:"refresh,omitempty"`
}

// ByteRange is an inclusive start offset and byte length within a media resource.
type ByteRange struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

// Segment describes one HLS media segment for direct browser fetching.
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

// ResolveResult describes a resolved playback target for the browser Wasm player.
type ResolveResult struct {
	Mode             string        `json:"mode"` // "local" or "direct"
	Token            string        `json:"token"`
	StreamURL        string        `json:"stream_url,omitempty"`
	ProxyURL         string        `json:"proxy_url,omitempty"`
	ContentType      string        `json:"content_type,omitempty"`
	Local            bool          `json:"local"`
	Codec            string        `json:"codec"`
	BitDepth         int           `json:"bit_depth,omitempty"`
	SampleRate       int           `json:"sample_rate,omitempty"`
	BitRate          int           `json:"bitrate,omitempty"`
	DurationMS       int64         `json:"duration_ms,omitempty"`
	Quality          string        `json:"quality,omitempty"`
	RequestedQuality string        `json:"requested_quality,omitempty"`
	FallbackReason   string        `json:"fallback_reason,omitempty"`
	LoudnessGainDB   float64       `json:"loudness_gain_db,omitempty"`
	LoudnessPeak     float64       `json:"loudness_peak,omitempty"`
	HasLoudness      bool          `json:"has_loudness,omitempty"`
	MediaURL         string        `json:"media_url,omitempty"`
	InitRange        *ByteRange    `json:"init_range,omitempty"`
	Segments         []Segment     `json:"segments,omitempty"`
	Keys             []KeyMaterial `json:"keys,omitempty"`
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
