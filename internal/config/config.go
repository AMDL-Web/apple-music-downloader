package config

import (
	"runtime"
	"slices"
	"strings"
	"time"
)

// Config is the whole service configuration, one field per top-level section
// of config.yaml.
type Config struct {
	Server   ServerConfig   `yaml:"server" json:"server"`
	Database DatabaseConfig `yaml:"database" json:"database"`
	Logging  LoggingConfig  `yaml:"logging" json:"logging"`
	Wrapper  WrapperConfig  `yaml:"wrapper" json:"wrapper"`
	Catalog  CatalogConfig  `yaml:"catalog" json:"catalog"`
	Download DownloadConfig `yaml:"download" json:"download"`
	Simulate SimulateConfig `yaml:"simulate" json:"simulate"`
	// LibrarySync is last so adding it left every existing section's position
	// in the generated config.yaml unchanged.
	LibrarySync LibrarySyncConfig `yaml:"library_sync" json:"library_sync"`
	// AppleLibrary follows LibrarySync for the same reason.
	AppleLibrary AppleLibraryConfig `yaml:"apple_library" json:"apple_library"`
}

// Clone returns a deep copy of c so callers can mutate slice fields (for
// example during JSON unmarshaling) without aliasing another snapshot's
// backing arrays.
func (c Config) Clone() Config {
	c.Download.QualityPriority = slices.Clone(c.Download.QualityPriority)
	c.Download.DisabledTags = slices.Clone(c.Download.DisabledTags)
	c.Download.MotionCoverFiles = slices.Clone(c.Download.MotionCoverFiles)
	c.Download.LyricsFiles = slices.Clone(c.Download.LyricsFiles)
	c.Download.LyricsExtras = slices.Clone(c.Download.LyricsExtras)
	c.Download.MusicVideoSubtitleFiles = slices.Clone(c.Download.MusicVideoSubtitleFiles)
	return c
}

// AppleLibraryConfig schedules the sync that keeps a local copy of the
// signed-in user's Apple Music account library (internal/applelibrary). Both
// keys are runtime keys: the sync loop reads them every tick. 0 turns that
// schedule off; POST /api/v1/apple-library/sync still runs a sync.
type AppleLibraryConfig struct {
	// SyncIntervalMinutes is the period of the incremental sync (newest
	// additions, the playlist list, totals).
	SyncIntervalMinutes int `yaml:"sync_interval_minutes" json:"sync_interval_minutes"`
	// FullSyncHours is the period of the full reconciliation (every page of
	// every kind; catches removals and metadata changes).
	FullSyncHours int `yaml:"full_sync_hours" json:"full_sync_hours"`
}

// LibrarySyncConfig controls the Apple Music library watcher: it polls the
// signed-in library for newly added songs and submits their albums as ordinary
// download jobs, so a song added on a phone lands here without a manual submit.
//
// Both fields are runtime-mutable — the poller re-reads them each tick, so
// flipping Enabled or changing the interval takes effect without a restart, and
// disabling it stops the polling rather than merely dropping the results.
//
// It needs the account's media-user-token, which amdl gets from the wrapper
// (internal/usertoken): a personal library is not readable with the
// web-player token alone. Without one the watcher stays idle and says so
// once per change instead of failing every tick.
type LibrarySyncConfig struct {
	Enabled         bool `yaml:"enabled" json:"enabled"`
	IntervalMinutes int  `yaml:"interval_minutes" json:"interval_minutes"`
}

// Interval returns the poll period. Values <= 0 fall back to 15 minutes;
// Validate rejects them, so the fallback only guards a hand-built Config.
func (c LibrarySyncConfig) Interval() time.Duration {
	if c.IntervalMinutes <= 0 {
		return 15 * time.Minute
	}
	return time.Duration(c.IntervalMinutes) * time.Minute
}

// ServerConfig is the HTTP listener section.
type ServerConfig struct {
	Listen string `yaml:"listen" json:"listen"`
}

