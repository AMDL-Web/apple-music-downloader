package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"amdl/internal/applemusic"
	"amdl/internal/logging"
)

type standaloneCoverState struct {
	mu      sync.Mutex
	handled map[string]struct{}
}

func newStandaloneCoverState() *standaloneCoverState {
	return &standaloneCoverState{handled: make(map[string]struct{})}
}

func (s *standaloneCoverState) wasHandled(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.handled[path]
	return ok
}

func (s *standaloneCoverState) markHandled(path string) {
	s.mu.Lock()
	s.handled[path] = struct{}{}
	s.mu.Unlock()
}

// savePlaylistCover writes cover.<ext> into playlistDir. replace writes over
// a file already there (a covers reset).
func (d *Downloader) savePlaylistCover(ctx context.Context, artworkURL, playlistDir string, replace bool) error {
	if artworkURL == "" {
		return nil
	}
	ext, err := standaloneCoverExt(d.cfg.Download.CoverFormat)
	if err != nil {
		return err
	}
	path := filepath.Join(playlistDir, "cover."+ext)
	if err := d.ensureStandaloneCover(withCoverCacheSkip(ctx), path, func(context.Context) (string, error) {
		return artworkURL, nil
	}, replace); err != nil {
		return fmt.Errorf("save playlist cover: %w", err)
	}
	return nil
}

func (d *Downloader) saveStandaloneCovers(ctx context.Context, song applemusic.Song, collectionType applemusic.URLType, storefront, albumDir, artistDir string) error {
	return d.saveStandaloneCoversWithNotify(ctx, song, collectionType, storefront, albumDir, artistDir, nil)
}

func (d *Downloader) saveStandaloneCoversWithNotify(ctx context.Context, song applemusic.Song, collectionType applemusic.URLType, storefront, albumDir, artistDir string, onPrimaryDone func()) error {
	signalPrimary := sync.OnceFunc(func() {
		if onPrimaryDone != nil {
			onPrimaryDone()
		}
	})
	defer signalPrimary()
	if !inLibrary(collectionType) {
		return nil
	}
	var (
		wg         sync.WaitGroup
		mu         sync.Mutex
		saveErrors []error
	)
	recordErr := func(err error) {
		mu.Lock()
		saveErrors = append(saveErrors, err)
		mu.Unlock()
	}
	if d.cfg.Download.SaveAlbumCover {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer signalPrimary()
			span := logging.BeginPerfSpan(ctx, d.logger, "save_album_cover")
			if err := d.saveAlbumCover(ctx, song, albumDir, false); err != nil {
				recordErr(standaloneCoverPhaseError{phase: "album_cover", err: err})
				span.End("err", err.Error())
			} else {
				span.End()
			}
		}()
	} else {
		signalPrimary()
	}
	if d.cfg.Download.SaveArtistCover && artistDir != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			span := logging.BeginPerfSpan(ctx, d.logger, "save_artist_cover")
			if err := d.saveArtistCover(ctx, song, storefront, artistDir, false); err != nil {
				recordErr(standaloneCoverPhaseError{phase: "artist_cover", err: err})
				span.End("err", err.Error())
			} else {
				span.End()
			}
		}()
	}
	if len(d.cfg.Download.MotionCoverFiles) > 0 && song.AlbumID != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			span := logging.BeginPerfSpan(ctx, d.logger, "save_motion_cover")
			if err := d.saveAlbumMotionCovers(ctx, storefront, song.AlbumID, albumDir, false); err != nil {
				recordErr(standaloneCoverPhaseError{phase: "motion_cover", err: err})
				span.End("err", err.Error())
			} else {
				span.End()
			}
		}()
	}
	wg.Wait()
	return errors.Join(saveErrors...)
}

// saveAlbumCover writes cover.<ext> into albumDir from song's album artwork.
func (d *Downloader) saveAlbumCover(ctx context.Context, song applemusic.Song, albumDir string, replace bool) error {
	ext, err := standaloneCoverExt(d.cfg.Download.CoverFormat)
	if err != nil {
		return err
	}
	artworkURL := firstNonEmpty(song.AlbumArtworkURL, song.ArtworkURL)
	if err := d.ensureStandaloneCover(ctx, filepath.Join(albumDir, "cover."+ext), func(context.Context) (string, error) {
		return artworkURL, nil
	}, replace); err != nil {
		return fmt.Errorf("save album cover: %w", err)
	}
	return nil
}

