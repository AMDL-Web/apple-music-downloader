package librarysync

import (
	"context"
	"errors"
	"fmt"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/jobs"
)

// maxClientErrorPasses is how many passes in a row one album's lookup may fail
// with a non-retryable client error (any 4xx other than 408 and 429) before the
// watcher skips it.
// Until then it stays pending and pins the anchor, because a pending album
// keeps every later addition "new" and resubmitted each pass.
const maxClientErrorPasses = 3

// submitAlbums adds the albums of new songs as album records, one per album
// however many of its songs are new (Submitter.AddAlbums, source
// library_sync). It returns the number of runs the add queued and a
// description of each album that was not consumed: one whose catalog link
// could not be resolved, or the albums of a batch the store failed to add. A
// library album with no catalog counterpart is consumed: it can never be
// added. So is an album removed from amdl, which the monitor does not add
// back.
//
// Each album is pinned to the storefront of the catalog link the account's
// library gave, else the account's region.
func (w *Watcher) submitAlbums(ctx context.Context, st *accountState, token, region string, added []applemusic.LibrarySong) (int, []string, error) {
	type albumInfo struct {
		name        string
		artist      string
		songs       int
		hasUploaded bool
	}
	order := make([]string, 0, len(added))
	albums := make(map[string]*albumInfo, len(added))
	for _, song := range added {
		if song.LibraryAlbumID == "" {
			st.logger.Warn("library song has no album; skipping", "song", song.Name, "song_id", song.ID)
			continue
		}
		// Skip withdrawn non-uploaded songs (no catalog pairing and not uploaded)
		// so they never trigger downloading an entire parent album.
		if !song.Uploaded && song.CatalogID == "" {
			st.logger.Info("library song is unavailable (not uploaded and no catalog id); skipping",
				"song", song.Name, "song_id", song.ID, "library_album_id", song.LibraryAlbumID)
			continue
		}
		info, seen := albums[song.LibraryAlbumID]
		if !seen {
			info = &albumInfo{name: song.AlbumName, artist: song.AlbumArtist}
			albums[song.LibraryAlbumID] = info
			order = append(order, song.LibraryAlbumID)
		}
		info.songs++
		if song.Uploaded {
			info.hasUploaded = true
		}
	}

	var pending []string
	describe := func(albumID, reason string) string {
		info := albums[albumID]
		return fmt.Sprintf("%q by %q (%s): %s", info.name, info.artist, albumID, reason)
	}
	storefront := region
	catalogIDs := make([]string, 0, len(order))
	catalogLibIDs := make([]string, 0, len(order))
	uploadedIDs := make([]string, 0, len(order))
	seen := map[string]bool{}

	// Optional batch lookup for library albums via GET /v1/me/library/albums?ids=...&include=catalog.
	// Any album omitted from the batch response (e.g. a chunk failed) falls back
	// to per-album LibraryAlbumCatalogURL so per-album retry/giveUp tracking is exact.
	type batchLibrary interface {
		LibraryAlbumsCatalogURLs(ctx context.Context, mediaUserToken string, libraryAlbumIDs []string) (map[string]string, error)
	}
	var batchURLs map[string]string
	if len(order) > 1 {
		if bl, ok := w.library.(batchLibrary); ok {
			if urls, err := bl.LibraryAlbumsCatalogURLs(ctx, token, order); err == nil {
				batchURLs = urls
			} else if stopAlbumLookup(err) {
				return 0, nil, fmt.Errorf("resolve library albums: %w", err)
			}
		}
	}

	for _, albumID := range order {
		info := albums[albumID]
		var (
			catalogURL string
			ok         bool
			err        error
		)
		if batched, hit := batchURLs[albumID]; hit {
			catalogURL, ok = batched, batched != ""
		} else {
			catalogURL, ok, err = w.library.LibraryAlbumCatalogURL(ctx, token, albumID)
		}
		if err != nil {
			if stopAlbumLookup(err) {
				return 0, nil, fmt.Errorf("resolve library album %s: %w", albumID, err)
			}
			if st.giveUpOnAlbum(albumID, err) {
				st.logger.Warn("library album lookup keeps failing with a client error; skipping it",
					"album", info.name, "artist", info.artist, "library_album_id", albumID, "passes", maxClientErrorPasses, "error", err)
				continue
			}
			st.logger.Warn("resolve library album failed; retrying next pass",
				"album", info.name, "artist", info.artist, "library_album_id", albumID, "error", err)
			pending = append(pending, describe(albumID, err.Error()))
			continue
		}
		st.forgetClientErrors(albumID)
		if !ok {
			if info.hasUploaded && applemusic.IsLibraryAlbumID(albumID) {
				if !seen[albumID] {
					seen[albumID] = true
					uploadedIDs = append(uploadedIDs, albumID)
					st.logger.Info("uploaded library addition detected",
						"album", info.name, "artist", info.artist, "new_songs", info.songs, "library_album_id", albumID)
				}
				continue
			}
			st.logger.Info("library album has no catalog entry; skipping",
				"album", info.name, "artist", info.artist, "library_album_id", albumID)
			continue
		}
		// The album record is keyed by its catalog id without the storefront.
		parsed, err := applemusic.ParseWithAlbumTrackMode(catalogURL, "album")
		if err != nil || parsed.Type != applemusic.TypeAlbum {
			st.logger.Warn("library album's catalog link is not an album link; skipping",
				"album", info.name, "artist", info.artist, "library_album_id", albumID, "url", catalogURL, "error", err)
			continue
		}
		if seen[parsed.ID] {
			continue
		}
		seen[parsed.ID] = true
		if parsed.Storefront != "" {
			storefront = parsed.Storefront
		}
		catalogIDs = append(catalogIDs, parsed.ID)
		catalogLibIDs = append(catalogLibIDs, albumID)
		st.logger.Info("library addition detected",
			"album", info.name, "artist", info.artist, "new_songs", info.songs, "album_id", parsed.ID)
	}
	queued := 0
	addedCount := 0
	submitBatch := func(batchRegion string, ids, libIDs []string) {
		if len(ids) == 0 {
			return
		}
		outcomes, err := w.jobs.AddAlbums(ctx, domain.SourceLibrarySync, batchRegion, ids)
		addedCount += len(outcomes)
		for i, id := range ids {
			outcome, done := outcomes[id]
			if !done {
				reason := "not added"
				if err != nil {
					reason = err.Error()
				}
				st.logger.Warn("library album not added; retrying next pass", "album_id", id, "error", reason)
				pending = append(pending, describe(libIDs[i], reason))
				continue
			}
			switch outcome {
			case jobs.AddQueued:
				queued++
			case jobs.AddTombstoned:
				st.logger.Info("library album was removed from amdl; not added again", "album_id", id)
			}
		}
	}
	// Submit uploaded library albums pinned to their owning account's region
	// separately from catalog albums so a catalog link in another storefront
	// can never re-pin uploaded personal albums.
	submitBatch(region, uploadedIDs, uploadedIDs)
	submitBatch(storefront, catalogIDs, catalogLibIDs)
	if addedCount > 0 {
		st.logger.Info("library sync added albums", "albums", addedCount, "queued", queued)
	}
	return queued, pending, nil
}

