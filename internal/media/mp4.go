package media

import (
	"context"
	"strconv"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/logging"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

type MP4Processor struct {
	cfg config.Config
}

func newMP4Processor(cfg config.Config) *MP4Processor {
	return &MP4Processor{cfg: cfg}
}

// writeMetadata writes the track's tags, lyrics and (when embed_cover is on)
// cover art into the MP4 at path.
func (p *MP4Processor) writeMetadata(ctx context.Context, path string, song applemusic.Song, lyrics string, cover []byte) error {
	return p.writeMetadataWithReplayGain(ctx, path, song, lyrics, cover, replayGainTags{})
}

func (p *MP4Processor) writeMetadataWithReplayGain(ctx context.Context, path string, song applemusic.Song, lyrics string, cover []byte, rg replayGainTags) error {
	return p.writeMetadataWithExtras(ctx, path, song, lyrics, cover, rg, "")
}

func (p *MP4Processor) writeMetadataWithExtras(ctx context.Context, path string, song applemusic.Song, lyrics string, cover []byte, rg replayGainTags, alacBroken string) error {
	return p.writeMetadataWithOptions(ctx, path, song, lyrics, cover, rg, alacBroken, 0)
}

func (p *MP4Processor) writeMetadataWithOptions(ctx context.Context, path string, song applemusic.Song, lyrics string, cover []byte, rg replayGainTags, alacBroken string, maxFreePadding int) error {
	rawAlbumArtist := firstNonEmpty(song.AlbumArtist, song.ArtistName)
	artist := formatArtistList(song.ArtistName, song.Artists, p.cfg.Download.ArtistSeparator)
	albumArtist := formatArtistList(rawAlbumArtist, song.AlbumArtists, p.cfg.Download.ArtistSeparator)
	custom := map[string]string{
		"PERFORMER":   song.ArtistName,
		"RELEASETIME": song.ReleaseDate,
		"ISRC":        song.ISRC,
		"LABEL":       song.RecordLabel,
		"UPC":         song.UPC,
	}
	if alacBroken != "" {
		custom[mp4ALACBrokenKey] = alacBroken
	}
	for k, v := range rg.mp4CustomMap() {
		custom[k] = v
	}
	multiCustom := map[string][]string{}
	setMultiValueCustom(multiCustom, "ARTISTS", song.Artists)
	setMultiValueCustom(multiCustom, "ALBUMARTISTS", song.AlbumArtists)
	tags := ammp4.TrackTags{
		Title:           song.Name,
		Artist:          artist,
		Album:           song.AlbumName,
		AlbumArtist:     albumArtist,
		Composer:        song.ComposerName,
		Genre:           firstGenre(song.GenreNames),
		Lyrics:          lyrics,
		TrackNumber:     song.TrackNumber,
		TrackTotal:      song.TrackCount,
		DiscNumber:      song.DiscNumber,
		DiscTotal:       song.DiscCount,
		Date:            firstNonEmpty(song.AlbumRelease, song.ReleaseDate),
		Copyright:       song.Copyright,
		Publisher:       song.RecordLabel,
		TitleSort:       song.Name,
		ArtistSort:      song.ArtistName,
		AlbumSort:       song.AlbumName,
		AlbumArtistSort: rawAlbumArtist,
		ComposerSort:    song.ComposerName,
		AlbumID:         itunesTagID64(ctx, "album_id", song.AlbumID),
		ArtistID:        int64(itunesTagID(ctx, "artist_id", song.ArtistID)),
		CatalogID:       int64(itunesTagID(ctx, "song_id", song.ID)),
		Compilation:     song.IsCompilation,
		Custom:          custom,
		MultiCustom:     multiCustom,
	}
	switch song.ContentRating {
	case "explicit":
		tags.Advisory = ammp4.AdvisoryExplicit
	case "clean":
		tags.Advisory = ammp4.AdvisoryClean
	default:
		tags.Advisory = ammp4.AdvisoryNone
	}
	if p.cfg.Download.EmbedCover && len(cover) > 0 {
		tags.Pictures = []ammp4.TrackPicture{{Format: ammp4.ImageAuto, Data: cover}}
	}
	return writeMP4MetadataContextWithPadding(ctx, path, tags, p.cfg.Download.DisabledTags, maxFreePadding)
}

// setMultiValueCustom records key as a multi-value iTunes freeform atom
// containing one UTF-8 data sub-atom per value (MusicBrainz Picard / TagLib
// convention) whenever values names more than one non-empty entry.
func setMultiValueCustom(multi map[string][]string, key string, values []string) {
	var clean []string
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			clean = append(clean, v)
		}
	}
	if len(clean) <= 1 {
		return
	}
	multi[key] = clean
}

// itunesTagID applies AMDL's signed 32-bit limit to atID and cnID.
// Omit values outside that range and log the reason at debug level.
func itunesTagID(ctx context.Context, field, value string) int32 {
	if value == "" {
		return 0
	}
	id, err := strconv.ParseInt(value, 10, 32)
	if err != nil {
		logging.FromContext(ctx, nil).Debug("catalog id does not fit the mp4 tag; omitted", "field", field, "value", value, "error", err)
		return 0
	}
	return int32(id)
}

// itunesTagID64 converts a catalog ID for the 64-bit plID field.
func itunesTagID64(ctx context.Context, field, value string) int64 {
	if value == "" {
		return 0
	}
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		logging.FromContext(ctx, nil).Debug("catalog id does not fit the 64-bit mp4 tag; omitted", "field", field, "value", value, "error", err)
		return 0
	}
	return id
}

func firstGenre(genres []string) string {
	for _, g := range genres {
		g = strings.TrimSpace(g)
		if g != "" && !strings.EqualFold(g, "Music") {
			return g
		}
	}
	for _, g := range genres {
		if g = strings.TrimSpace(g); g != "" {
			return g
		}
	}
	return ""
}
