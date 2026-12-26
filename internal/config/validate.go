package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// catalogLanguagePattern matches an explicit Apple Music catalog language tag
// such as "en-US", "zh-Hans_CN", "zh-Hans-CN", "ja-JP", or "ja". Empty is
// handled separately and means follow each storefront's default language.
var catalogLanguagePattern = regexp.MustCompile(`^[A-Za-z]{2,3}([-_][A-Za-z0-9]+)*$`)

// coverSizeSpace matches the exact Unicode whitespace set of ECMA-262 /
// OpenAPI `\s` (ASCII whitespace, vertical tab, Unicode Separator \p{Z}, and
// U+FEFF) so Go validation matches the OpenAPI and Web Console patterns.
const coverSizeSpace = `[\s\v\p{Z}\x{feff}]`

// coverSizeOriginalPattern matches Apple's source-size rendition aliases
// ("original" or "0x0ss", case-insensitive) with optional surrounding spaces.
// coverSizeSinglePattern matches a single positive pixel dimension (square
// shorthand, e.g. "5000") and coverSizePairPattern matches "{width}x{height}"
// with flexible separators (x, X, ×, *) and optional spaces. NormalizeCoverSize
// rewrites every accepted spelling into either "original" or lowercase
// "{width}x{height}".
var (
	coverSizeOriginalPattern = regexp.MustCompile(`(?i)^` + coverSizeSpace + `*(?:original|0x0ss)` + coverSizeSpace + `*$`)
	coverSizeSinglePattern   = regexp.MustCompile(`^` + coverSizeSpace + `*([1-9][0-9]*)` + coverSizeSpace + `*$`)
	coverSizePairPattern     = regexp.MustCompile(`^` + coverSizeSpace + `*([1-9][0-9]*)` + coverSizeSpace + `*[xX×*]` + coverSizeSpace + `*([1-9][0-9]*)` + coverSizeSpace + `*$`)
)

// NormalizeCoverSize parses a cover size specification ("original" / "0x0ss"
// for Apple's source-size 0x0ss rendition, a single positive integer such as
// "5000" for a square cover, or a width/height pair separated by x, X, ×, or *
// with optional spaces) and returns the canonical value ("original" or
// lowercase "{width}x{height}").
func NormalizeCoverSize(raw string) (string, bool) {
	if coverSizeOriginalPattern.MatchString(raw) {
		return CoverSizeOriginal, true
	}
	if m := coverSizeSinglePattern.FindStringSubmatch(raw); m != nil {
		return m[1] + "x" + m[1], true
	}
	if m := coverSizePairPattern.FindStringSubmatch(raw); m != nil {
		return m[1] + "x" + m[2], true
	}
	return "", false
}

func normalizeCoverSizes(d *DownloadConfig) {
	if norm, ok := NormalizeCoverSize(d.CoverSize); ok {
		d.CoverSize = norm
	}
	if d.EmbedCoverSize != "" {
		if norm, ok := NormalizeCoverSize(d.EmbedCoverSize); ok {
			d.EmbedCoverSize = norm
		}
	}
}

func normalizeMusicVideoOptions(d *DownloadConfig) {
	q := strings.ToLower(strings.TrimSpace(d.MusicVideoQuality))
	switch q {
	case "", MusicVideoQualityBest, "4k":
		d.MusicVideoQuality = MusicVideoQuality2160p
	default:
		d.MusicVideoQuality = q
	}
	c := strings.ToLower(strings.TrimSpace(d.MusicVideoCodec))
	if c == "" {
		d.MusicVideoCodec = MusicVideoCodecHEVC
	} else {
		d.MusicVideoCodec = c
	}
	dr := strings.ToLower(strings.TrimSpace(d.MusicVideoDynamicRange))
	if dr == "" {
		d.MusicVideoDynamicRange = MusicVideoRangeHDR
	} else {
		d.MusicVideoDynamicRange = dr
	}
	a := strings.ToLower(strings.TrimSpace(d.MusicVideoAudio))
	if a == "" {
		d.MusicVideoAudio = MusicVideoAudioAAC
	} else {
		d.MusicVideoAudio = a
	}
	for i, f := range d.MusicVideoSubtitleFiles {
		d.MusicVideoSubtitleFiles[i] = strings.ToLower(strings.TrimSpace(f))
	}
}

// formatSpecPattern finds "{Name:spec}" tokens in a path template. The path
// builder (internal/media) applies ":02d" numeric padding and bounded date
// layouts on {ReleaseDate} (YYYY, YY, MM, DD with -, ., _, or space
// separators); every other spec stays in the name literally, with ":"
// sanitized to "_", which reads as a typo the user meant differently. Unknown
// "{Variable}" names without a spec are allowed: they are kept literally on
// purpose.
var formatSpecPattern = regexp.MustCompile(`\{([A-Za-z]+):([^}]*)\}`)