// These failures affect the whole pass. Retrying each album would hide
// the refused credential or keep sending requests during a cooldown.
func stopAlbumLookup(err error) bool {
	_, limited := applemusic.IsRateLimited(err)
	return limited || applemusic.IsUserTokenRejected(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// giveUpOnAlbum records a failed catalog lookup and reports whether the album
// should be skipped instead of left pending. Only a non-retryable error counts
// (a 4xx other than 408 and 429, see applemusic's NonRetryable marker), and
// only maxClientErrorPasses passes in a row. The caller already excluded
// account-wide failures. A transient album error resets the count.
func (st *accountState) giveUpOnAlbum(albumID string, err error) bool {
	var marker interface{ NonRetryable() bool }
	st.mu.Lock()
	defer st.mu.Unlock()
	if !errors.As(err, &marker) || !marker.NonRetryable() {
		delete(st.clientErrorPasses, albumID)
		return false
	}
	if st.clientErrorPasses == nil {
		st.clientErrorPasses = map[string]int{}
	}
	// The count stays at or above the limit, so an album given up on is skipped
	// again at once while another pending album still holds the anchor; a saved
	// anchor clears every count (clearClientErrors).
	st.clientErrorPasses[albumID]++
	return st.clientErrorPasses[albumID] >= maxClientErrorPasses
}

func (st *accountState) forgetClientErrors(albumID string) {
	st.mu.Lock()
	delete(st.clientErrorPasses, albumID)
	st.mu.Unlock()
}

// clearClientErrors drops every count once an anchor is saved: the albums
// counted are then below it, or forgotten by a re-anchor, and never looked up
// again.
func (st *accountState) clearClientErrors() {
	st.mu.Lock()
	st.clientErrorPasses = nil
	st.mu.Unlock()
}