// DatabaseConfig locates the SQLite database file.
type DatabaseConfig struct {
	Path string `yaml:"path" json:"path"`
}

// LoggingConfig controls the process-wide structured logger, which writes
// text lines to stdout (Console) and keeps the newest BufferSize records in
// memory for the log API. Console and BufferSize are restart keys; Level and
// AccessLog are runtime keys.
type LoggingConfig struct {
	Level      string `yaml:"level" json:"level"`
	Console    bool   `yaml:"console" json:"console"`
	AccessLog  bool   `yaml:"access_log" json:"access_log"`
	BufferSize int    `yaml:"buffer_size" json:"buffer_size"`
}

// WrapperConfig configures an optional decrypt-only remote wrapper backend
// (SyngUp/wrapper wrapper-lite, multi-region relays, or AMDL-Web/native-lite).
// When Enabled is true and Address is non-empty, ready local Hiro accounts
// serve their own storefronts first, and storefronts covered only by the
// remote wrapper route directly to it. Setting Enabled to false pauses remote
// decryption while preserving Address and Token. Empty Address runs purely
// in-process. All fields are runtime-mutable and take effect immediately
// without a server restart.
type WrapperConfig struct {
	// Enabled toggles whether the configured remote wrapper is active.
	// Defaults to true so any configured Address works immediately while
	// allowing users to pause remote decryption without clearing Address/Token.
	Enabled bool `yaml:"enabled" json:"enabled"`
	// Address is the remote wrapper base URL ("http://..." or "https://...").
	// Embedded URL userinfo (such as "https://<key>@wrapper.example.com") is supported
	// and automatically extracted into Bearer auth. Empty disables remote use.
	Address string `yaml:"address" json:"address"`
	// Token is an optional Bearer API key sent on every remote wrapper request.
	Token string `yaml:"token" json:"token"`
	// TimeoutSeconds bounds one remote wrapper HTTP request (defaults to 30).
	TimeoutSeconds int `yaml:"timeout_seconds" json:"timeout_seconds"`
	// MaxRequestsPerSecond caps total outgoing HTTP requests per second across
	// all endpoints of the remote decryption backend (0 disables rate limiting;
	// defaults to 5). Runtime-mutable; applies in place without restarting.
	MaxRequestsPerSecond int `yaml:"max_requests_per_second" json:"max_requests_per_second"`
}

// Timeout bounds one remote wrapper HTTP request; values <= 0 fall back to 30s.
func (c WrapperConfig) Timeout() time.Duration {
	if c.TimeoutSeconds <= 0 {
		return 30 * time.Second
	}
	return time.Duration(c.TimeoutSeconds) * time.Second
}

// CatalogConfig controls Apple Music catalog access: storefront and language,
// the shared Apple request limit, the web-player token lifetime, and the
// runtime-mutable catalog behavior keys.
type CatalogConfig struct {
	DefaultStorefront string `yaml:"default_storefront" json:"default_storefront"`
	// Language overrides Apple Music's catalog and lyrics-translation language
	// tag (the "l" / "l[lyrics]" query parameter). Empty (the default) follows
	// each storefront's default language.
	Language            string `yaml:"language" json:"language"`
	MaxParallelRequests int    `yaml:"max_parallel_requests" json:"max_parallel_requests"`
	TokenCacheTTLHours  int    `yaml:"token_cache_ttl_hours" json:"token_cache_ttl_hours"`
	AlbumTrackURLMode   string `yaml:"album_track_url_mode" json:"album_track_url_mode"`
	// MotionArtworkEnabled controls the out-of-band animated-cover lookup. It
	// is the only feature that talks to amp-api purely for decoration, and it
	// costs one undocumented-endpoint request plus a scraped web-player token
	// per album, so an install that never renders animated covers can switch
	// the traffic off entirely. Off simply means jobs carry no motion artwork
	// fields, which clients already have to handle — an album without an
	// animated cover looks the same.
	MotionArtworkEnabled bool `yaml:"motion_artwork_enabled" json:"motion_artwork_enabled"`
	// Proxy routes Apple Music control-plane HTTP requests (catalog, amp-api,
	// artwork, and in-process native playback/key/account requests to
	// play/buy/init.itunes.apple.com) through an HTTP, HTTPS, SOCKS5, or SOCKS5h
	// proxy such as a local Cloudflare WARP proxy (for example
	// "socks5://127.0.0.1:40000" or "socks5://warp:1080"). Media CDN transfers
	// are not affected. Empty uses the process environment proxy settings (or
	// direct connections when none are set).
	Proxy string `yaml:"proxy" json:"proxy"`
}

