// Package player implements unified local playback for the AMDL desktop app.
// Playback resolves tracks in three tiers without coupling to the UI's active
// server view:
//
//  1. Local disk file (zero network, offline-capable) when the track is
//     already downloaded on this machine in a directly playable codec.
//  2. Direct Apple CDN streaming via amcore-go (playback + amhelper + player),
//     fetching only compact ~81 B FairPlay keys from the node's root / wrapper
//     endpoints — zero audio bytes traverse the remote NAS.
//  3. Fallback HTTP Range streaming from the remote AMDL server's
//     /api/v1/library/{kind}/{id}/tracks/{song_id}/audio endpoint when a
//     downloaded track is unavailable in Apple's catalog.
package player

import "time"

// SourceKind describes where the active track's audio bytes come from.
type SourceKind string

const (
	SourceNone       SourceKind = ""
	SourceLocalFile  SourceKind = "local_file"
	SourceStream     SourceKind = "stream"
	SourceRemoteFile SourceKind = "remote_file"
)

// Track describes one playable item in the desktop playback queue.
type Track struct {
	SongID     string
	Name       string
	Artist     string
	Album      string
	ArtworkURL string
	Duration   time.Duration
	Storefront string
	// LocalPath is an already-downloaded file on this computer, when known.
	LocalPath string
	// LocalCodec is the codec of LocalPath (e.g. "alac", "aac", "ec3").
	LocalCodec string
	// WrapperBase is the root URL of the AMDL / wrapper node used for Tier-2
	// key resolution (e.g. "http://nas:18080" or the local loopback backend).
	WrapperBase string
	// FallbackAudioURL is the Tier-3 remote server audio Range URL, when the
	// track is already downloaded on a remote AMDL server.
	FallbackAudioURL string
	// NodeLabel is the human-friendly label of the node this track originated
	// from (e.g. "This computer" or "nas:18080").
	NodeLabel string
}

// Snapshot is an immutable UI-thread view of current playback state.
type Snapshot struct {
	Track      *Track
	QueueLen   int
	QueueIndex int
	Playing    bool
	Loading    bool
	Buffering  bool
	Position   time.Duration
	Duration   time.Duration
	Volume     float64
	Source     SourceKind
	Codec      string
	SampleRate int
	BitDepth   int
	Error      string
}

// HasTrack reports whether a track is loaded in the player.
func (s Snapshot) HasTrack() bool { return s.Track != nil }

// Options configures a new Player.
type Options struct {
	// Post schedules fn on the UI thread and redraws.
	Post func(func())
	// CacheDir stores cached streams and FairPlay keys; empty disables disk cache.
	CacheDir string
	// Quality is the preferred streaming quality level ("hires", "lossless",
	// "high", "efficient"). Empty defaults to "lossless".
	Quality string
}

// PlayableLocalCodec reports whether codec is directly playable by
// amcore-go/player without needing stream re-resolution (ALAC, AAC-LC, HE-AAC).
func PlayableLocalCodec(codec string) bool {
	switch codec {
	case "", "alac", "aac", "aac-lc", "aac-binaural", "aac-downmix", "he-aac", "flac":
		return true
	default:
		return false
	}
}
