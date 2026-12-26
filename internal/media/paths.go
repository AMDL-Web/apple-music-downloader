package media

import (
	"fmt"
	"path/filepath"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/outputrule"
	"amdl/internal/pathformat"
)

type pathTemplateContext struct {
	song            applemusic.Song
	collectionIndex int
	playlistName    string
	playlistID      string
	codec           string
	quality         string
	artistSeparator string
}

const maxSegmentBytes = pathformat.MaxSegmentBytes

func safeName(v string) string { return pathformat.Clean(v) }

// outputCodecAndExt returns the effective output codec id (used by {Codec},
// quality suffixes, and DB/UI display) and filename extension (".m4a" or
// ".flac") for a download stream of streamCodec under cfg.
func outputCodecAndExt(cfg config.DownloadConfig, streamCodec string) (outCodec, ext string) {
	c := strings.ToLower(strings.TrimSpace(streamCodec))
	if c == "flac" || (c == "alac" && cfg.LosslessFormat == config.LosslessFormatFLAC) {
		return "flac", ".flac"
	}
	if c == "mp3" {
		return "mp3", ".mp3"
	}
	return streamCodec, ".m4a"
}

// stripAudioExt strips a trailing ".m4a", ".flac", ".mp3", or ".m4v" extension
// (case-insensitive) from path.
func stripAudioExt(path string) string {
	ext := filepath.Ext(path)
	if strings.EqualFold(ext, ".m4a") || strings.EqualFold(ext, ".flac") || strings.EqualFold(ext, ".mp3") || strings.EqualFold(ext, ".m4v") {
		return path[:len(path)-len(ext)]
	}
	return path
}

// qualitySuffixedPath is where another quality of the track at mainPath
// lands: next to it, named after it plus " [CODEC label]", or
// " [CODEC]" without a label. The codec is in the suffix because aac and
// aac-binaural share a label. The base name is capped so the suffix always
// survives maxSegmentBytes.
func qualitySuffixedPath(mainPath, codec, label string) string {
	return qualitySuffixedPathWithExt(mainPath, codec, label, ".m4a")
}

func qualitySuffixedPathWithExt(mainPath, codec, label, ext string) string {
	if ext == "" {
		ext = ".m4a"
	}
	inner := strings.ToUpper(codec)
	if label != "" {
		inner += " " + label
	}
	suffix := " [" + safeName(inner) + "]"
	base := stripAudioExt(filepath.Base(mainPath))
	return filepath.Join(filepath.Dir(mainPath), pathformat.CleanCapped(base, maxSegmentBytes-len(suffix))+suffix+ext)
}

// fileNamesQuality reports whether the file-name segment of pattern names
// {Codec} or {Quality}; every quality is then named by the template, and no
// suffix is added.
func fileNamesQuality(pattern string) bool {
	return pathNamesQuality(pattern[strings.LastIndexByte(pattern, '/')+1:])
}

// A playlist or station can also use stream-specific fields in a directory.
func pathNamesQuality(pattern string) bool {
	return pathformat.References(pattern, "Codec", "Quality")
}

// outputPath expands the task type's path template into the final audio path
// (.m4a, or .flac when ALAC-to-FLAC conversion is active for an ALAC stream).
// The template is split on "/"; every segment is expanded and sanitized
// independently, so template values can never introduce extra directories.
// A song, album or artist track the job placed in the library takes
// libraryTrackPath instead (trackTarget.outputPath).
func outputPath(cfg config.Config, song applemusic.Song, collectionType applemusic.URLType, collectionIndex int, playlistName, playlistID, codec, quality string) string {
	return outputPathWithRules(cfg, nil, song, collectionType, collectionIndex, playlistName, playlistID, codec, quality)
}

func outputPathWithRules(cfg config.Config, rules *outputrule.Pipeline, song applemusic.Song, collectionType applemusic.URLType, collectionIndex int, playlistName, playlistID, codec, quality string) string {
	return outputPathWithRulesAndAlbumCount(cfg, rules, song, 0, collectionType, collectionIndex, playlistName, playlistID, codec, quality)
}

func outputPathWithRulesAndAlbumCount(cfg config.Config, rules *outputrule.Pipeline, song applemusic.Song, albumTrackCount int, collectionType applemusic.URLType, collectionIndex int, playlistName, playlistID, codec, quality string) string {
	if rules.AffectsPaths() {
		song = applyOutputToSongForPathsWithAlbumCount(rules, song, albumTrackCount)
	}
	outCodec, ext := outputCodecAndExt(cfg.Download, codec)
	if collectionType == applemusic.TypeVideo || song.IsMusicVideo() {
		outCodec = codec
		ext = ".m4v"
	}
	ctx := pathTemplateContext{
		song:            song,
		collectionIndex: collectionIndex,
		playlistName:    playlistName,
		playlistID:      playlistID,
		codec:           outCodec,
		quality:         quality,
		artistSeparator: cfg.Download.ArtistSeparator,
	}
	segments := strings.Split(pathPattern(cfg, collectionType), "/")
	parts := make([]string, 0, len(segments)+1)
	parts = append(parts, cfg.Download.DownloadsDir)
	for i, segment := range segments {
		name := safeName(formatPattern(segment, ctx))
		if i == len(segments)-1 {
			name += ext
		}
		parts = append(parts, name)
	}
	return filepath.Join(parts...)
}