// TokenTTL is the validity window of the scraped web-player bearer token;
// values <= 0 fall back to 12 hours.
func (c CatalogConfig) TokenTTL() time.Duration {
	if c.TokenCacheTTLHours <= 0 {
		return 12 * time.Hour
	}
	return time.Duration(c.TokenCacheTTLHours) * time.Hour
}

// DownloadConfig controls the download pipeline: codec choice, retries, the
// process-wide pools, output paths and post-processing.
type DownloadConfig struct {
	QualityPriority      []string `yaml:"quality_priority" json:"quality_priority"`
	CodecAlternative     bool     `yaml:"codec_alternative" json:"codec_alternative"`
	MaxRunningJobs       int      `yaml:"max_running_jobs" json:"max_running_jobs"`
	MaxParallelDownloads int      `yaml:"max_parallel_downloads" json:"max_parallel_downloads"`
	MaxAttempts          int      `yaml:"max_attempts" json:"max_attempts"`
	// GiveUpAfterRuns is how many runs may fail a slot before it is given
	// up; 0 never gives up. Between runs a failed slot waits 30 min, then 2 h.
	GiveUpAfterRuns int `yaml:"give_up_after_runs" json:"give_up_after_runs"`
	// ProgressEventIntervalMS is the minimum gap between two consecutive
	// item_progress events for the same item while it stays in one state. It
	// throttles only movement of the download/decrypt meters; status changes
	// and pipeline-stage completions are always published immediately.
	ProgressEventIntervalMS int    `yaml:"progress_event_interval_ms" json:"progress_event_interval_ms"`
	DownloadsDir            string `yaml:"downloads_dir" json:"downloads_dir"`
	// OverwriteExisting decides what a track does when a file is already at
	// its target path as it is about to land there: true downloads it and
	// replaces the file once the new copy is complete, false keeps the file
	// as the track's. The records decide what downloads; this only applies
	// when a download finds a file in its way.
	OverwriteExisting    bool     `yaml:"overwrite_existing" json:"overwrite_existing"`
	LibraryPathFormat    string   `yaml:"library_path_format" json:"library_path_format"`
	PlaylistPathFormat   string   `yaml:"playlist_path_format" json:"playlist_path_format"`
	StationPathFormat    string   `yaml:"station_path_format" json:"station_path_format"`
	MusicVideoPathFormat string   `yaml:"music_video_path_format" json:"music_video_path_format"`
	DiscFolderFormat     string   `yaml:"disc_folder_format" json:"disc_folder_format"`
	DisabledTags         []string `yaml:"disabled_tags" json:"disabled_tags"`
	ArtistSeparator      string   `yaml:"artist_separator" json:"artist_separator"`
	TempDir              string   `yaml:"temp_dir" json:"temp_dir"`
	CoverSize            string   `yaml:"cover_size" json:"cover_size"`
	CoverFormat          string   `yaml:"cover_format" json:"cover_format"`
	EmbedCover           bool     `yaml:"embed_cover" json:"embed_cover"`
	EmbedCoverSize       string   `yaml:"embed_cover_size" json:"embed_cover_size"`
	EmbedCoverFormat     string   `yaml:"embed_cover_format" json:"embed_cover_format"`
	SaveAlbumCover       bool     `yaml:"save_album_cover" json:"save_album_cover"`
	SaveArtistCover      bool     `yaml:"save_artist_cover" json:"save_artist_cover"`
	SavePlaylistCover    bool     `yaml:"save_playlist_cover" json:"save_playlist_cover"`
	MotionCoverFiles     []string `yaml:"motion_cover_files" json:"motion_cover_files"`
	MotionCoverQuality   string   `yaml:"motion_cover_quality" json:"motion_cover_quality"`
	EmbedLyrics          bool     `yaml:"embed_lyrics" json:"embed_lyrics"`
	LyricsFiles          []string `yaml:"lyrics_files" json:"lyrics_files"`
	LyricsTiming         string   `yaml:"lyrics_timing" json:"lyrics_timing"`
	LyricsExtras         []string `yaml:"lyrics_extras" json:"lyrics_extras"`
	LyricsFileTiming     string   `yaml:"lyrics_file_timing" json:"lyrics_file_timing"`
	LyricsFileExtras     string   `yaml:"lyrics_file_extras" json:"lyrics_file_extras"`
	ALACMaxSampleRate    int      `yaml:"alac_max_sample_rate" json:"alac_max_sample_rate"`
	ALACMaxBitDepth      int      `yaml:"alac_max_bit_depth" json:"alac_max_bit_depth"`
	LosslessFormat       string   `yaml:"lossless_format" json:"lossless_format"`
	FLACCompressionLevel int      `yaml:"flac_compression_level" json:"flac_compression_level"`
	CheckIntegrity       bool     `yaml:"check_integrity" json:"check_integrity"`
	// ALACEscapeRepair controls how upstream-damaged Apple Music ALAC escape
	// frames are handled when CheckIntegrity is enabled:
	//   - "none": keep decrypted ALAC packets bit-identical without patching
	//     terminators or concealing tail samples (upstream damage warnings
	//     are still reported).
	//   - "end_only" (default): patch TYPE_END + zero padding only, preserving
	//     Apple's source sample bytes untouched.
	//   - "conceal": opt-in bilateral VAR(16)/AR24 single-sample click
	//     concealment on overwritten escape tails (perceptually smooth, lossy)
	//     before patching TYPE_END. Upstream damage warnings are always
	//     persisted either way.
	ALACEscapeRepair string `yaml:"alac_escape_repair" json:"alac_escape_repair"`
	// ALACRepairRemoteEnabled enables opt-in exact lossless ALAC escape-frame
	// repair against a user-configured external v2 challenge-response endpoint.
	// When enabled and ALACRepairRemoteURL is configured, ALACEscapeRepair
	// acts as the local fallback strategy whenever the remote service does not
	// return a verified bit-exact patch.
	ALACRepairRemoteEnabled bool `yaml:"alac_repair_remote_enabled" json:"alac_repair_remote_enabled"`
	// ALACRepairRemoteURL is the HTTPS base URL of an external v2 ALAC repair
	// service (e.g. "https://repair.example.com"). Empty disables remote repair
	// even when ALACRepairRemoteEnabled is true.
	ALACRepairRemoteURL string `yaml:"alac_repair_remote_url" json:"alac_repair_remote_url"`
	// ALACRepairRemoteToken is an optional Bearer token sent to the external
	// v2 ALAC repair service. Empty sends unauthenticated requests.
	ALACRepairRemoteToken string `yaml:"alac_repair_remote_token" json:"alac_repair_remote_token"`
	// ALACRepairRemoteTimeoutSeconds bounds one external v2 repair request
	// (5..300 seconds, default 30).
	ALACRepairRemoteTimeoutSeconds int `yaml:"alac_repair_remote_timeout_seconds" json:"alac_repair_remote_timeout_seconds"`
	// ALACRepairRemoteMark controls how tracks are marked after a verified
	// remote lossless repair succeeds:
	//   - "repaired" (default): remove AlacBroken, write AlacRepaired, and
	//     record remote_repaired=true in SQLite so the UI shows a calm
	//     repaired badge.
	//   - "clear": remove AlacBroken and clear the database alac_damage record
	//     completely without writing any repair marker.
	ALACRepairRemoteMark string `yaml:"alac_repair_remote_mark" json:"alac_repair_remote_mark"`
	// ReplayGain controls built-in post-download ReplayGain 2.0 (-18 LUFS,
	// sample peak) loudness analysis and tagging for stereo formats (excluding
	// multichannel Dolby Atmos / AC-3):
	//   - "off" (default): do not write ReplayGain tags (MP4 container ludt
	//     loudness boxes are still preserved verbatim).
	//   - "track": write per-track ReplayGain tags (exact pure-Go ITU-R
	//     BS.1770-4 / EBU R128 for ALAC/FLAC; Apple ludt fallback for lossy
	//     stereo AAC/HE-AAC/xHE-AAC).
	//   - "album": write both track and album ReplayGain tags for album
	//     downloads (and track tags for singles/playlists/stations).
	ReplayGain string `yaml:"replaygain" json:"replaygain"`
	// MediaCDNAuto enables background route selection for audio transfers.
	// The selected route is held in memory and never changes MediaCDNIP.
	MediaCDNAuto bool `yaml:"media_cdn_auto" json:"media_cdn_auto"`
	// MediaCDNIP pins Apple's media CDN hostnames (aod/audio/mvod.itunes.apple.com)
	// to one or more comma-separated IPv4 or IPv6 edge addresses while preserving
	// TLS SNI and the HTTP Host header. Multiple IPs are rotated across concurrent
	// connections and participate in bad-edge deprioritization and tail hedging.
	// Empty uses normal DNS resolution.
	MediaCDNIP string `yaml:"media_cdn_ip" json:"media_cdn_ip"`
	// RadioDurationSeconds bounds how many seconds of audio a live radio
	// station recording captures (1..3600). Default: 30.
	RadioDurationSeconds int `yaml:"radio_duration_seconds" json:"radio_duration_seconds"`
	// MusicVideoQuality caps the maximum resolution tier for music video
	// downloads: "2160p" (4K, requires an enabled PlayReady SL3000 or
	// Widevine L1 credential; legacy alias "best" / "4k"), "1080p", "720p",
	// "480p", or "sd". Default: "2160p".
	MusicVideoQuality string `yaml:"music_video_quality" json:"music_video_quality"`
	// MusicVideoCodec selects preferred video codec when external DRM
	// credentials unlock HLS music videos: "hevc" (default) or "h264".
	// Without external credentials, built-in Classic downloads are H.264 only.
	MusicVideoCodec string `yaml:"music_video_codec" json:"music_video_codec"`
	// MusicVideoDynamicRange selects preferred dynamic range for HEVC HLS
	// music videos: "hdr" (default, prefers HDR10/HLG and avoids Dolby Vision
	// Profile 5), "dv" (prefers Dolby Vision), or "sdr" (SDR only).
	MusicVideoDynamicRange string `yaml:"music_video_dynamic_range" json:"music_video_dynamic_range"`
	// MusicVideoAudio selects the audio track muxed with HLS music videos:
	// "aac" (default stereo AAC), "atmos" (Dolby Atmos E-AC-3), or "ac3"
	// (Dolby Digital AC-3). Built-in Classic downloads always use stereo AAC.
	MusicVideoAudio string `yaml:"music_video_audio" json:"music_video_audio"`
	// MusicVideoEmbedSubtitles embeds decoded captions/subtitles as a standard
	// 3GPP/QuickTime soft-subtitle (tx3g) track inside downloaded music videos
	// when captions or subtitles are available. Default: true.
	MusicVideoEmbedSubtitles bool `yaml:"music_video_embed_subtitles" json:"music_video_embed_subtitles"`
	// MusicVideoSubtitleFiles selects optional sidecar subtitle formats written
	// alongside downloaded music videos: any combination of "srt" and "vtt".
	// Empty disables sidecar subtitle files.
	MusicVideoSubtitleFiles []string `yaml:"music_video_subtitle_files" json:"music_video_subtitle_files"`
}