func isAbsolutePathFormat(format string) bool {
	if filepath.IsAbs(format) || strings.HasPrefix(format, "/") || strings.HasPrefix(format, `\`) {
		return true
	}
	return len(format) >= 2 && format[1] == ':' && ((format[0] >= 'A' && format[0] <= 'Z') || (format[0] >= 'a' && format[0] <= 'z'))
}

// validatePathFormat checks one *_path_format template beyond non-emptiness.
// Each segment is sanitized independently at expansion time, so an absolute
// template or a ".." segment can never escape download.downloads_dir — they
// collapse to "_" folders instead of failing, which is why they are rejected
// here instead.
func validatePathFormat(key, format string) error {
	if isAbsolutePathFormat(format) {
		return fmt.Errorf("%s must be a relative path inside download.downloads_dir, not an absolute path", key)
	}
	for _, segment := range strings.Split(format, "/") {
		if segment == ".." {
			return fmt.Errorf("%s cannot contain .. path segments", key)
		}
	}
	for _, match := range formatSpecPattern.FindAllStringSubmatch(format, -1) {
		name, spec := match[1], match[2]
		if name == "ReleaseDate" {
			if !ValidReleaseDateLayout(spec) {
				return fmt.Errorf("%s contains unsupported format spec %s: {ReleaseDate} layouts may combine YYYY, YY, MM, DD with -, ., _, or spaces (for example {ReleaseDate:YYYY.MM.DD})", key, match[0])
			}
			continue
		}
		if spec != "02d" {
			return fmt.Errorf("%s contains unsupported format spec %s: only :02d padding is applied (or a date layout on {ReleaseDate})", key, match[0])
		}
	}
	return nil
}

// templateVariablePattern finds "{Name}" and "{Name:spec}" tokens in a path
// template; keep it matching internal/media's expansion pattern.
var templateVariablePattern = regexp.MustCompile(`\{([A-Za-z]+)(?::[^}]*)?\}`)

// albumVariables are the variables an album summary (search hit, artist
// album list) carries, so a library folder named only by them is known
// without reading the album's tracks. Every track of an album shares them.
var albumVariables = map[string]bool{
	"AlbumArtist": true, "PrimaryAlbumArtist": true, "AlbumName": true, "AlbumId": true, "ReleaseDate": true, "ReleaseYear": true, "Tag": true,
}

// trackVariables are the per-track variables internal/media expands. A
// library folder cannot use them: the tracks of one album would scatter.
var trackVariables = map[string]bool{
	"SongId": true, "SongNumber": true, "SongName": true, "ArtistName": true,
	"ArtistId": true, "UPC": true, "Copyright": true, "RecordLabel": true, "DiscNumber": true,
	"DiscCount": true, "TrackNumber": true, "TrackCount": true,
}

// collectionVariables only mean something for a playlist or a station. A
// library track copy is the same file whichever collection asked for it.
var collectionVariables = map[string]bool{
	"PlaylistName": true, "PlaylistId": true, "StationName": true, "StationId": true,
}

// qualityVariables name what one codec attempt landed. A library file name
// may use them, so each quality slot of a track names its own file; a folder
// may not, because every quality of an album shares one folder.
var qualityVariables = map[string]bool{"Quality": true, "Codec": true}

// ValidateLibraryPathFormat validates a path for an isolated rule test using
// the same checks as the complete download configuration.
func ValidateLibraryPathFormat(format string) error {
	const key = "download.library_path_format"
	if err := validatePathFormat(key, format); err != nil {
		return err
	}
	return validateLibraryFormat(key, format, false)
}

// validateLibraryFormat checks download.library_path_format on top of
// validatePathFormat. Folders are named by album-level variables only, so
// one album is one folder (with optional disc subfolders when
// download.disc_folder_format is set); the file name carries a position that
// is unique within its folder and nothing that depends on the collection, so
// one track copy has one path per quality slot however it was downloaded.
func validateLibraryFormat(key, format string, hasDiscFolder bool) error {
	segments := strings.Split(format, "/")
	if len(segments) < 2 {
		return fmt.Errorf("%s needs at least one folder before the file name, for example {AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}", key)
	}
	dirs, file := segments[:len(segments)-1], segments[len(segments)-1]
	namesAlbum := false
	for _, segment := range dirs {
		for _, match := range templateVariablePattern.FindAllStringSubmatch(segment, -1) {
			name := match[1]
			switch {
			case albumVariables[name]:
				namesAlbum = namesAlbum || name == "AlbumName" || name == "AlbumId"
			case name == "ArtistName" || name == "ArtistId":
				return fmt.Errorf("%s folder %q uses {%s}: a track's artist can differ from its album's, so use {AlbumArtist} or {PrimaryAlbumArtist}", key, segment, name)
			case trackVariables[name] || collectionVariables[name] || qualityVariables[name]:
				return fmt.Errorf("%s folder %q uses {%s}: folders can use only {AlbumArtist}, {PrimaryAlbumArtist}, {AlbumName}, {AlbumId}, {ReleaseDate}, {ReleaseYear} and {Tag}", key, segment, name)
			}
		}
	}
	if !namesAlbum {
		return fmt.Errorf("%s needs {AlbumName} or {AlbumId} in a folder, so each album gets its own folder", key)
	}
	used := map[string]bool{}
	for _, match := range templateVariablePattern.FindAllStringSubmatch(file, -1) {
		name := match[1]
		if collectionVariables[name] {
			return fmt.Errorf("%s file name uses {%s}: a library file is the same whatever collection it came from", key, name)
		}
		used[name] = true
	}
	// {Quality} alone gives aac and aac-binaural (both 256Kbps) one name.
	if used["Quality"] && !used["Codec"] {
		return fmt.Errorf("%s file name uses {Quality} without {Codec}: two codecs can share a quality label, so name both", key)
	}
	if !used["SongNumber"] && !(used["TrackNumber"] && (used["DiscNumber"] || hasDiscFolder)) {
		return fmt.Errorf("%s file name needs {SongNumber}, or both {DiscNumber} and {TrackNumber}, so two tracks of an album never share a name", key)
	}
	return nil
}

// maxLogBufferSize caps logging.buffer_size. The ring lives in memory and every
// GET /api/v1/logs scans and copies matching entries under the store's lock;
// at a few hundred bytes per entry this keeps the ring within tens of MiB and a
// full scan short enough not to stall loggers.
const maxLogBufferSize = 100000

// Validate checks the semantic rules every Config must satisfy, whether it
// was loaded from YAML at startup or assembled at runtime (config update API,
// per-request job overrides applied to a base config). It reports the first
// violation, checking keys in a fixed order so the same invalid config always
// yields the same message.
// Codecs are the codec ids download.quality_priority and a quality slot
// name.
var Codecs = []string{"alac", "aac", "aac-classic", "he", "xhe", "aac-binaural", "aac-downmix", "he-binaural", "he-downmix", "ec3", "ac3"}

func (c Config) Validate() error {
	switch c.Logging.Level {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("logging.level must be debug, info, warn, or error")
	}
	if !c.Logging.Console && c.Logging.BufferSize == 0 {
		return fmt.Errorf("logging must enable console or a non-zero buffer_size")
	}
	if c.Logging.BufferSize < 0 || c.Logging.BufferSize > maxLogBufferSize {
		return fmt.Errorf("logging.buffer_size must be between 0 and %d", maxLogBufferSize)
	}
	if err := validateWrapperConfig(c.Wrapper); err != nil {
		return err
	}
	if c.Catalog.Language != "" && !catalogLanguagePattern.MatchString(c.Catalog.Language) {
		return fmt.Errorf("catalog.language must be empty (follow storefront) or a language tag such as en-US, zh-Hans_CN, or ja-JP")
	}
	if c.Catalog.AlbumTrackURLMode != "song" && c.Catalog.AlbumTrackURLMode != "album" {
		return fmt.Errorf("catalog.album_track_url_mode must be song or album")
	}
	if _, err := ParseCatalogProxy(c.Catalog.Proxy); err != nil {
		return err
	}
	// The ceiling is not a resource limit — one poll is a couple of Apple
	// requests. It exists because a value like 100000 reads as "effectively
	// never" while the watcher still reports itself as enabled, which is worse
	// than being told the number is out of range.
	if c.LibrarySync.IntervalMinutes < 1 || c.LibrarySync.IntervalMinutes > 1440 {
		return fmt.Errorf("library_sync.interval_minutes must be between 1 and 1440")
	}
	if c.AppleLibrary.SyncIntervalMinutes < 0 || c.AppleLibrary.SyncIntervalMinutes > 1440 {
		return fmt.Errorf("apple_library.sync_interval_minutes must be between 0 and 1440")
	}
	if c.AppleLibrary.FullSyncHours < 0 || c.AppleLibrary.FullSyncHours > 720 {
		return fmt.Errorf("apple_library.full_sync_hours must be between 0 and 720")
	}
	if c.Catalog.MaxParallelRequests > maxGlobalPoolLimit {
		return fmt.Errorf("catalog.max_parallel_requests must be at most %d", maxGlobalPoolLimit)
	}
	if strings.TrimSpace(c.Download.DownloadsDir) == "" {
		return fmt.Errorf("download.downloads_dir cannot be empty")
	}
	if strings.TrimSpace(c.Download.TempDir) == "" {
		return fmt.Errorf("download.temp_dir cannot be empty")
	}
	for _, format := range []struct {
		key   string
		value string
	}{
		{"download.library_path_format", c.Download.LibraryPathFormat},
		{"download.playlist_path_format", c.Download.PlaylistPathFormat},
		{"download.station_path_format", c.Download.StationPathFormat},
		{"download.music_video_path_format", c.Download.MusicVideoPathFormat},
	} {
		if strings.TrimSpace(format.value) == "" {
			return fmt.Errorf("%s cannot be empty", format.key)
		}
		if err := validatePathFormat(format.key, format.value); err != nil {
			return err
		}
	}
	if err := validateDiscFolderFormat(c.Download.DiscFolderFormat); err != nil {
		return err
	}
	if err := validateLibraryFormat("download.library_path_format", c.Download.LibraryPathFormat, c.Download.DiscFolderFormat != ""); err != nil {
		return err
	}
	if err := validateArtistSeparator(c.Download.ArtistSeparator); err != nil {
		return err
	}
	if c.Download.MaxRunningJobs > maxRunningJobsLimit {
		return fmt.Errorf("download.max_running_jobs must be at most %d", maxRunningJobsLimit)
	}
	if c.Download.MaxParallelDownloads > maxGlobalPoolLimit {
		return fmt.Errorf("download.max_parallel_downloads must be at most %d", maxGlobalPoolLimit)
	}
	if c.Download.MaxAttempts > maxAttemptsLimit {
		return fmt.Errorf("download.max_attempts must be at most %d", maxAttemptsLimit)
	}
	if c.Download.GiveUpAfterRuns < 0 || c.Download.GiveUpAfterRuns > giveUpAfterRunsLimit {
		return fmt.Errorf("download.give_up_after_runs must be between 0 and %d", giveUpAfterRunsLimit)
	}
	if c.Download.ProgressEventIntervalMS > maxProgressEventIntervalMSLimit {
		return fmt.Errorf("download.progress_event_interval_ms must be at most %d", maxProgressEventIntervalMSLimit)
	}
	switch c.Download.LosslessFormat {
	case LosslessFormatALAC, LosslessFormatFLAC:
	default:
		return fmt.Errorf("download.lossless_format must be %s or %s", LosslessFormatALAC, LosslessFormatFLAC)
	}
	if c.Download.FLACCompressionLevel < 0 || c.Download.FLACCompressionLevel > 8 {
		return fmt.Errorf("download.flac_compression_level must be between 0 and 8")
	}
	switch c.Download.ALACEscapeRepair {
	case ALACEscapeRepairNone, ALACEscapeRepairEndOnly, ALACEscapeRepairConceal:
	default:
		return fmt.Errorf("download.alac_escape_repair must be %s, %s, or %s", ALACEscapeRepairNone, ALACEscapeRepairEndOnly, ALACEscapeRepairConceal)
	}
	if err := ValidateALACRepairRemoteURL(c.Download.ALACRepairRemoteURL); err != nil {
		return err
	}
	if c.Download.ALACRepairRemoteTimeoutSeconds < 5 || c.Download.ALACRepairRemoteTimeoutSeconds > 300 {
		return fmt.Errorf("download.alac_repair_remote_timeout_seconds must be between 5 and 300")
	}
	switch c.Download.ALACRepairRemoteMark {
	case "", ALACRepairRemoteMarkRepaired, ALACRepairRemoteMarkClear:
	default:
		return fmt.Errorf("download.alac_repair_remote_mark must be %s or %s", ALACRepairRemoteMarkRepaired, ALACRepairRemoteMarkClear)
	}
	switch c.Download.ReplayGain {
	case ReplayGainOff, ReplayGainTrack, ReplayGainAlbum:
	default:
		return fmt.Errorf("download.replaygain must be %s, %s, or %s", ReplayGainOff, ReplayGainTrack, ReplayGainAlbum)
	}
	if err := ValidateMediaCDNIP(c.Download.MediaCDNIP); err != nil {
		return err
	}
	if c.Download.RadioDurationSeconds < 0 || c.Download.RadioDurationSeconds > 3600 {
		return fmt.Errorf("download.radio_duration_seconds must be between 0 and 3600")
	}
	switch strings.ToLower(strings.TrimSpace(c.Download.MusicVideoQuality)) {
	case "", MusicVideoQualityBest, MusicVideoQuality2160p, "4k", MusicVideoQuality1080p, MusicVideoQuality720p, MusicVideoQuality480p, MusicVideoQualitySD:
	default:
		return fmt.Errorf("download.music_video_quality must be 2160p, 1080p, 720p, 480p, or sd")
	}
	switch strings.ToLower(strings.TrimSpace(c.Download.MusicVideoCodec)) {
	case "", MusicVideoCodecHEVC, MusicVideoCodecH264:
	default:
		return fmt.Errorf("download.music_video_codec must be hevc or h264")
	}
	switch strings.ToLower(strings.TrimSpace(c.Download.MusicVideoDynamicRange)) {
	case "", MusicVideoRangeHDR, MusicVideoRangeDV, MusicVideoRangeSDR:
	default:
		return fmt.Errorf("download.music_video_dynamic_range must be hdr, dv, or sdr")
	}
	switch strings.ToLower(strings.TrimSpace(c.Download.MusicVideoAudio)) {
	case "", MusicVideoAudioAAC, MusicVideoAudioAtmos, MusicVideoAudioAC3:
	default:
		return fmt.Errorf("download.music_video_audio must be aac, atmos, or ac3")
	}
	for i, format := range c.Download.MusicVideoSubtitleFiles {
		if format != "srt" && format != "vtt" {
			return fmt.Errorf("download.music_video_subtitle_files contains unsupported value %q; use srt or vtt", format)
		}
		if slices.Contains(c.Download.MusicVideoSubtitleFiles[:i], format) {
			return fmt.Errorf("download.music_video_subtitle_files lists %q twice", format)
		}
	}
	if _, ok := NormalizeCoverSize(c.Download.CoverSize); !ok {
		return fmt.Errorf("download.cover_size must be %q or a positive pixel size (for example 5000 or 5000x5000)", CoverSizeOriginal)
	}
	switch c.Download.CoverFormat {
	case "jpg", CoverFormatJPG100, "jpeg", "png":
	default:
		return fmt.Errorf("download.cover_format must be jpg, jpg-100, jpeg, or png")
	}
	if c.Download.EmbedCoverSize != "" {
		if _, ok := NormalizeCoverSize(c.Download.EmbedCoverSize); !ok {
			return fmt.Errorf("download.embed_cover_size must be empty (follow cover_size), %q, or a positive pixel size (for example 1400 or 1400x1400)", CoverSizeOriginal)
		}
	}
	switch c.Download.EmbedCoverFormat {
	case "", "jpg", CoverFormatJPG100, "jpeg", "png":
	default:
		return fmt.Errorf("download.embed_cover_format must be empty (follow cover_format), jpg, jpg-100, jpeg, or png")
	}
	for i, variant := range c.Download.MotionCoverFiles {
		if variant != "square" && variant != "tall" {
			return fmt.Errorf("download.motion_cover_files contains unsupported value %q; use square or tall", variant)
		}
		if slices.Contains(c.Download.MotionCoverFiles[:i], variant) {
			return fmt.Errorf("download.motion_cover_files lists %q twice", variant)
		}
	}
	switch c.Download.MotionCoverQuality {
	case "hevc", "h264", "balanced":
	default:
		return fmt.Errorf("download.motion_cover_quality must be hevc, h264, or balanced")
	}
	for i, tag := range c.Download.DisabledTags {
		if !slices.Contains(EmbeddedTagNames(), tag) {
			return fmt.Errorf("download.disabled_tags contains unsupported tag %q", tag)
		}
		if slices.Contains(c.Download.DisabledTags[:i], tag) {
			return fmt.Errorf("download.disabled_tags lists %q twice", tag)
		}
	}
	for i, format := range c.Download.LyricsFiles {
		if format != "lrc" && format != "ttml" {
			return fmt.Errorf("download.lyrics_files contains unsupported value %q; use lrc or ttml", format)
		}
		if slices.Contains(c.Download.LyricsFiles[:i], format) {
			return fmt.Errorf("download.lyrics_files lists %q twice", format)
		}
	}
	switch c.Download.LyricsTiming {
	case "line", "word":
	default:
		return fmt.Errorf("download.lyrics_timing must be line or word")
	}
	switch c.Download.LyricsFileTiming {
	case "", "line", "word":
	default:
		return fmt.Errorf("download.lyrics_file_timing must be empty (follow lyrics_timing), line, or word")
	}
	switch c.Download.LyricsFileExtras {
	case "", "none", "translation", "pronunciation", "both":
	default:
		return fmt.Errorf("download.lyrics_file_extras must be empty (follow lyrics_extras), none, translation, pronunciation, or both")
	}
	allowedLyricsExtras := map[string]struct{}{"translation": {}, "pronunciation": {}}
	for _, extra := range c.Download.LyricsExtras {
		if _, ok := allowedLyricsExtras[extra]; !ok {
			return fmt.Errorf("download.lyrics_extras contains unsupported value %q", extra)
		}
	}
	if len(c.Download.QualityPriority) == 0 {
		return fmt.Errorf("download.quality_priority must contain at least one codec")
	}
	for _, codec := range c.Download.QualityPriority {
		if !slices.Contains(Codecs, codec) {
			return fmt.Errorf("unsupported codec %q in download.quality_priority", codec)
		}
	}
	if c.Simulate.Enabled {
		if c.Simulate.MinSpeedKBps < 1 {
			return fmt.Errorf("simulate.min_speed_kbps must be >= 1 when simulate mode is enabled")
		}
		if c.Simulate.MaxSpeedKBps < c.Simulate.MinSpeedKBps {
			return fmt.Errorf("simulate.max_speed_kbps must be >= simulate.min_speed_kbps")
		}
	}
	return nil
}

const (
	maxArtistSeparatorBytes  = 32
	maxDiscFolderFormatBytes = 64
)

func validateDiscFolderFormat(format string) error {
	if format == "" {
		return nil
	}
	if len(format) > maxDiscFolderFormatBytes {
		return fmt.Errorf("download.disc_folder_format must be at most %d bytes", maxDiscFolderFormatBytes)
	}
	if strings.ContainsAny(format, `/\`) {
		return fmt.Errorf("download.disc_folder_format must be a single folder name without path separators")
	}
	for _, match := range formatSpecPattern.FindAllStringSubmatch(format, -1) {
		if match[2] != "02d" {
			return fmt.Errorf("download.disc_folder_format contains unsupported format spec %s: only :02d padding is applied", match[0])
		}
	}
	hasDiscNumber := false
	for _, match := range templateVariablePattern.FindAllStringSubmatch(format, -1) {
		name := match[1]
		switch {
		case name == "DiscNumber":
			hasDiscNumber = true
		case name == "DiscCount":
		case albumVariables[name] || trackVariables[name] || collectionVariables[name] || qualityVariables[name]:
			return fmt.Errorf("download.disc_folder_format uses {%s}: disc folders can use only {DiscNumber} and {DiscCount}", name)
		}
	}
	if !hasDiscNumber {
		return fmt.Errorf("download.disc_folder_format must contain {DiscNumber}, for example CD{DiscNumber} or Disc {DiscNumber}")
	}
	literals := templateVariablePattern.ReplaceAllString(format, "")
	if strings.ContainsFunc(literals, func(r rune) bool {
		return r < 0x20 || r == 0x7f || strings.ContainsRune(`/\<>:"|?*`, r)
	}) {
		return fmt.Errorf("download.disc_folder_format cannot contain control characters or reserved filename characters")
	}
	return nil
}