// saveArtistCover writes artist.<ext> into artistDir. The artist folder is
// the album artist's ({AlbumArtist}), so its picture is too, whichever add
// wrote the track.
func (d *Downloader) saveArtistCover(ctx context.Context, song applemusic.Song, storefront, artistDir string, replace bool) error {
	ext, err := standaloneCoverExt(d.cfg.Download.CoverFormat)
	if err != nil {
		return err
	}
	if err := d.ensureStandaloneCoverSource(withCoverCacheSkip(ctx), filepath.Join(artistDir, "artist."+ext), func(ctx context.Context) (standaloneCoverSource, error) {
		artistID, artworkURL, srcW, srcH := albumArtistCoverSource(song)
		if artworkURL == "" {
			if artistID == "" {
				return standaloneCoverSource{}, nil
			}
			artist, err := d.catalog.Artist(ctx, storefront, artistID)
			if err != nil {
				if isCatalogNotFound(err) {
					// Synthetic/compilation album artists (such as Apple's
					// Various Artists ID 80204262) and unindexed artists return
					// HTTP 404 from /catalog/{sf}/artists/{id}; treat that the
					// same as an artist with no photo rather than a cover error.
					return standaloneCoverSource{}, nil
				}
				return standaloneCoverSource{}, err
			}
			artworkURL = artist.ArtworkURL
			srcW, srcH = artist.ArtworkWidth, artist.ArtworkHeight
		}
		if artworkURL == "" {
			return standaloneCoverSource{}, nil
		}
		return standaloneCoverSource{
			url:  artworkURL,
			size: applemusic.ClampArtworkSize(artworkURL, d.cfg.Download.CoverSize, srcW, srcH),
		}, nil
	}, replace); err != nil {
		return fmt.Errorf("save artist cover: %w", err)
	}
	return nil
}

// albumArtistCoverSource resolves the catalog artist ID, artwork URL, and
// source dimensions for the album artist's folder ({AlbumArtist}/artist.<ext>).
// It only falls back to the track's own artist fields when the track belongs to
// the same artist as the album artist (matching IDs, or no AlbumArtistID with a
// matching or absent AlbumArtist name), preventing compilation albums whose
// AlbumArtistID is empty (such as JP "Various Artists" releases) from saving a
// single track artist's photo into the compilation folder.
func albumArtistCoverSource(song applemusic.Song) (artistID, artworkURL string, srcW, srcH int) {
	if song.AlbumArtistID != "" {
		artworkURL = song.AlbumArtistArtworkURL
		srcW, srcH = song.AlbumArtistArtworkWidth, song.AlbumArtistArtworkHeight
		if song.ArtistID == song.AlbumArtistID {
			if artworkURL == "" {
				artworkURL = song.ArtistArtworkURL
				srcW, srcH = song.ArtistArtworkWidth, song.ArtistArtworkHeight
			} else if (srcW == 0 || srcH == 0) && song.ArtistArtworkURL == artworkURL {
				srcW, srcH = song.ArtistArtworkWidth, song.ArtistArtworkHeight
			}
		}
		return song.AlbumArtistID, artworkURL, srcW, srcH
	}
	albumArtist := strings.TrimSpace(song.AlbumArtist)
	trackArtist := strings.TrimSpace(song.ArtistName)
	sameArtist := albumArtist == "" || strings.EqualFold(albumArtist, trackArtist)
	if song.AlbumArtistArtworkURL != "" {
		srcW, srcH = song.AlbumArtistArtworkWidth, song.AlbumArtistArtworkHeight
		if (srcW == 0 || srcH == 0) && sameArtist && song.ArtistArtworkURL == song.AlbumArtistArtworkURL {
			srcW, srcH = song.ArtistArtworkWidth, song.ArtistArtworkHeight
		}
		return "", song.AlbumArtistArtworkURL, srcW, srcH
	}
	if !sameArtist {
		return "", "", 0, 0
	}
	return song.ArtistID, song.ArtistArtworkURL, song.ArtistArtworkWidth, song.ArtistArtworkHeight
}