// EffectiveEmbedCoverSize returns the resolution used for embedded track
// artwork: EmbedCoverSize when set, falling back to CoverSize.
func (d DownloadConfig) EffectiveEmbedCoverSize() string {
	if d.EmbedCoverSize != "" {
		return d.EmbedCoverSize
	}
	return d.CoverSize
}

// EffectiveEmbedCoverFormat returns the image format used for embedded track
// artwork: EmbedCoverFormat when set, falling back to CoverFormat.
func (d DownloadConfig) EffectiveEmbedCoverFormat() string {
	if d.EmbedCoverFormat != "" {
		return d.EmbedCoverFormat
	}
	return d.CoverFormat
}

// ALACRepairRemoteActive reports whether remote v2 exact ALAC repair is active
// (integrity checks enabled, remote repair opted in, and an endpoint configured).
func (d DownloadConfig) ALACRepairRemoteActive() bool {
	return d.CheckIntegrity && d.ALACRepairRemoteEnabled && strings.TrimSpace(d.ALACRepairRemoteURL) != ""
}

// ALACRepairRemoteTimeout returns the per-request timeout for remote v2 ALAC
// repair, defaulting to 30 seconds when unset or non-positive.
func (d DownloadConfig) ALACRepairRemoteTimeout() time.Duration {
	if d.ALACRepairRemoteTimeoutSeconds <= 0 {
		return 30 * time.Second
	}
	return time.Duration(d.ALACRepairRemoteTimeoutSeconds) * time.Second
}

