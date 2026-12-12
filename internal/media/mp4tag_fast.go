package media

import (
	"context"
	"math"
	"os"

	"amdl/internal/limits"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// multiValueArtistCustomKeys are replaced (rather than appended to) during a
// full writeMetadata pass so re-tagging a file that already holds ARTISTS or
// ALBUMARTISTS never duplicates tail values or leaves stale entries behind.
var multiValueArtistCustomKeys = []string{"ARTISTS", "ALBUMARTISTS"}

// writeMP4Tags merges tags into path using amcore-hiro-go/mp4.WriteTags while
// preserving unspecified standard/custom atoms and any existing cnID atom.
func writeMP4Tags(path string, tags ammp4.TrackTags) error {
	return ammp4.WriteTags(context.Background(), path, tags, ammp4.TagWriteOptions{})
}

// writeMP4MetadataContext performs a full metadata write via
// amcore-hiro-go/mp4.WriteTags, replacing any pre-existing ARTISTS /
// ALBUMARTISTS freeform atoms while preserving unrelated custom atoms and
// existing cnID when tags.CatalogID <= 0.
func writeMP4MetadataContext(ctx context.Context, path string, tags ammp4.TrackTags) error {
	return ammp4.WriteTags(ctx, path, tags, ammp4.TagWriteOptions{
		ReplaceCustomKeys: multiValueArtistCustomKeys,
	})
}

// writeMP4LyricsWithLimit rewrites only the embedded lyrics atom while
// respecting streamLimit when a tail-moov file requires a streaming faststart
// remux.
func writeMP4LyricsWithLimit(ctx context.Context, path, lyrics string, streamLimit *limits.Semaphore) error {
	if streamLimit != nil {
		if st, err := ammp4.ProbeFaststart(path); err == nil && st.NeedsMigration() {
			release, err := streamLimit.Acquire(ctx)
			if err != nil {
				return err
			}
			defer release()
		}
	}
	return ammp4.WriteTags(ctx, path, ammp4.TrackTags{Lyrics: lyrics}, ammp4.TagWriteOptions{})
}

// writeMP4ReplayGainWithLimit upserts ReplayGain freeform atoms in place inside
// the MP4 faststart head slot (preserving all other tags and trak/udta/ludt),
// acquiring streamLimit only if a tail-moov file requires a streaming remux.
func writeMP4ReplayGainWithLimit(ctx context.Context, path string, rg replayGainTags, streamLimit *limits.Semaphore) error {
	custom := rg.mp4CustomMap()
	if len(custom) == 0 {
		return nil
	}
	if streamLimit != nil {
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