func validateArtistSeparator(sep string) error {
	if sep == "" {
		return nil
	}
	if len(sep) > maxArtistSeparatorBytes {
		return fmt.Errorf("download.artist_separator must be at most %d bytes", maxArtistSeparatorBytes)
	}
	if strings.ContainsFunc(sep, func(r rune) bool {
		return r < 0x20 || r == 0x7f || strings.ContainsRune(`/\<>:"|?*`, r)
	}) {
		return fmt.Errorf("download.artist_separator cannot contain path separators, control characters, or reserved filename characters")
	}
	return nil
}

// MaxMediaCDNIPs bounds how many edge IPs can be configured in
// download.media_cdn_ip so probing and dial failover stay bounded.
const MaxMediaCDNIPs = 16

const mediaCDNIPHint = "download.media_cdn_ip must be one or more comma-separated IPv4 or IPv6 addresses without port or zone, for example 17.253.85.134 or 17.253.85.134, 17.253.85.138"

// ParseMediaCDNIPs validates and parses download.media_cdn_ip into a
// deduplicated slice of edge addresses preserving configured order.
// Empty input returns (nil, nil) and falls back to normal DNS resolution.
func ParseMediaCDNIPs(raw string) ([]netip.Addr, error) {
	if raw == "" {
		return nil, nil
	}
	if strings.TrimSpace(raw) != raw {
		return nil, fmt.Errorf("download.media_cdn_ip must not have leading or trailing spaces")
	}
	parts := strings.Split(raw, ",")
	if len(parts) > MaxMediaCDNIPs {
		return nil, fmt.Errorf("download.media_cdn_ip accepts at most %d addresses", MaxMediaCDNIPs)
	}
	addrs := make([]netip.Addr, 0, len(parts))
	seen := make(map[netip.Addr]struct{}, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			return nil, fmt.Errorf("%s", mediaCDNIPHint)
		}
		addr, err := netip.ParseAddr(token)
		if err != nil || addr.Zone() != "" || addr.IsUnspecified() {
			return nil, fmt.Errorf("%s", mediaCDNIPHint)
		}
		if _, dup := seen[addr]; dup {
			continue
		}
		seen[addr] = struct{}{}
		addrs = append(addrs, addr)
	}
	return addrs, nil
}