// EffectiveALACRepairRemoteMark returns the normalized post-repair mark policy
// ("repaired" default or "clear").
func (d DownloadConfig) EffectiveALACRepairRemoteMark() string {
	if strings.EqualFold(strings.TrimSpace(d.ALACRepairRemoteMark), ALACRepairRemoteMarkClear) {
		return ALACRepairRemoteMarkClear
	}
	return ALACRepairRemoteMarkRepaired
}

const (
	ALACRepairRemoteMarkRepaired = "repaired"
	ALACRepairRemoteMarkClear    = "clear"
)

const (
	// CoverSizeOriginal requests Apple's source-size cover rendition (0x0ss)
	// without resizing or cropping.
	CoverSizeOriginal = "original"
	// CoverFormatJPG100 requests Apple's maximum-quality 4:4:4 JPEG (-100.jpg).
	CoverFormatJPG100 = "jpg-100"

	// LosslessFormatALAC keeps downloaded ALAC streams in their native Apple
	// Lossless .m4a container (default).
	LosslessFormatALAC = "alac"
	// LosslessFormatFLAC losslessly transcodes downloaded ALAC streams into
	// native .flac files in pure Go while leaving lossy/Dolby codecs as .m4a.
	LosslessFormatFLAC = "flac"

	// DefaultFLACCompressionLevel matches libFLAC's default effort level (5).
	DefaultFLACCompressionLevel = 5

	// ALACEscapeRepairNone leaves decrypted ALAC packets completely untouched
	// (no TYPE_END patching and no concealment) while still verifying integrity
	// and reporting upstream-damaged escape frames.
	ALACEscapeRepairNone = "none"
	// ALACEscapeRepairEndOnly patches only the ALAC TYPE_END terminator and
	// trailing zero padding on damaged escape frames without modifying PCM bits.
	ALACEscapeRepairEndOnly = "end_only"
	// ALACEscapeRepairConceal runs opt-in bilateral VAR(16)/AR24 single-sample
	// error concealment on damaged escape-frame tails to suppress audible
	// impulse clicks before writing TYPE_END and zero padding.
	ALACEscapeRepairConceal = "conceal"

	// ReplayGainOff disables ReplayGain tagging (default).
	ReplayGainOff = "off"
	// ReplayGainTrack writes per-track ReplayGain 2.0 tags for stereo downloads.
	ReplayGainTrack = "track"
	// ReplayGainAlbum writes track and album ReplayGain 2.0 tags for stereo
	// album downloads (and track tags for non-album downloads).
	ReplayGainAlbum = "album"

	// Music video quality tiers accepted by download.music_video_quality.
	MusicVideoQualityBest  = "best"
	MusicVideoQuality2160p = "2160p"
	MusicVideoQuality1080p = "1080p"
	MusicVideoQuality720p  = "720p"
	MusicVideoQuality480p  = "480p"
	MusicVideoQualitySD    = "sd"

	MusicVideoCodecHEVC = "hevc"
	MusicVideoCodecH264 = "h264"

	MusicVideoRangeHDR = "hdr"
	MusicVideoRangeDV  = "dv"
	MusicVideoRangeSDR = "sdr"

	MusicVideoAudioAAC   = "aac"
	MusicVideoAudioAtmos = "atmos"
	MusicVideoAudioAC3   = "ac3"
)

