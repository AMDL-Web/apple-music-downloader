package media

import (
	"context"
	"math"
	"os"
	"strings"

	"amdl/internal/limits"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// writeMP4Tags merges tags into path using amcore-hiro-go/mp4.WriteTags while
// preserving unspecified standard/custom atoms and any existing cnID atom.
func writeMP4Tags(path string, tags ammp4.TrackTags) error {
	return ammp4.WriteTags(context.Background(), path, tags, ammp4.TagWriteOptions{})
}

// A full write replaces the two multi-value artist credits even if they
// shrink to one name. Explicitly disabled fields must also be removed from
// the staged source, since WriteTags otherwise preserves unspecified atoms.
func writeMP4MetadataContextWithPadding(ctx context.Context, path string, tags ammp4.TrackTags, disabled []string, maxFreePadding int) error {
	opts := ammp4.TagWriteOptions{
		ReplaceCustomKeys:   []string{"ARTISTS", "ALBUMARTISTS"},
		MaxFreePaddingBytes: maxFreePadding,
	}
	for _, key := range disabled {
		var atom string
		switch key {
		case "TITLE":
			tags.Title, atom = "", "\xa9nam"
		case "ARTIST":
			tags.Artist, atom = "", "\xa9ART"
		case "ALBUM":
			tags.Album, atom = "", "\xa9alb"
		case "ALBUMARTIST":
			tags.AlbumArtist, atom = "", "aART"
		case "COMPOSER":
			tags.Composer, atom = "", "\xa9wrt"
		case "GENRE":
			tags.Genre, atom = "", "\xa9gen"
		case "TRACKNUMBER":
			tags.TrackNumber, atom = 0, "trkn"
		case "TRACKTOTAL":
			tags.TrackTotal, atom = 0, "trkn"
		case "DISCNUMBER":
			tags.DiscNumber, atom = 0, "disk"
		case "DISCTOTAL":
			tags.DiscTotal, atom = 0, "disk"
		case "DATE":
			tags.Date, atom = "", "\xa9day"
		case "COPYRIGHT":
			tags.Copyright, atom = "", "cprt"
		case "PUBLISHER":
			tags.Publisher, atom = "", "\xa9pub"
		case "TITLESORT":
			tags.TitleSort, atom = "", "sonm"
		case "ARTISTSORT":
			tags.ArtistSort, atom = "", "soar"
		case "ALBUMSORT":
			tags.AlbumSort, atom = "", "soal"
		case "ALBUMARTISTSORT":
			tags.AlbumArtistSort, atom = "", "soaa"
		case "COMPOSERSORT":
			tags.ComposerSort, atom = "", "soco"
		case "ITUNESALBUMID":
			tags.AlbumID, atom = 0, "plID"
		case "ITUNESARTISTID":
			tags.ArtistID, atom = 0, "atID"
		case "ITUNESCATALOGID":
			tags.CatalogID, atom = 0, "cnID"
		case "ITUNESADVISORY":
			tags.Advisory, atom = 0, "rtng"
		case flacALACBrokenKey:
			delete(tags.Custom, mp4ALACBrokenKey)
			delete(tags.Custom, key)
			opts.ReplaceCustomKeys = append(opts.ReplaceCustomKeys, mp4ALACBrokenKey)
			continue
		default:
			for k := range tags.Custom {
				if strings.EqualFold(k, key) {
					delete(tags.Custom, k)
					if k != key {
						opts.ReplaceCustomKeys = append(opts.ReplaceCustomKeys, k)
					}
				}
			}
			for k := range tags.MultiCustom {
				if strings.EqualFold(k, key) {
					delete(tags.MultiCustom, k)
				}
			}
			opts.ReplaceCustomKeys = append(opts.ReplaceCustomKeys, key)
			continue
		}
		// trkn and disk each pair a number with a total. WriteTags
		// re-encodes the pair when either half is still enabled.
		opts.DeleteAtoms = append(opts.DeleteAtoms, atom)
	}
	return ammp4.WriteTags(ctx, path, tags, opts)
}

// writeMP4LyricsWithLimit rewrites only the embedded lyrics atom while
// respecting streamLimit when a tail-moov file requires a streaming faststart
// remux. Concurrent writes to path are serialized via processOutputLocks.
func writeMP4LyricsWithLimit(ctx context.Context, path, lyrics string, streamLimit *limits.Semaphore) error {
	unlock, err := processOutputLocks.acquireContext(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	return writeMP4LyricsWithLimitLocked(ctx, path, lyrics, streamLimit)
}

// writeMP4LyricsWithLimitLocked requires the caller to hold processOutputLocks for path.
func writeMP4LyricsWithLimitLocked(ctx context.Context, path, lyrics string, streamLimit *limits.Semaphore) error {
	if streamLimit != nil {
		if st, err := ammp4.ProbeFaststart(path); err == nil && st.NeedsMigration() {
			release, err := streamLimit.Acquire(ctx)
			if err != nil {
				return err
			}
			defer release()
		}
	}
	opts := ammp4.TagWriteOptions{}
	if lyrics == "" {
		opts.DeleteAtoms = []string{"\xa9lyr"}
	}
	return ammp4.WriteTags(ctx, path, ammp4.TrackTags{Lyrics: lyrics}, opts)
}

// writeMP4ReplayGainWithLimit upserts ReplayGain freeform atoms in place inside
// the MP4 faststart head slot (preserving all other tags and trak/udta/ludt),
// acquiring streamLimit only if a tail-moov file requires a streaming remux.
func writeMP4ReplayGainWithLimit(ctx context.Context, path string, rg replayGainTags, streamLimit *limits.Semaphore) error {
	return writeMP4ReplayGainDirect(ctx, path, rg, streamLimit, false)
}

// writeMP4ReplayGainDirect writes ReplayGain tags to path, skipping the
// pre-write ProbeFaststart open when knownFaststart confirms the file was
// already written with a head faststart slot (e.g. freshly muxed in this run).
// Concurrent writes to path are serialized via processOutputLocks.
func writeMP4ReplayGainDirect(ctx context.Context, path string, rg replayGainTags, streamLimit *limits.Semaphore, knownFaststart bool) error {
	if len(rg.mp4CustomMap()) == 0 {
		return nil
	}
	unlock, err := processOutputLocks.acquireContext(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	return writeMP4ReplayGainDirectLocked(ctx, path, rg, streamLimit, knownFaststart)
}

// writeMP4ReplayGainDirectLocked requires the caller to hold processOutputLocks for path.
func writeMP4ReplayGainDirectLocked(ctx context.Context, path string, rg replayGainTags, streamLimit *limits.Semaphore, knownFaststart bool) error {
	custom := rg.mp4CustomMap()
	if len(custom) == 0 {
		return nil
	}
	if streamLimit != nil && !knownFaststart {
		if st, err := ammp4.ProbeFaststart(path); err == nil && st.NeedsMigration() {
			release, err := streamLimit.Acquire(ctx)
			if err != nil {
				return err
			}
			defer release()
		}
	}
	return ammp4.WriteTags(ctx, path, ammp4.TrackTags{Custom: custom}, ammp4.TagWriteOptions{})
}

// readMP4Lyrics reads the embedded iTunes lyrics atom (moov.udta.meta.ilst.©lyr)
// directly via ReadAt without loading the full moov box or embedded artwork.
// ok is true when the file's MP4 box structure was read cleanly (returning ""
// when no ©lyr atom is present); ok is false on unreadable/non-standard layouts.
func readMP4Lyrics(path string) (lyrics string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return "", false
	}
	lyrics, err = ammp4.ReadLyrics(f, stat.Size())
	if err != nil {
		return "", false
	}
	return lyrics, true
}

// readMP4CatalogID returns the 32-bit iTunes cnID catalog track ID stored in
// path, or 0 when absent or outside the positive int32 range.
func readMP4CatalogID(path string) int32 {
	id := readMP4CatalogID64(path)
	if id <= 0 || id > math.MaxInt32 {
		return 0
	}
	return int32(id)
}

// readMP4CatalogID64 returns the iTunes cnID catalog track ID (32-bit or 64-bit)
// stored in path via header-only ReadAt, or 0 when absent.
func readMP4CatalogID64(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return 0
	}
	id, ok, err := ammp4.ReadCatalogID(f, stat.Size())
	if err != nil || !ok || id <= 0 {
		return 0
	}
	return id
}