type standaloneCoverSource struct {
	url  string
	size string
}

// ensureStandaloneCover writes the cover at path unless a file is already
// there, or over it with replace. Every outcome is final for the job: the path
// is not tried again.
func (d *Downloader) ensureStandaloneCover(ctx context.Context, path string, resolveURL func(context.Context) (string, error), replace bool) error {
	return d.ensureStandaloneCoverSource(ctx, path, func(ctx context.Context) (standaloneCoverSource, error) {
		url, err := resolveURL(ctx)
		return standaloneCoverSource{url: url}, err
	}, replace)
}

func (d *Downloader) ensureStandaloneCoverSource(ctx context.Context, path string, resolve func(context.Context) (standaloneCoverSource, error), replace bool) error {
	// Reuse the process-wide keyed output locks: callers targeting the same
	// canonical path remain serialized, while unrelated album and artist covers
	// can resolve and download concurrently. Waiting is cancellation-aware.
	unlock, err := processOutputLocks.acquireContext(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()

	if d.standaloneCoverState != nil {
		if d.standaloneCoverState.wasHandled(path) {
			return nil
		}
		// Every outcome below is final for this job. A failed lookup or fetch has
		// already spent the configured retry budget; letting every remaining
		// track repeat it only amplifies pressure on the same upstream resource.
		defer d.standaloneCoverState.markHandled(path)
	}
	if !replace {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	src, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (standaloneCoverSource, error) {
		return resolve(ctx)
	}, nil)
	if err != nil {
		return err
	}
	if src.url == "" {
		return nil
	}
	coverSize := src.size
	if coverSize == "" {
		coverSize = d.cfg.Download.CoverSize
	}
	backend := d.backend()
	fetchCtx := ctx
	if d.cfg.Download.CoverFormat != d.cfg.Download.EffectiveEmbedCoverFormat() ||
		coverSize != d.cfg.Download.EffectiveEmbedCoverSize() {
		fetchCtx = withCoverCacheSkip(ctx)
	}
	data, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) ([]byte, error) {
		return backend.coverArt(fetchCtx, []string{src.url}, d.cfg.Download.CoverFormat, coverSize)
	}, nil)
	if err != nil {
		return err
	}
	if err := backend.mkdirAll(filepath.Dir(path)); err != nil {
		return err
	}
	// Atomic: the existence check above treats any file at path as done, so a
	// truncated cover must never be visible there.
	return backend.writeFile(ctx, path, data)
}

func standaloneCoverExt(format string) (string, error) {
	switch format {
	case "jpg", "jpg-100", "jpeg":
		return "jpg", nil
	case "png":
		return "png", nil
	default:
		return "", fmt.Errorf("unsupported cover format %q", format)
	}
}

type standaloneCoverPhaseError struct {
	phase string
	err   error
}

func (e standaloneCoverPhaseError) Error() string { return e.err.Error() }
func (e standaloneCoverPhaseError) Unwrap() error { return e.err }

// standaloneCoverErrorPhase returns the phase when err represents a single
// cover kind (album_cover, artist_cover, motion_cover), or "" when multiple
// distinct cover kinds failed together.
func standaloneCoverErrorPhase(err error) string {
	var phase string
	var walk func(error) bool
	walk = func(cur error) bool {
		if cur == nil {
			return true
		}
		if pe, ok := cur.(standaloneCoverPhaseError); ok {
			if phase == "" {
				phase = pe.phase
			} else if phase != pe.phase {
				phase = ""
				return false
			}
			return true
		}
		if joined, ok := cur.(interface{ Unwrap() []error }); ok {
			for _, sub := range joined.Unwrap() {
				if !walk(sub) {
					return false
				}
			}
			return true
		}
		if single, ok := cur.(interface{ Unwrap() error }); ok {
			return walk(single.Unwrap())
		}
		return true
	}
	walk(err)
	return phase
}