const (
	// These limits bound process-wide concurrency and retry fan-out while
	// remaining comfortably above normal deployments.
	maxRunningJobsLimit = 32
	maxGlobalPoolLimit  = 64
	maxAttemptsLimit    = 10
	// giveUpAfterRunsLimit caps download.give_up_after_runs: with the 2 h
	// backoff, 20 runs already retry a failing track for well over a day.
	giveUpAfterRunsLimit = 20
	// A progress meter that only moves every few seconds still reads as live;
	// beyond this it looks frozen, so the coalescing interval is capped rather
	// than left open-ended.
	maxProgressEventIntervalMSLimit = 10000
)

// Fixed sizes of process-wide pools and of the Apple request rate. Unlike
// max_parallel_downloads and catalog.max_parallel_requests they are not keys:
// one install has no reason to tune them.
const (
	// MaxParallelWrapperRequests mirrors amcore.DefaultStoreMaxParallel (checked
	// by TestMaxParallelWrapperRequestsMatchesAmcore) for native
	// subPlaybackDispatch (/m3u8) and FairPlay /music/fps key delivery requests,
	// exposed in GET /api/v1/system/info under pools.wrapper_requests. Kept as a
	// literal here so lightweight clients (including js/wasm) that import
	// internal/config do not pull the full amcore-hiro-go engine.
	MaxParallelWrapperRequests = 4
	// CatalogRequestsPerSecond and CatalogRequestBurst are the token bucket
	// shared by authenticated Catalog API and amp-api requests.
	CatalogRequestsPerSecond = 10
	CatalogRequestBurst      = 16
)

