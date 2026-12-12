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
func (p *MP4Processor) writeMetadata(ctx context.Context, path string, song applemusic.Song, extra embeddedTags, cover []byte) error {
	rawAlbumArtist := firstNonEmpty(song.AlbumArtist, song.ArtistName)
	artist := formatArtistList(song.ArtistName, song.Artists, p.cfg.Download.ArtistSeparator)
	albumArtist := formatArtistList(rawAlbumArtist, song.AlbumArtists, p.cfg.Download.ArtistSeparator)
	custom := map[string]string{
		"PERFORMER":    song.ArtistName,
		"RELEASETIME":  song.ReleaseDate,
		"ISRC":         song.ISRC,
		"LABEL":        song.RecordLabel,
		"UPC":          song.UPC,
		mp4ReleaseType: extra.releaseType,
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
		Lyrics:          extra.lyrics,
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
		AlbumID:         int64(itunesTagID(ctx, "album_id", song.AlbumID)),
		ArtistID:        int64(itunesTagID(ctx, "artist_id", song.ArtistID)),
		CatalogID:       int64(itunesTagID(ctx, "song_id", song.ID)),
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
	return writeMP4MetadataContext(ctx, path, tags, p.cfg.Download.DisabledTags)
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

// itunesTagID converts a catalog ID for the int32 plID/atID/cnID fields.
// Catalog IDs are approaching 2^31-1; an ID that no longer fits is left out of
// the tags, which is logged at debug level so the omission is explainable.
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

func firstGenre(genres []string) string {
	if len(genres) == 0 {
		return ""
	}
	return genres[0]
}
