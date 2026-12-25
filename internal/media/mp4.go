package media

import (
	"context"
	"strconv"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/logging"
	"amdl/internal/outputrule"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

type MP4Processor struct {
	cfg   config.Config
	rules *outputrule.Pipeline
}

func newMP4Processor(cfg config.Config) *MP4Processor {
	return newMP4ProcessorWithRules(cfg, nil)
}

func newMP4ProcessorWithRules(cfg config.Config, rules *outputrule.Pipeline) *MP4Processor {
	return &MP4Processor{cfg: cfg, rules: rules}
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
	return p.writeMetadataWithOptions(ctx, path, song, lyrics, cover, rg, tagRuleRuntime{alacBroken: alacBroken}, 0)
}

func (p *MP4Processor) writeMetadataWithOptions(ctx context.Context, path string, song applemusic.Song, lyrics string, cover []byte, rg replayGainTags, rt tagRuleRuntime, maxFreePadding int) error {
	ts := applyOutputRulesToTagSet(p.rules, p.cfg.Download, song, rt)
	custom := make(map[string]string, len(ts.Custom)+4)
	for k, v := range ts.Custom {
		if v != "" {
			custom[k] = v
		}
	}
	if rt.alacBroken != "" {
		hasBroken := false
		for k := range custom {
			if strings.EqualFold(k, mp4ALACBrokenKey) {
				hasBroken = true
				break
			}
		}
		if !hasBroken {
			custom[mp4ALACBrokenKey] = rt.alacBroken
		}
	}
	if rt.alacRepaired != "" {
		custom[mp4ALACRepairedKey] = rt.alacRepaired
	}
	for k, v := range rg.mp4CustomMap() {
		custom[k] = v
	}
	multiCustom := map[string][]string{}
	setMultiValueCustom(multiCustom, "ARTISTS", song.Artists)
	setMultiValueCustom(multiCustom, "ALBUMARTISTS", song.AlbumArtists)
	tags := ammp4.TrackTags{
		Title:           ts.Title,
		Artist:          ts.Artist,
		Album:           ts.Album,
		AlbumArtist:     ts.AlbumArtist,
		Composer:        ts.Composer,
		Genre:           ts.Genre,
		Lyrics:          lyrics,
		TrackNumber:     song.TrackNumber,
		TrackTotal:      song.TrackCount,
		DiscNumber:      song.DiscNumber,
		DiscTotal:       song.DiscCount,
		Date:            ts.Date,
		Copyright:       ts.Copyright,
		Publisher:       ts.Publisher,
		TitleSort:       ts.TitleSort,
		ArtistSort:      ts.ArtistSort,
		AlbumSort:       ts.AlbumSort,
		AlbumArtistSort: ts.AlbumArtistSort,
		ComposerSort:    ts.ComposerSort,
		AlbumID:         itunesTagID64(ctx, "album_id", song.AlbumID),
		ArtistID:        int64(itunesTagID(ctx, "artist_id", song.ArtistID)),
		CatalogID:       int64(itunesTagID(ctx, "song_id", song.ID)),
		Compilation:     song.IsCompilation,
		Custom:          custom,
		MultiCustom:     multiCustom,
	}
	if song.IsMusicVideo() {
		tags.MediaType = ammp4.MediaTypeMusicVideo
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
	// WriteTags preserves existing atoms that are absent from the write set.
	// Pass explicit removals to the same deletion path as disabled tags unless
	// a subsequent action has populated the key again.
	disabled := p.cfg.Download.DisabledTags
	disabled = disabled[:len(disabled):len(disabled)]
	for _, key := range ts.Removed {
		if ts.Get(key) == "" {
			disabled = append(disabled, key)
		}
	}
	return writeMP4MetadataContextWithPadding(ctx, path, tags, disabled, maxFreePadding)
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