// MaxParallelDecrypts bounds the tracks in the decrypt stage across all jobs,
// and the goroutines decrypting their samples. Decryption is CPU-bound and runs
// in this process, so it is the number of CPUs Go uses (GOMAXPROCS, which
// follows a container's CPU limit), read once at startup.
var MaxParallelDecrypts = runtime.GOMAXPROCS(0)

// SimulateConfig drives the local test mode: when enabled, download jobs run
// through the exact same status/progress/event lifecycle as a real download,
// but media selection, transfer, decryption, and disk writes are simulated.
// Transfer progress advances at a random speed drawn from
// [MinSpeedKBps, MaxSpeedKBps] kilobytes per second.
type SimulateConfig struct {
	Enabled      bool `yaml:"enabled" json:"enabled"`
	MinSpeedKBps int  `yaml:"min_speed_kbps" json:"min_speed_kbps"`
	MaxSpeedKBps int  `yaml:"max_speed_kbps" json:"max_speed_kbps"`
}

// DefaultALACRepairRemoteURL is the default HTTPS endpoint for AMDL's hosted
// v2 challenge-response ALAC lossless repair service. Remote repair remains
// disabled until download.alac_repair_remote_enabled is explicitly enabled,
// and users may point this setting at any compatible HTTPS endpoint.
const DefaultALACRepairRemoteURL = "https://repair.amdl.dev"