// ValidateMediaCDNIP validates download.media_cdn_ip. Empty input is allowed
// and falls back to normal DNS resolution.
func ValidateMediaCDNIP(raw string) error {
	_, err := ParseMediaCDNIPs(raw)
	return err
}

const catalogProxyHint = "catalog.proxy must be an http://, https://, socks5://, or socks5h:// URL with a host, for example socks5://127.0.0.1:40000"

// ParseCatalogProxy validates and parses catalog.proxy. Empty input returns
// (nil, nil), which leaves the transport on its default environment proxy
// behavior. Validation errors never echo the input so embedded proxy
// credentials cannot leak into logs or API responses.
func ParseCatalogProxy(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	if strings.TrimSpace(raw) != raw || strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return nil, fmt.Errorf("%s", catalogProxyHint)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s", catalogProxyHint)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("%s", catalogProxyHint)
	}
	if u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("%s", catalogProxyHint)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("%s", catalogProxyHint)
		}
	}
	u.Scheme = scheme
	u.Path = ""
	return u, nil
}

// RedactProxyURL hides the password component of a proxy URL with "..." while
// leaving unauthenticated proxy URLs (such as socks5://127.0.0.1:40000) intact.
func RedactProxyURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		if strings.Contains(raw, "@") {
			return "..."
		}
		return raw
	}
	if u.User == nil {
		if (u.Opaque != "" && strings.Contains(u.Opaque, "@")) || (!strings.Contains(raw, "://") && strings.Contains(raw, "@")) {
			return "..."
		}
		return raw
	}
	if _, hasPass := u.User.Password(); !hasPass {
		return raw
	}
	cp := *u
	cp.User = url.UserPassword(u.User.Username(), "...")
	return cp.String()
}

