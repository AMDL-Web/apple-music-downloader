package playerrpc

import (
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// ResolveRequest asks the server control plane to resolve a catalog song into a
// direct Apple CDN HLS manifest and FairPlay content keys.
type ResolveRequest struct {
	SongID     string `json:"song_id"`
	Account    string `json:"account,omitempty"`
	Storefront string `json:"storefront,omitempty"`
	Slot       string `json:"slot,omitempty"`
	Level      string `json:"level,omitempty"`
	Policy     string `json:"policy,omitempty"`
	Atmos      string `json:"atmos,omitempty"`
	Ahead      bool   `json:"ahead,omitempty"`
	Refresh    bool   `json:"refresh,omitempty"`
}

type SongRequest struct {
	SongID     string `json:"song_id"`
	Account    string `json:"account,omitempty"`
	Storefront string `json:"storefront,omitempty"`
}

type LyricsRequest struct {
	SongID     string `json:"song_id"`
	Account    string `json:"account,omitempty"`
	Storefront string `json:"storefront,omitempty"`
	Language   string `json:"lang,omitempty"`
	Ahead      bool   `json:"ahead,omitempty"`
}

type CatalogRequest struct {
	SongID     string `json:"song_id"`
	Storefront string `json:"storefront,omitempty"`
}

// ByteRange is an inclusive start offset and byte length within a media resource.
type ByteRange struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

// Segment describes one HLS media segment for direct client CDN fetching.
type Segment struct {
	URI             string  `json:"uri,omitempty"` // omitted when identical to ResolveResult.MediaURL
	Offset          int64   `json:"offset,omitempty"`
	Length          int64   `json:"length,omitempty"`
	DurationMS      int64   `json:"duration_ms"`
	DurationSeconds float64 `json:"duration_seconds,omitempty"` // unrounded EXTINF for cumulative seek offsets
	KeyURI          string  `json:"key_uri,omitempty"`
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
	DurationSeconds  float64       `json:"duration_seconds,omitempty"` // unrounded EXTINF total so refragmented mdhd avoids ms-rounding drift
	Quality          string        `json:"quality,omitempty"`
	RequestedQuality string        `json:"requested_quality,omitempty"`
	FallbackReason   string        `json:"fallback_reason,omitempty"`
	MediaURL         string        `json:"media_url,omitempty"`
	Direct           bool          `json:"direct,omitempty"`
	InitRange        *ByteRange    `json:"init_range,omitempty"`
	Segments         []Segment     `json:"segments,omitempty"`
	Keys             []KeyMaterial `json:"keys,omitempty"`
}

// VideoResolveRequest asks the server control plane to resolve a catalog music
// video into a direct Apple CDN enhanced HLS, Classic MP4, or preview plan.
type VideoResolveRequest struct {
	VideoID      string `json:"video_id"`
	Account      string `json:"account,omitempty"`
	Storefront   string `json:"storefront,omitempty"`
	Quality      string `json:"quality,omitempty"`
	StreamID     string `json:"stream_id,omitempty"`
	AudioGroup   string `json:"audio_group,omitempty"`
	Preview      bool   `json:"preview,omitempty"`
	Enhanced     bool   `json:"enhanced,omitempty"`
	AVCOnly      bool   `json:"avc_only,omitempty"`
	AACOnly      bool   `json:"aac_only,omitempty"`
	DiscoverOnly bool   `json:"discover_only,omitempty"`
	Refresh      bool   `json:"refresh,omitempty"`
}

// VideoClassicKey carries a single Classic MP4 track decryption key.
type VideoClassicKey struct {
	Track string `json:"track"`
	Key   string `json:"key"`
	IV    string `json:"iv"`
}

// VideoPiece describes one HLS init map or media segment for direct CDN fetch.
type VideoPiece struct {
	URL      string     `json:"url"`
	Range    *ByteRange `json:"range,omitempty"`
	Duration float64    `json:"duration,omitempty"`
}

// VideoTrack is a snapshot of one selected HLS video or audio rendition.
type VideoTrack struct {
	Codec    string       `json:"codec"`
	Key      []byte       `json:"key,omitempty"`
	IV       []byte       `json:"iv,omitempty"`
	Init     VideoPiece   `json:"init"`
	Segments []VideoPiece `json:"segments"`
}

// VideoPlan pairs the selected video and audio HLS renditions.
type VideoPlan struct {
	Video     VideoTrack `json:"video"`
	Audio     VideoTrack `json:"audio"`
	Bandwidth int        `json:"bandwidth"`
}

// VideoStreamOption describes one raw playable stream available for a music
// video (local file, raw HLS master variant, or raw Classic asset).
type VideoStreamOption struct {
	ID         string  `json:"id"`
	Protocol   string  `json:"protocol"`
	Label      string  `json:"label"`
	Quality    string  `json:"quality,omitempty"`
	Width      int     `json:"width,omitempty"`
	Height     int     `json:"height,omitempty"`
	FrameRate  float64 `json:"frame_rate,omitempty"`
	VideoCodec string  `json:"video_codec,omitempty"`
	AudioCodec string  `json:"audio_codec,omitempty"`
	VideoRange string  `json:"video_range,omitempty"`
	Bandwidth  int     `json:"bandwidth,omitempty"`
	HDCP       string  `json:"hdcp,omitempty"`
	AllowedCPC string  `json:"allowed_cpc,omitempty"`
	DRM        string  `json:"drm,omitempty"`
}

// VideoAudioOption describes one independent HLS audio rendition offered by a
// music video's master playlist (e.g. Dolby Atmos, Dolby Digital 5.1, Stereo AAC).
type VideoAudioOption struct {
	GroupID  string `json:"group_id"`
	Label    string `json:"label"`
	Spec     string `json:"spec,omitempty"`
	Codec    string `json:"codec,omitempty"`
	Channels string `json:"channels,omitempty"`
	Bitrate  int    `json:"bitrate,omitempty"`
}

// VideoSubtitleOption describes one subtitle or closed-caption track available
// for a music video (in-stream CEA-608 CC1, local clcp/tx3g, or external WebVTT).
type VideoSubtitleOption struct {
	ID       string `json:"id"`
	Language string `json:"language,omitempty"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // "cc", "clcp", "tx3g", "webvtt"
	Forced   bool   `json:"forced,omitempty"`
	URI      string `json:"uri,omitempty"`
}

// VideoResolveResult describes a resolved direct-CDN music video playback plan.
type VideoResolveResult struct {
	Protocol       string                `json:"protocol"`
	Flavor         string                `json:"flavor,omitempty"`
	Quality        string                `json:"quality,omitempty"`
	FallbackReason string                `json:"fallback_reason,omitempty"`
	StreamID       string                `json:"stream_id,omitempty"`
	AudioGroup     string                `json:"audio_group,omitempty"`
	Codec          string                `json:"codec,omitempty"`
	DurationMS     int64                 `json:"duration_ms,omitempty"`
	MediaURL       string                `json:"media_url,omitempty"`
	FileSize       int64                 `json:"file_size,omitempty"`
	Keys           []VideoClassicKey     `json:"keys,omitempty"`
	PreviewURL     string                `json:"preview_url,omitempty"`
	Available      []string              `json:"available,omitempty"`
	Streams        []VideoStreamOption   `json:"streams,omitempty"`
	AudioTracks    []VideoAudioOption    `json:"audio_tracks,omitempty"`
	Subtitles      []VideoSubtitleOption `json:"subtitles,omitempty"`
	HLS            *VideoPlan            `json:"hls,omitempty"`
	// Internal server-side cap for Classic fallback; never serialized over RPC.
	QualityLimit string `json:"-"`
}

// SongCredits carries clickable artist/album catalog links for Now Playing.
type SongCredits struct {
	ArtistID      string                `json:"artist_id,omitempty"`
	AlbumID       string                `json:"album_id,omitempty"`
	ArtistName    string                `json:"artist_name,omitempty"`
	AlbumName     string                `json:"album_name,omitempty"`
	ArtistCredits []ampapi.ArtistCredit `json:"artist_credits,omitempty"`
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
	Account    string             `json:"account,omitempty"`
	Storefront string             `json:"storefront,omitempty"`
	PositionMS int64              `json:"position_ms"`
	FromMS     int64              `json:"from_ms,omitempty"`
	DurationMS int64              `json:"duration_ms,omitempty"`
	Resumed    bool               `json:"resumed,omitempty"`
	Reason     int                `json:"reason,omitempty"`
	Shuffle    bool               `json:"shuffle,omitempty"`
	Repeat     int                `json:"repeat,omitempty"`
	Container  *ActivityContainer `json:"container,omitempty"`
}