// Default returns the built-in configuration that a key missing from
// config.yaml falls back to. Every value equals the one configs/config.example.yaml
// sets (TestDefaultMatchesExample in tools/repocheck).
func Default() Config {
	return Config{
		Server:   ServerConfig{Listen: "127.0.0.1:18080"},
		Database: DatabaseConfig{Path: "data/db/amdl.db"},
		Logging:  LoggingConfig{Level: "info", Console: true, AccessLog: false, BufferSize: 2000},
		Wrapper:  WrapperConfig{Enabled: true, Address: "", Token: "", TimeoutSeconds: 30, MaxRequestsPerSecond: 5},
		Catalog: CatalogConfig{
			DefaultStorefront: "cn", Language: "",
			MaxParallelRequests:  16,
			TokenCacheTTLHours:   12,
			AlbumTrackURLMode:    "song",
			MotionArtworkEnabled: true,
			Proxy:                "",
		},
		Download: DownloadConfig{
			QualityPriority: []string{"alac", "aac", "aac-classic"}, CodecAlternative: true,
			MaxRunningJobs: 16, MaxParallelDownloads: 16, MaxAttempts: 3, GiveUpAfterRuns: 3,
			ProgressEventIntervalMS: 500,
			DownloadsDir:            "data/downloads",
			LibraryPathFormat:       "library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}",
			PlaylistPathFormat:      "playlists/{PlaylistName}/{SongNumber:02d}. {SongName}",
			StationPathFormat:       "stations/{StationName}/{SongNumber:02d}. {SongName}",
			MusicVideoPathFormat:    "music-videos/{ArtistName}/{SongName}",
			DiscFolderFormat:        "",
			ArtistSeparator:         "",
			TempDir:                 "data/tmp", CoverSize: "5000x5000", CoverFormat: "jpg",
			EmbedCover: true, EmbedCoverSize: "", EmbedCoverFormat: "",
			SaveAlbumCover: true, SaveArtistCover: true, SavePlaylistCover: true,
			DisabledTags:     []string{},
			MotionCoverFiles: []string{}, MotionCoverQuality: "hevc",
			EmbedLyrics: true, LyricsFiles: []string{}, LyricsTiming: "line", LyricsExtras: []string{},
			LyricsFileTiming: "", LyricsFileExtras: "",
			ALACMaxSampleRate: 192000, ALACMaxBitDepth: 24,
			LosslessFormat: LosslessFormatALAC, FLACCompressionLevel: DefaultFLACCompressionLevel,
			CheckIntegrity:                 true,
			ALACEscapeRepair:               ALACEscapeRepairEndOnly,
			ALACRepairRemoteEnabled:        false,
			ALACRepairRemoteURL:            DefaultALACRepairRemoteURL,
			ALACRepairRemoteToken:          "",
			ALACRepairRemoteTimeoutSeconds: 30,
			ALACRepairRemoteMark:           ALACRepairRemoteMarkRepaired,
			ReplayGain:                     ReplayGainOff,
			MediaCDNIP:                     "",
			RadioDurationSeconds:           30,
			MusicVideoQuality:              MusicVideoQuality2160p,
			MusicVideoCodec:                MusicVideoCodecHEVC,
			MusicVideoDynamicRange:         MusicVideoRangeHDR,
			MusicVideoAudio:                MusicVideoAudioAAC,
			MusicVideoEmbedSubtitles:       true,
			MusicVideoSubtitleFiles:        []string{},
		},
		Simulate: SimulateConfig{Enabled: false, MinSpeedKBps: 512, MaxSpeedKBps: 4096},
		// Off by default: this is the one feature that creates download jobs
		// nobody asked for, so an install must opt in.
		LibrarySync:  LibrarySyncConfig{Enabled: false, IntervalMinutes: 15},
		AppleLibrary: AppleLibraryConfig{SyncIntervalMinutes: 30, FullSyncHours: 24},
	}
}