const (
	maxWrapperTimeoutSeconds    = 600
	maxWrapperRequestsPerSecond = 1000
)

// NormalizeWrapperConfig trims wrapper fields and splits any embedded URL
// userinfo (such as "https://<key>@wrapper.example.com") into Token when Token
// is empty.
func NormalizeWrapperConfig(w WrapperConfig) WrapperConfig {
	w.Address = strings.TrimRight(strings.TrimSpace(w.Address), "/")
	w.Token = strings.TrimSpace(w.Token)
	if w.Address != "" && !strings.Contains(w.Address, "://") {
		w.Address = "http://" + w.Address
	}
	if w.Address != "" {
		if u, err := url.Parse(w.Address); err == nil && u.User != nil {
			tok := strings.TrimSpace(u.User.Username())
			if tok == "" {
				if pw, ok := u.User.Password(); ok {
					tok = strings.TrimSpace(pw)
				}
			}
			if tok != "" && w.Token == "" {
				w.Token = tok
			}
			u.User = nil
			w.Address = strings.TrimRight(u.String(), "/")
		}
	}
	return w
}

// RedactWrapperAddress strips any embedded URL userinfo from a wrapper address
// so API keys never appear in GET /api/v1/config or logs.
func RedactWrapperAddress(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	hasScheme := strings.Contains(raw, "://")
	parseTarget := raw
	if !hasScheme {
		parseTarget = "http://" + raw
	}
	u, err := url.Parse(parseTarget)
	if err != nil {
		if strings.Contains(raw, "@") {
			return "..."
		}
		return raw
	}
	if u.User == nil {
		if u.Opaque != "" && strings.Contains(u.Opaque, "@") {
			return "..."
		}
		return strings.TrimRight(raw, "/")
	}
	cp := *u
	cp.User = nil
	redacted := strings.TrimRight(cp.String(), "/")
	if !hasScheme {
		redacted = strings.TrimPrefix(redacted, "http://")
	}
	return redacted
}

