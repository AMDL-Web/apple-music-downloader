package webplayer

import (
	"errors"
	"time"
)

// DefaultCacheLimitBytes is the default server-side playback cache budget (512 MiB),
// matching the desktop player's default streaming cache setting.
const DefaultCacheLimitBytes int64 = 512 << 20

// ResolveRequest asks the backend to prepare a track for browser playback.
type ResolveRequest struct {
	SongID        string `json:"song_id"`
	Level         string `json:"level,omitempty"`
	Policy        string `json:"policy,omitempty"`
	Atmos         string `json:"atmos,omitempty"`
	ALACSupported bool   `json:"alac_supported,omitempty"`
	Ahead         bool   `json:"ahead,omitempty"`
	Refresh       bool   `json:"refresh,omitempty"`
}

// ResolveResult describes the resolved audio stream and its measured metadata.
type ResolveResult struct {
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

// SongCredits holds resolved catalog links for a playing song.
type SongCredits struct {
	ArtistID   string `json:"artist_id,omitempty"`
	AlbumID    string `json:"album_id,omitempty"`
	ArtistName string `json:"artist_name,omitempty"`
	AlbumName  string `json:"album_name,omitempty"`
}

// ActivityEvent mirrors a discrete playback history event from the browser.
type ActivityEvent struct {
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

// CacheStatus reports server-side playback cache usage and configured limit.
type CacheStatus struct {
	Bytes      int64 `json:"bytes"`
	LimitBytes int64 `json:"limit_bytes"`
}

// ResolveError carries a closed playback failure category matching the desktop
// UI's failure vocabulary ("account", "quality", "network", "timeout",
// "unavailable", "rateLimited", "play").
type ResolveError struct {
	Category string
	Status   int
	Err      error
}

func (e *ResolveError) Error() string {
	if e.Err != nil {
		return e.Category + ": " + e.Err.Error()
	}
	return e.Category
}

func (e *ResolveError) Unwrap() error { return e.Err }

var ErrInvalidSongID = errors.New("invalid song id")

func durationToMS(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return d.Milliseconds()
}