func collectionFolderPath(cfg config.Config, song applemusic.Song, collectionType applemusic.URLType, name, id string) string {
	return collectionFolderPathWithRules(cfg, nil, song, collectionType, name, id)
}

func collectionFolderPathWithRules(cfg config.Config, rules *outputrule.Pipeline, song applemusic.Song, collectionType applemusic.URLType, name, id string) string {
	return filepath.Dir(outputPathWithRules(cfg, rules, song, collectionType, 1, name, id, "", ""))
}

func pathPattern(cfg config.Config, collectionType applemusic.URLType) string {
	switch collectionType {
	case applemusic.TypePlaylist:
		return cfg.Download.PlaylistPathFormat
	case applemusic.TypeStation:
		return cfg.Download.StationPathFormat
	case applemusic.TypeVideo:
		return cfg.Download.MusicVideoPathFormat
	default:
		return cfg.Download.LibraryPathFormat
	}
}

// inLibrary reports whether collectionType's tracks land in the library
// (download.library_path_format) rather than in a collection's own folder.
func inLibrary(collectionType applemusic.URLType) bool {
	return collectionType != applemusic.TypePlaylist && collectionType != applemusic.TypeStation && collectionType != applemusic.TypeVideo
}

func formatPattern(pattern string, ctx pathTemplateContext) string {
	values := ctx.values()
	return pathformat.Expand(pattern, values.Lookup)
}

func (ctx pathTemplateContext) values() pathformat.Values {
	s := ctx.song
	return pathformat.Values{
		ID: s.ID, Name: s.Name, ArtistName: formatArtistList(s.ArtistName, s.Artists, ctx.artistSeparator), ArtistID: s.ArtistID,
		AlbumName: s.AlbumName, AlbumID: s.AlbumID, AlbumArtist: formatArtistList(firstNonEmpty(s.AlbumArtist, s.ArtistName), s.AlbumArtists, ctx.artistSeparator), AlbumArtists: s.AlbumArtists,
		ReleaseDate: firstNonEmpty(s.AlbumRelease, s.ReleaseDate), UPC: s.UPC, Copyright: s.Copyright, RecordLabel: s.RecordLabel,
		SongNumber: ctx.collectionIndex, DiscNumber: s.DiscNumber, DiscCount: s.DiscCount, TrackNumber: s.TrackNumber, TrackCount: s.TrackCount,
		PlaylistName: ctx.playlistName, PlaylistID: ctx.playlistID, Quality: ctx.quality, Codec: ctx.codec,
		AppleDigitalMaster: s.AppleDigitalMaster, ContentRating: s.ContentRating,
	}
}

// qualityLabel is the {Quality} value of an enhanced codec: "24-bit/96 kHz"
// (integer kHz) when the manifest names a bit depth and sample rate, else
// "256Kbps" from the bandwidth. For Classic video assets it returns the video
// quality tier label (e.g. "1080p", "720p"). The strings end up in output paths.
func qualityLabel(info selectedMediaInfo) string {
	if info.Classic != nil && info.Classic.qualityLabel != "" {
		return info.Classic.qualityLabel
	}
	if info.BitDepth > 0 && info.SampleRate > 0 {
		return fmt.Sprintf("%d-bit/%d kHz", info.BitDepth, info.SampleRate/1000)
	}
	if info.Bandwidth > 0 {
		return fmt.Sprintf("%dKbps", info.Bandwidth/1000)
	}
	return ""
}

func formatArtistList(fallback string, artists []string, sep string) string {
	if sep != "" && len(artists) > 1 {
		return strings.Join(artists, sep)
	}
	return fallback
}

// aacLCQualityLabel is the {Quality} value of every AAC-LC download, which
// has no manifest to read a quality from. Like qualityLabel's formats it is
// part of on-disk names.
const aacLCQualityLabel = "256Kbps"

// lyricsSidecarPath is the lyrics file written next to outPath: <track>.ttml
// for the ttml format and <track>.lrc otherwise.
func lyricsSidecarPath(outPath, format string) string {
	ext := ".lrc"
	if format == "ttml" {
		ext = ".ttml"
	}
	return stripAudioExt(outPath) + ext
}