func validateWrapperConfig(w WrapperConfig) error {
	if w.TimeoutSeconds < 0 || w.TimeoutSeconds > maxWrapperTimeoutSeconds {
		return fmt.Errorf("wrapper.timeout_seconds must be between 0 and %d", maxWrapperTimeoutSeconds)
	}
	if w.MaxRequestsPerSecond < 0 || w.MaxRequestsPerSecond > maxWrapperRequestsPerSecond {
		return fmt.Errorf("wrapper.max_requests_per_second must be between 0 and %d", maxWrapperRequestsPerSecond)
	}
	addr := strings.TrimSpace(w.Address)
	if addr == "" {
		return nil
	}
	if strings.ContainsFunc(addr, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return fmt.Errorf("wrapper.address must be a valid http:// or https:// URL without spaces")
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil {
		return fmt.Errorf("wrapper.address is not a valid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("wrapper.address must be an http:// or https:// URL such as https://wrapper.example.com or http://127.0.0.1:12340")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("wrapper.address has invalid port %q", port)
		}
	}
	return nil
}

// IsPublicGlobalIP reports whether addr is a publicly routable global unicast
// IP address (rejecting loopback, private RFC1918/ULA, link-local / cloud
// metadata 169.254.0.0/16, CGNAT 100.64.0.0/10, multicast, and unspecified).
func IsPublicGlobalIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	if addr.Is4() {
		// Reject 0.0.0.0/8, RFC 6598 CGNAT (100.64.0.0/10), RFC 5737
		// documentation blocks (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24),
		// RFC 2544 benchmark (198.18.0.0/15), and RFC 1112 reserved (240.0.0.0/4).
		b := addr.As4()
		if b[0] == 0 || b[0] >= 240 {
			return false
		}
		if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
			return false
		}
		if b[0] == 192 && b[1] == 0 && b[2] == 2 {
			return false
		}
		if b[0] == 198 && (b[1] == 18 || b[1] == 19 || (b[1] == 51 && b[2] == 100)) {
			return false
		}
		if b[0] == 203 && b[1] == 0 && b[2] == 113 {
			return false
		}
	} else if addr.Is6() {
		// Reject NAT64 well-known prefix (64:ff9b::/96) and documentation (2001:db8::/32).
		b := addr.As16()
		if b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b &&
			b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 &&
			b[8] == 0 && b[9] == 0 && b[10] == 0 && b[11] == 0 {
			return false
		}
		if b[0] == 0x20 && b[1] == 0x01 && b[2] == 0x0d && b[3] == 0xb8 {
			return false
		}
	}
	return true
}

