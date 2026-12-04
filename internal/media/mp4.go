package media

import (
	"bufio"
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
	ammp4 "github.com/AMDL-Web/amcore-go/mp4"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/zhaarey/go-mp4tag"
)

type MP4Processor struct {
	cfg config.Config
}

func newMP4Processor(cfg config.Config) *MP4Processor {
	return &MP4Processor{cfg: cfg}
}

// prepareDecryptedInit delegates init segment encryption stripping and sample
// entry collapsing to amcore-go/mp4.
func prepareDecryptedInit(init *mp4.InitSegment) error {
	_, err := ammp4.PrepareInit(init)
	return err
}

// encodeDecryptedFragment delegates per-fragment encryption stripping,
// trun.data_offset adjustment, and mdat encoding to amcore-go/mp4.
func encodeDecryptedFragment(w io.Writer, fi int, frag *mp4.Fragment, decrypted [][]byte) error {
	return ammp4.EncodeDecryptedFragment(w, fi, frag, decrypted)
}

// streamDecryptToWriter is the common fragment-at-a-time decrypt/remux loop.
// The production path connects it directly to ffmpeg's stdin so the decrypted
// fragmented MP4 never exists as either a whole-track []byte or an intermediate
// file, regardless of whether the encrypted input is memory- or disk-backed.
func (p *MP4Processor) streamDecryptToWriter(
	ctx context.Context,
	r io.Reader,
	w io.Writer,
	keys []string,
	decrypt func(key string, samples [][]byte) ([][]byte, error),
	onProgress func(consumed uint64),
) error {
	bw := bufio.NewWriterSize(w, 1<<20)
	br := bufio.NewReaderSize(r, 1<<20)

	var offset uint64
	init, offset, err := readInitSegment(br, offset)
	if err != nil {
		return fmt.Errorf("read init segment: %w", err)
	}
	if init == nil || init.Moov == nil {
		return errors.New("no moov box in init segment")
	}

	// Capture trex and the default sample-description index BEFORE
	// prepareDecryptedInit runs: collapseSampleEntries rewrites the trex default
	// index to 1, but the per-fragment key selection below needs the original
	// value so it picks the same key the buffered path would.
	var trex *mp4.TrexBox
	if init.Moov.Mvex != nil && len(init.Moov.Mvex.Trexs) > 0 {
		trex = init.Moov.Mvex.Trexs[0]
	}
	defaultDescIndex := 1
	if trex != nil && trex.DefaultSampleDescriptionIndex > 0 {
		defaultDescIndex = int(trex.DefaultSampleDescriptionIndex)
	}

	if err := prepareDecryptedInit(init); err != nil {
		return err
	}
	if err := init.Encode(bw); err != nil {
		return fmt.Errorf("encode init segment: %w", err)
	}

	fragCount, keyFallbacks, unkeyedDesc := 0, 0, 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var frag *mp4.Fragment
		frag, offset, err = readNextFragment(br, offset)
		if err != nil {
			return fmt.Errorf("read fragment: %w", err)
		}
		if frag == nil {
			break
		}
		full, err := frag.GetFullSamples(trex)
		if err != nil {
			return fmt.Errorf("get fragment samples: %w", err)
		}

		descIndex := defaultDescIndex
		if len(frag.Moof.Trafs) > 0 {
			tfhd := frag.Moof.Trafs[0].Tfhd
			if tfhd != nil && tfhd.HasSampleDescriptionIndex() {
				descIndex = int(tfhd.SampleDescriptionIndex)
			}
		}
		keyIndex := max(0, descIndex-1)
		if keyIndex >= len(keys) {
			// No key for this sample description: the first key is the only
			// guess, and the wrong one decrypts to garbage without an error.
			keyIndex = 0
			keyFallbacks++
			unkeyedDesc = descIndex
		}
		key := ""
		if len(keys) > 0 {
			key = keys[keyIndex]
		}

		sampleData := make([][]byte, len(full))
		for i := range full {
			sampleData[i] = full[i].Data
		}
		decrypted, err := decrypt(key, sampleData)
		if err != nil {
			return err
		}
		if len(decrypted) != len(full) {
			return fmt.Errorf("fragment %d: decrypted %d samples, want %d", fragCount, len(decrypted), len(full))
		}
		if err := encodeDecryptedFragment(bw, fragCount, frag, decrypted); err != nil {
			return err
		}
		fragCount++
		if onProgress != nil {
			onProgress(offset)
		}
	}
	if fragCount == 0 {
		return errors.New("no fragments extracted from media")
	}
	if keyFallbacks > 0 && len(keys) > 0 {
		logging.FromContext(ctx, nil).Warn("fragments name a sample description the stream has no key for; decrypted them with the first key",
			"fragments", keyFallbacks, "of", fragCount, "sample_description", unkeyedDesc, "keys", len(keys))
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	return nil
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
		"-y", "-f", "mp4", "-i", "pipe:0",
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

// streamDecryptToFlatFile decrypts and re-encodes one fragment at a time and
// feeds the resulting fragmented MP4 directly to ffmpeg over stdin. The caller
// supplies the encrypted checkpoint file; only the current encrypted and
// decrypted fragments are held in Go's heap. No dec-* or fix-*/in.m4a copy is
// made.
func (p *MP4Processor) streamDecryptToFlatFile(
	ctx context.Context,
	r io.Reader,
	outPath string,
	keys []string,
	decrypt func(key string, samples [][]byte) ([][]byte, error),
	onProgress func(consumed uint64),
	afterInput func(),
) error {
	return p.produceToFlatFile(ctx, outPath, func(w io.Writer) error {
		return p.streamDecryptToWriter(ctx, r, w, keys, decrypt, onProgress)
	}, afterInput)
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

func readInitSegment(r io.Reader, offset uint64) (*mp4.InitSegment, uint64, error) {
	return ammp4.ReadInitSegment(r, offset)
}

func readNextFragment(r io.Reader, offset uint64) (*mp4.Fragment, uint64, error) {
	return ammp4.ReadNextFragment(r, offset)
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
