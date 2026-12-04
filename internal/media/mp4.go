package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/logging"
	"amdl/internal/sysproc"
	"github.com/zhaarey/go-mp4tag"
)

type MP4Processor struct {
	cfg config.Config
}

func newMP4Processor(cfg config.Config) *MP4Processor {
	return &MP4Processor{cfg: cfg}
}

// produceToFlatFile connects a plaintext fragmented-MP4 producer directly to
// ffmpeg's stdin and waits for the progressive M4A output to be finalized.
// StdinPipe deliberately provides kernel backpressure: if ffmpeg exits early,
// the producer's next write fails instead of an unbounded goroutine or buffer
// retaining a whole track. cmd.Wait is called on every path after Start, even
// when production, stdin close, or the context fails, so the child is reaped
// and both producer and ffmpeg failures remain in the returned error chain.
//
// afterInput is invoked only after the producer succeeded and stdin was closed,
// but before cmd.Wait. Callers use this exact boundary to publish remuxing while
// ffmpeg is flushing its muxer trailer rather than after remuxing has finished.
func (p *MP4Processor) produceToFlatFile(
	ctx context.Context,
	outPath string,
	produce func(io.Writer) error,
	afterInput func(),
) error {
	if produce == nil {
		return errors.New("nil streamed flatten producer")
	}
	cmd := exec.CommandContext(ctx, p.cfg.Tools.FFmpeg,
		"-y", "-threads", "1", "-f", "mp4", "-i", "pipe:0",
		"-fflags", "+bitexact", "-map_metadata", "0",
		"-c:a", "copy", "-c:v", "copy", "-f", "mp4", "-brand", "M4A ", outPath)
	sysproc.NoConsole(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open streamed flatten stdin: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("start streamed flatten: %w", err)
	}

	produceErr := produce(stdin)
	closeErr := stdin.Close()
	if produceErr == nil && closeErr == nil && afterInput != nil {
		afterInput()
	}
	waitErr := cmd.Wait()
	if waitErr != nil && ctx.Err() != nil {
		// CommandContext reports the process-level failure (usually signal:
		// killed). Preserve it while also making errors.Is(err, ctx.Err()) work
		// for callers deciding whether a retry should be suppressed.
		waitErr = fmt.Errorf("%w (process wait: %w)", ctx.Err(), waitErr)
	}

	if produceErr != nil && closeErr != nil {
		produceErr = fmt.Errorf("produce media: %w; close streamed flatten stdin: %w", produceErr, closeErr)
	} else if closeErr != nil {
		produceErr = fmt.Errorf("close streamed flatten stdin: %w", closeErr)
	}

	if produceErr != nil {
		if waitErr != nil {
			return fmt.Errorf("stream media: %w; streamed flatten: %w: %s", produceErr, waitErr, strings.TrimSpace(stderr.String()))
		}
		return produceErr
	}
	if waitErr != nil {
		return fmt.Errorf("streamed flatten: %w: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// checkIntegrityFile decodes the file at path completely with ffmpeg and
// returns nil only when ffmpeg exits cleanly and reports nothing. The error
// carries ffmpeg's own diagnostics, capped at maxToolDiagnosticBytes, because
// it becomes the item's error and the only clue to what was wrong.
func (p *MP4Processor) checkIntegrityFile(ctx context.Context, path string) error {
	cmd := exec.CommandContext(ctx, p.cfg.Tools.FFmpeg, "-nostdin", "-y", "-v", "error", "-threads", "1", "-i", path, "-c:a", "pcm_s16le", "-f", "null", "/dev/null")
	sysproc.NoConsole(cmd)
	out, err := cmd.CombinedOutput()
	diagnostic := toolDiagnostic(out)
	switch {
	case err != nil && diagnostic != "":
		return fmt.Errorf("ffmpeg decode: %w: %s", err, diagnostic)
	case err != nil:
		return fmt.Errorf("ffmpeg decode: %w", err)
	case diagnostic != "":
		return fmt.Errorf("ffmpeg decode reported errors: %s", diagnostic)
	}
	return nil
}

// maxToolDiagnosticBytes bounds the ffmpeg output kept in an error. A corrupt
// track can make ffmpeg print one line per damaged packet; the first lines say
// what is wrong and the item's error must stay readable.
const maxToolDiagnosticBytes = 1024

func toolDiagnostic(out []byte) string {
	text := strings.TrimSpace(string(out))
	if len(text) <= maxToolDiagnosticBytes {
		return text
	}
	return fmt.Sprintf("%s ... (%d more bytes)", trimToRuneBoundary(text, maxToolDiagnosticBytes), len(text)-maxToolDiagnosticBytes)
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
	return writeMP4MetadataWithCatalogID(path, tags, catalogID)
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