// ValidateALACRepairRemoteURL validates download.alac_repair_remote_url:
// empty is allowed (disabled); otherwise it must be a valid http:// or https://
// base URL without embedded credentials, query strings, fragments, malformed
// host labels, or zoned IP literals. Localhost, private LAN, Tailscale, and
// Fake-IP targets are permitted because this is a single-user configured
// endpoint protected by zero-trust local verification gates.
func ValidateALACRepairRemoteURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if strings.ContainsFunc(trimmed, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return fmt.Errorf("download.alac_repair_remote_url must be a valid http:// or https:// URL without spaces")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("download.alac_repair_remote_url is not a valid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("download.alac_repair_remote_url must be an http:// or https:// URL such as https://repair.example.com or http://127.0.0.1:8080")
	}
	if u.User != nil {
		return fmt.Errorf("download.alac_repair_remote_url must not contain embedded credentials; use download.alac_repair_remote_token instead")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("download.alac_repair_remote_url must not contain query parameters or fragments")
	}
	if strings.Contains(u.Host, `\`) || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("download.alac_repair_remote_url has invalid host or port")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("download.alac_repair_remote_url has invalid port %q", port)
		}
	}
	rawHost := strings.ToLower(u.Hostname())
	if strings.Contains(rawHost, "%") || strings.HasPrefix(rawHost, ".") || strings.Contains(rawHost, "..") {
		return fmt.Errorf("download.alac_repair_remote_url has invalid host %q", u.Hostname())
	}
	host := strings.TrimSuffix(rawHost, ".")
	if host == "" {
		return fmt.Errorf("download.alac_repair_remote_url has invalid host %q", u.Hostname())
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !addr.IsValid() || addr.Zone() != "" || rawHost != host {
			return fmt.Errorf("download.alac_repair_remote_url has invalid IP address %q", u.Hostname())
		}
	}
	return nil
}

// EmbeddedTagNames lists independently selectable tags in settings order.
// Cover art and lyrics have separate controls. Both containers use the
// Vorbis comment names as configuration keys.
func EmbeddedTagNames() []string {
	return []string{
		"TITLE", "ARTIST", "ALBUM", "ALBUMARTIST", "COMPOSER",
		"GENRE", "TRACKNUMBER", "TRACKTOTAL", "DISCNUMBER", "DISCTOTAL",
		"DATE", "RELEASETIME", "LABEL", "PUBLISHER", "PERFORMER",
		"ARTISTS", "ALBUMARTISTS", "ISRC", "UPC", "COPYRIGHT",
		"TITLESORT", "ARTISTSORT", "ALBUMSORT", "ALBUMARTISTSORT", "COMPOSERSORT",
		"ITUNESALBUMID", "ITUNESARTISTID", "ITUNESCATALOGID", "ITUNESADVISORY",
		"ALACBROKEN",
	}
}
