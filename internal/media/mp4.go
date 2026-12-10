package media

import (
	"context"
	"strconv"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/logging"
	"github.com/zhaarey/go-mp4tag"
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
	otherCustom := map[string][]string{}
	setMultiValueCustom(custom, otherCustom, "ARTISTS", song.Artists)
	setMultiValueCustom(custom, otherCustom, "ALBUMARTISTS", song.AlbumArtists)
	tags := &mp4tag.MP4Tags{
		Title:       song.Name,
		Artist:      artist,
		Album:       song.AlbumName,
		AlbumArtist: albumArtist,
		Composer:    song.ComposerName,
		CustomGenre: firstGenre(song.GenreNames),
		Lyrics:      lyrics,
		TrackNumber: int16(song.TrackNumber),
		TrackTotal:  int16(song.TrackCount),
		DiscNumber:  int16(song.DiscNumber),
		DiscTotal:   int16(song.DiscCount),
		Date:        firstNonEmpty(song.AlbumRelease, song.ReleaseDate),
		Copyright:   song.Copyright,
		Publisher:   song.RecordLabel,
		Custom:      custom,
		OtherCustom: otherCustom,
	}
	tags.TitleSort = song.Name
	tags.ArtistSort = song.ArtistName
	tags.AlbumSort = song.AlbumName
	tags.AlbumArtistSort = rawAlbumArtist
	tags.ComposerSort = song.ComposerName
	if song.ContentRating == "explicit" {
		tags.ItunesAdvisory = mp4tag.ItunesAdvisoryExplicit
	} else if song.ContentRating == "clean" {
		tags.ItunesAdvisory = mp4tag.ItunesAdvisoryClean
	} else {
		tags.ItunesAdvisory = mp4tag.ItunesAdvisoryNone
	}
	tags.ItunesAlbumID = itunesTagID(ctx, "album_id", song.AlbumID)
	tags.ItunesArtistID = itunesTagID(ctx, "artist_id", song.ArtistID)
	catalogID := itunesTagID(ctx, "song_id", song.ID)
	if p.cfg.Download.EmbedCover && len(cover) > 0 {
		tags.Pictures = []*mp4tag.MP4Picture{{Format: mp4tag.ImageTypeAuto, Data: cover}}
	}
	return writeMP4MetadataWithCatalogIDContext(ctx, path, tags, catalogID)
}

// setMultiValueCustom writes key as a single iTunes freeform atom containing
// one UTF-8 data sub-atom per value (MusicBrainz Picard / TagLib convention)
// whenever values names more than one non-empty entry.
func setMultiValueCustom(custom map[string]string, other map[string][]string, key string, values []string) {
	var clean []string
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			clean = append(clean, v)
		}
	}
	if len(clean) <= 1 {
		return
	}
	custom[key] = clean[0]
	other[key] = clean[1:]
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
