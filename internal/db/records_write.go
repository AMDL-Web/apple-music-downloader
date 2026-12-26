package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
)

// ErrRunActive is returned by writes a running or queued run of the record
// would race with: reset and delete. Pause the record first.
var ErrRunActive = errors.New("record has an active run")

// ErrAlbumExists prevents a create-only request from changing existing overrides.
var ErrAlbumExists = errors.New("album record already exists")

// AlbumAdd is one add of an album record: an album link, a search hit, the
// library monitor, an artist link, or a song whose album is known.
type AlbumAdd struct {
	CreateOnly bool
	ID         string
	// WantedAll marks the whole album wanted; otherwise only SongIDs are.
	WantedAll bool
	// SongIDs are tracks wanted one by one. A song not yet in the track list
	// gets a placeholder row the first read fills in or marks unavailable.
	SongIDs []string
	Source  domain.RecordSource
	// Priority is the record's class (domain.PriorityManual or PriorityAuto);
	// zero means manual. An existing record keeps the higher class.
	Priority int
	// Overrides replaces the record's overrides on a new record and on a
	// manual add while no main slot is done and no confirmed replacement
	// still depends on the record's settings.
	Overrides *config.DownloadOverrides
	// Paused sets the record's paused flag when non-nil; nil leaves an
	// existing record's flag alone and makes a new one unpaused.
	Paused *bool
	// Storefront is the pin of a new record (pinned_storefront): the
	// storefront its runs read it in. An existing record keeps its pin,
	// unless its storefront did not have it (catalog_state not ok): an add
	// naming a storefront moves it there.
	Storefront string
	Now        time.Time
}

// PlaylistAdd is one add of a catalog playlist record.
type PlaylistAdd struct {
	ID        string
	Source    domain.RecordSource
	Priority  int
	Overrides *config.DownloadOverrides
	Paused    *bool
	// Storefront is the pin of a new record, as AlbumAdd's.
	Storefront string
	Now        time.Time
}

// MusicVideoAdd is one add of a catalog music-video record.
type MusicVideoAdd struct {
	ID         string
	Source     domain.RecordSource
	Priority   int
	Overrides  *config.DownloadOverrides
	Paused     *bool
	Storefront string
	Now        time.Time
}

// AddAlbum creates or extends an album record in one transaction: the record
// row, the wanted tracks, a pending main slot for each wanted, available
// track that has none, the source, and the rollup. Any add other than the
// library monitor's clears the album's tombstone. The record is left
// unresolved when it is new; ApplyAlbumRead resolves it.
func (s *Store) AddAlbum(ctx context.Context, add AlbumAdd) (domain.Album, error) {
	return withTx(ctx, s.db, func(tx *sql.Tx) (domain.Album, error) {
		if add.CreateOnly {
			if _, err := getAlbum(ctx, tx, add.ID); err == nil {
				return domain.Album{}, ErrAlbumExists
			} else if !errors.Is(err, ErrRecordNotFound) {
				return domain.Album{}, err
			}
		}
		if err := upsertRecord(ctx, tx, domain.ResourceAlbum, add.ID, add.Source, add.Priority, add.Overrides, add.Paused, add.Storefront, add.Now); err != nil {
			return domain.Album{}, err
		}
		stamp := formatTime(add.Now)
		if add.WantedAll {
			if _, err := tx.ExecContext(ctx, `UPDATE albums SET wanted_all = 1 WHERE id = ?`, add.ID); err != nil {
				return domain.Album{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE tracks SET wanted = 1 WHERE album_id = ?`, add.ID); err != nil {
				return domain.Album{}, err
			}
		}
		if len(add.SongIDs) > 0 {
			stmt, err := tx.PrepareContext(ctx, `INSERT INTO tracks(album_id, song_id, wanted) VALUES(?, ?, 1)
				ON CONFLICT(album_id, song_id) DO UPDATE SET wanted = 1`)
			if err != nil {
				return domain.Album{}, err
			}
			defer stmt.Close()
			for _, songID := range add.SongIDs {
				if _, err := stmt.ExecContext(ctx, add.ID, songID); err != nil {
					return domain.Album{}, fmt.Errorf("want song %s of album %s: %w", songID, add.ID, err)
				}
			}
		}
		if err := ensureMainSlots(ctx, tx, domain.ResourceAlbum, add.ID, stamp); err != nil {
			return domain.Album{}, err
		}
		if err := recomputeRollup(ctx, tx, domain.ResourceAlbum, add.ID, add.Now); err != nil {
			return domain.Album{}, err
		}
		return getAlbum(ctx, tx, add.ID)
	})
}

// AddPlaylist creates or updates a playlist record, as AddAlbum does.
func (s *Store) AddPlaylist(ctx context.Context, add PlaylistAdd) (domain.Playlist, error) {
	return withTx(ctx, s.db, func(tx *sql.Tx) (domain.Playlist, error) {
		if err := upsertRecord(ctx, tx, domain.ResourcePlaylist, add.ID, add.Source, add.Priority, add.Overrides, add.Paused, add.Storefront, add.Now); err != nil {
			return domain.Playlist{}, err
		}
		if err := ensureMainSlots(ctx, tx, domain.ResourcePlaylist, add.ID, formatTime(add.Now)); err != nil {
			return domain.Playlist{}, err
		}
		if err := recomputeRollup(ctx, tx, domain.ResourcePlaylist, add.ID, add.Now); err != nil {
			return domain.Playlist{}, err
		}
		return getPlaylist(ctx, tx, add.ID)
	})
}

// AddMusicVideo creates or updates a music-video record, as AddPlaylist does.
func (s *Store) AddMusicVideo(ctx context.Context, add MusicVideoAdd) (domain.MusicVideo, error) {
	return withTx(ctx, s.db, func(tx *sql.Tx) (domain.MusicVideo, error) {
		if err := upsertRecord(ctx, tx, domain.ResourceMusicVideo, add.ID, add.Source, add.Priority, add.Overrides, add.Paused, add.Storefront, add.Now); err != nil {
			return domain.MusicVideo{}, err
		}
		if err := ensureMainSlots(ctx, tx, domain.ResourceMusicVideo, add.ID, formatTime(add.Now)); err != nil {
			return domain.MusicVideo{}, err
		}
		if err := recomputeRollup(ctx, tx, domain.ResourceMusicVideo, add.ID, add.Now); err != nil {
			return domain.MusicVideo{}, err
		}
		return getMusicVideo(ctx, tx, add.ID)
	})
}

// Resetting the last done main slot drops tracks_done to zero. Its replacement
// still uses the saved overrides, even while claimed or outside the track list.
const manualAddCanOverride = `tracks_done = 0 AND NOT EXISTS (
	SELECT 1 FROM files WHERE owner_kind = ? AND owner_id = ? AND replace_pending = 1)`

// ManualAddCanOverride reports whether a manual add may change the record's
// settings. Use the upsert predicate when validating slots before the add.
func (s *Store) ManualAddCanOverride(ctx context.Context, kind domain.ResourceKind, id string) (bool, error) {
	table, err := recordTable(kind)
	if err != nil {
		return false, err
	}
	var allowed bool
	err = s.readDB.QueryRowContext(ctx, `SELECT `+manualAddCanOverride+` FROM `+table+` WHERE id = ?`, string(kind), id, id).Scan(&allowed)
	return allowed, err
}

func upsertRecord(ctx context.Context, tx *sql.Tx, kind domain.ResourceKind, id string, source domain.RecordSource,
	priority int, overrides *config.DownloadOverrides, paused *bool, pin string, now time.Time) error {
	if id == "" {
		return fmt.Errorf("add %s: empty id", kind)
	}
	if source == "" {
		return fmt.Errorf("add %s %s: empty source", kind, id)
	}
	table, err := recordTable(kind)
	if err != nil {
		return err
	}
	if priority == 0 {
		priority = domain.PriorityManual
	}
	encoded, err := encodeOverrides(overrides)
	if err != nil {
		return err
	}
	stamp := formatTime(now)
	newPaused := paused != nil && *paused
	_, err = tx.ExecContext(ctx, `INSERT INTO `+table+`(id, paused, priority, overrides, pinned_storefront, added_at, updated_at, activity_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, COALESCE((SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = ? AND a.resource_id = ?), ?))
		ON CONFLICT(id) DO UPDATE SET
			paused = CASE WHEN ? THEN excluded.paused ELSE paused END,
			priority = MIN(priority, excluded.priority),
			overrides = CASE WHEN ? AND `+manualAddCanOverride+` THEN excluded.overrides ELSE overrides END,
			pinned_storefront = CASE WHEN excluded.pinned_storefront <> '' AND catalog_state <> 'ok' THEN excluded.pinned_storefront ELSE pinned_storefront END,
			updated_at = excluded.updated_at`,
		id, newPaused, priority, encoded, strings.ToLower(pin), stamp, stamp, string(kind), id, stamp,
		paused != nil, source == domain.SourceManual, string(kind), id)
	if err != nil {
		return fmt.Errorf("add %s %s: %w", kind, id, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO resource_sources(resource_kind, resource_id, source, added_at) VALUES(?, ?, ?, ?)`,
		string(kind), id, string(source), stamp); err != nil {
		return fmt.Errorf("add source of %s %s: %w", kind, id, err)
	}
	if source != domain.SourceLibrarySync {
		if _, err := tx.ExecContext(ctx, `DELETE FROM deleted_resources WHERE resource_kind = ? AND resource_id = ?`, string(kind), id); err != nil {
			return fmt.Errorf("clear tombstone of %s %s: %w", kind, id, err)
		}
	}
	return nil
}

// ensureMainSlots gives every wanted, available track of the record a main
// slot, pending, unless it has one.
func ensureMainSlots(ctx context.Context, tx *sql.Tx, kind domain.ResourceKind, id, stamp string) error {
	var query string
	switch kind {
	case domain.ResourceAlbum:
		query = `INSERT OR IGNORE INTO files(owner_kind, owner_id, song_id, slot, audio_state, updated_at)
			SELECT 'album', album_id, song_id, 'main', 'pending', ? FROM tracks
			WHERE album_id = ? AND wanted = 1 AND availability = 'available'`
	case domain.ResourcePlaylist:
		query = `INSERT OR IGNORE INTO files(owner_kind, owner_id, song_id, slot, audio_state, updated_at)
			SELECT 'playlist', playlist_id, song_id, 'main', 'pending', ? FROM playlist_tracks
			WHERE playlist_id = ? AND removed_at IS NULL AND availability = 'available'`
	case domain.ResourceMusicVideo:
		query = `INSERT OR IGNORE INTO files(owner_kind, owner_id, song_id, slot, audio_state, updated_at)
			SELECT 'music-video', id, id, 'main', 'pending', ? FROM music_videos
			WHERE id = ?`
	default:
		return fmt.Errorf("unknown record kind %q", kind)
	}
	if _, err := tx.ExecContext(ctx, query, stamp, id); err != nil {
		return fmt.Errorf("plan main slots of %s %s: %w", kind, id, err)
	}
	return nil
}

// AlbumRead is a track-list read of an album made in the account storefront.
type AlbumRead struct {
	// Album carries the metadata columns: Name through ContentRating,
	// Artwork and ReleaseTrackCount. Its other fields are ignored.
	Album      domain.Album
	Tracks     []domain.Track
	Storefront string
	Now        time.Time
}

// ApplyAlbumRead refreshes an album record from a read in one transaction:
// metadata, the track list (a new track is wanted when the whole album is,
// a listed one is available at its list position, an unlisted one becomes
// unavailable and keeps its row and files), withheld_count, the main slots
// and the rollup. The record becomes resolved and its catalog_state ok.
func (s *Store) ApplyAlbumRead(ctx context.Context, read AlbumRead) error {
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		a := read.Album
		// A track-list read carries no animated cover; keep the one the
		// motion-artwork backfill stored (SetAlbumMotionArtwork).
		if a.Artwork.MotionSquareURL == "" && a.Artwork.MotionTallURL == "" {
			var stored string
			if err := tx.QueryRowContext(ctx, `SELECT artwork FROM albums WHERE id = ?`, a.ID).Scan(&stored); err == nil {
				if prev, err := decodeArtwork(stored); err == nil {
					keepMotion(&a.Artwork, prev)
				}
			}
		}
		artwork, err := json.Marshal(a.Artwork)
		if err != nil {
			return struct{}{}, err
		}
		stamp := formatTime(read.Now)
		withheld := max(a.ReleaseTrackCount-len(read.Tracks), 0)
		res, err := tx.ExecContext(ctx, `UPDATE albums SET name = ?, artist_name = ?, artist_id = ?, artist_url = ?, release_date = ?, genre = ?,
				upc = ?, content_rating = ?, artwork = ?, release_track_count = ?, withheld_count = ?, storefront_read = ?,
				catalog_state = 'ok', resolved_at = ?, refreshed_at = ?, updated_at = ?
			WHERE id = ?`,
			a.Name, a.ArtistName, a.ArtistID, a.ArtistURL, a.ReleaseDate, a.Genre, a.UPC, a.ContentRating, string(artwork),
			a.ReleaseTrackCount, withheld, read.Storefront, stamp, stamp, stamp, a.ID)
		if err := requireRow(res, err); err != nil {
			return struct{}{}, err
		}
		if err := syncAlbumTracks(ctx, tx, a.ID, read.Tracks); err != nil {
			return struct{}{}, err
		}
		if err := ensureMainSlots(ctx, tx, domain.ResourceAlbum, a.ID, stamp); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, recomputeRollup(ctx, tx, domain.ResourceAlbum, a.ID, read.Now)
	})
	return err
}

// A read only owns the catalog fields and list position. Preserve explicit
// song selections (including placeholders); only new rows inherit wanted_all.
func syncAlbumTracks(ctx context.Context, tx *sql.Tx, id string, tracks []domain.Track) error {
	var wantedAll bool
	if err := tx.QueryRowContext(ctx, `SELECT wanted_all FROM albums WHERE id = ?`, id).Scan(&wantedAll); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, albumTracksSQL, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	current := make(map[string]domain.Track, len(tracks))
	for rows.Next() {
		tr, err := scanAlbumTrack(rows)
		if err != nil {
			return err
		}
		current[tr.SongID] = tr
	}
	if err := rows.Err(); err != nil {
		return err
	}

	insert, err := tx.PrepareContext(ctx, `INSERT INTO tracks(album_id, song_id, kind, disc_number, track_number, song_number,
		name, artist_name, artwork_url, duration_ms, has_lyrics, isrc, list_position, availability, wanted)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'available', ?)`)
	if err != nil {
		return err
	}
	defer insert.Close()
	update, err := tx.PrepareContext(ctx, `UPDATE tracks SET kind = ?, disc_number = ?, track_number = ?, song_number = ?,
		name = ?, artist_name = ?, artwork_url = ?, duration_ms = ?, has_lyrics = ?, isrc = ?, list_position = ?, availability = 'available'
		WHERE album_id = ? AND song_id = ?`)
	if err != nil {
		return err
	}
	defer update.Close()

	// As with the old sequential upserts, the last occurrence wins. Compare
	// only that occurrence so an unchanged duplicate never causes a write.
	last := make(map[string]int, len(tracks))
	for i, tr := range tracks {
		last[tr.SongID] = i
	}
	for i, tr := range tracks {
		if last[tr.SongID] != i {
			continue
		}
		prev, exists := current[tr.SongID]
		delete(current, tr.SongID)
		if tr.ArtworkURL == "" {
			tr.ArtworkURL = prev.ArtworkURL
		}
		tr.AlbumID, tr.Kind, tr.ListPosition, tr.Availability, tr.Wanted = id, tr.MediaKind(), i+1, domain.Available, prev.Wanted
		switch {
		case !exists:
			_, err = insert.ExecContext(ctx, id, tr.SongID, tr.Kind, tr.DiscNumber, tr.TrackNumber, tr.SongNumber,
				tr.Name, tr.ArtistName, tr.ArtworkURL, tr.DurationMS, tr.HasLyrics, tr.ISRC, tr.ListPosition, wantedAll)
		case tr != prev:
			_, err = update.ExecContext(ctx, tr.Kind, tr.DiscNumber, tr.TrackNumber, tr.SongNumber,
				tr.Name, tr.ArtistName, tr.ArtworkURL, tr.DurationMS, tr.HasLyrics, tr.ISRC, tr.ListPosition, id, tr.SongID)
		}
		if err != nil {
			return fmt.Errorf("store track %s of album %s: %w", tr.SongID, id, err)
		}
	}
	// What remains was not listed in this complete read.
	for song, tr := range current {
		if tr.Availability != domain.Unavailable {
			if _, err := tx.ExecContext(ctx, `UPDATE tracks SET availability = 'unavailable' WHERE album_id = ? AND song_id = ?`, id, song); err != nil {
				return err
			}
		}
	}
	return nil
}

// PlaylistRead is a track-list read of a playlist made in the account
// storefront.
type PlaylistRead struct {
	// Playlist carries Name, CuratorName, Artwork and LastModified.
	Playlist   domain.Playlist
	Tracks     []domain.PlaylistTrack
	Storefront string
	Now        time.Time
}

// ApplyPlaylistRead refreshes a playlist record from a read in one
// transaction, as ApplyAlbumRead does. Every listed song is wanted, at its
// Position (its 1-based index in Tracks when zero), with the availability the
// read gives it (available when empty). A song gone from the list gets removed_at and keeps its row and
// files; one that comes back loses it.
func (s *Store) ApplyPlaylistRead(ctx context.Context, read PlaylistRead) error {
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		p := read.Playlist
		artwork, err := json.Marshal(p.Artwork)
		if err != nil {
			return struct{}{}, err
		}
		stamp := formatTime(read.Now)
		res, err := tx.ExecContext(ctx, `UPDATE playlists SET name = ?, curator_name = ?, artwork = ?, last_modified = ?, storefront_read = ?,
				catalog_state = 'ok', resolved_at = ?, refreshed_at = ?, updated_at = ?
			WHERE id = ?`,
			p.Name, p.CuratorName, string(artwork), p.LastModified, read.Storefront, stamp, stamp, stamp, p.ID)
		if err := requireRow(res, err); err != nil {
			return struct{}{}, err
		}
		if err := syncPlaylistTracks(ctx, tx, p.ID, read.Tracks, stamp); err != nil {
			return struct{}{}, err
		}
		if err := ensureMainSlots(ctx, tx, domain.ResourcePlaylist, p.ID, stamp); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, recomputeRollup(ctx, tx, domain.ResourcePlaylist, p.ID, read.Now)
	})
	return err
}

func syncPlaylistTracks(ctx context.Context, tx *sql.Tx, id string, tracks []domain.PlaylistTrack, stamp string) error {
	rows, err := tx.QueryContext(ctx, playlistTracksSQL, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	type storedTrack struct {
		track   domain.PlaylistTrack
		removed bool
	}
	current := make(map[string]storedTrack, len(tracks))
	for rows.Next() {
		tr, removed, err := scanPlaylistTrack(rows)
		if err != nil {
			return err
		}
		current[tr.SongID] = storedTrack{tr, removed.Valid}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	insert, err := tx.PrepareContext(ctx, `INSERT INTO playlist_tracks(playlist_id, song_id, kind, position, name, artist_name, album_name,
		artwork_url, duration_ms, has_lyrics, availability) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer insert.Close()
	update, err := tx.PrepareContext(ctx, `UPDATE playlist_tracks SET kind = ?, position = ?, name = ?, artist_name = ?, album_name = ?,
		artwork_url = ?, duration_ms = ?, has_lyrics = ?, availability = ?, removed_at = NULL WHERE playlist_id = ? AND song_id = ?`)
	if err != nil {
		return err
	}
	defer update.Close()

	last := make(map[string]int, len(tracks))
	for i, tr := range tracks {
		last[tr.SongID] = i
	}
	for i, tr := range tracks {
		if last[tr.SongID] != i {
			continue
		}
		prev, exists := current[tr.SongID]
		delete(current, tr.SongID)
		if tr.ArtworkURL == "" {
			tr.ArtworkURL = prev.track.ArtworkURL
		}
		tr.PlaylistID, tr.Kind, tr.RemovedAt = id, tr.MediaKind(), nil
		if tr.Availability == "" {
			tr.Availability = domain.Available
		}
		if tr.Position == 0 {
			tr.Position = i + 1
		}
		switch {
		case !exists:
			_, err = insert.ExecContext(ctx, id, tr.SongID, tr.Kind, tr.Position, tr.Name, tr.ArtistName, tr.AlbumName,
				tr.ArtworkURL, tr.DurationMS, tr.HasLyrics, string(tr.Availability))
		case prev.removed || tr != prev.track:
			_, err = update.ExecContext(ctx, tr.Kind, tr.Position, tr.Name, tr.ArtistName, tr.AlbumName,
				tr.ArtworkURL, tr.DurationMS, tr.HasLyrics, string(tr.Availability), id, tr.SongID)
		}
		if err != nil {
			return fmt.Errorf("store track %s of playlist %s: %w", tr.SongID, id, err)
		}
	}
	for song, prev := range current {
		if !prev.removed {
			if _, err := tx.ExecContext(ctx, `UPDATE playlist_tracks SET removed_at = ? WHERE playlist_id = ? AND song_id = ?`, stamp, id, song); err != nil {
				return err
			}
		}
	}
	return nil
}

// MusicVideoRead is a catalog read of a music video made in the account storefront.
type MusicVideoRead struct {
	MusicVideo domain.MusicVideo
	Storefront string
	Now        time.Time
}

// ApplyMusicVideoRead refreshes a music-video record from a catalog read in
// one transaction: metadata, main slot, and rollup. The record becomes
// resolved and its catalog_state ok.
func (s *Store) ApplyMusicVideoRead(ctx context.Context, read MusicVideoRead) error {
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		mv := read.MusicVideo
		artwork, err := json.Marshal(mv.Artwork)
		if err != nil {
			return struct{}{}, err
		}
		stamp := formatTime(read.Now)
		res, err := tx.ExecContext(ctx, `UPDATE music_videos SET
				name = ?, artist_name = ?, artist_id = ?, artist_url = ?, album_name = ?, album_id = ?,
				release_date = ?, genre = ?, duration_ms = ?, isrc = ?, content_rating = ?, artwork = ?,
				storefront_read = ?, catalog_state = 'ok', resolved_at = ?, refreshed_at = ?, updated_at = ?
			WHERE id = ?`,
			mv.Name, mv.ArtistName, mv.ArtistID, mv.ArtistURL, mv.AlbumName, mv.AlbumID,
			mv.ReleaseDate, mv.Genre, mv.DurationMS, mv.ISRC, mv.ContentRating, string(artwork),
			read.Storefront, stamp, stamp, stamp, mv.ID)
		if err := requireRow(res, err); err != nil {
			return struct{}{}, err
		}
		if err := ensureMainSlots(ctx, tx, domain.ResourceMusicVideo, mv.ID, stamp); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, recomputeRollup(ctx, tx, domain.ResourceMusicVideo, mv.ID, read.Now)
	})
	return err
}

// keepMotion copies prev's animated covers into a.
func keepMotion(a *domain.Artwork, prev domain.Artwork) {
	a.MotionSquareURL, a.MotionTallURL = prev.MotionSquareURL, prev.MotionTallURL
	a.MotionSquareColors, a.MotionTallColors = prev.MotionSquareColors, prev.MotionTallColors
}

// SetAlbumMotionArtwork stores an album's animated covers in its artwork,
// keeping the still cover. ErrRecordNotFound when the album is gone.
func (s *Store) SetAlbumMotionArtwork(ctx context.Context, id string, motion domain.Artwork, now time.Time) error {
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		var stored string
		err := tx.QueryRowContext(ctx, `SELECT artwork FROM albums WHERE id = ?`, id).Scan(&stored)
		if errors.Is(err, sql.ErrNoRows) {
			return struct{}{}, ErrRecordNotFound
		}
		if err != nil {
			return struct{}{}, err
		}
		artwork, err := decodeArtwork(stored)
		if err != nil {
			return struct{}{}, err
		}
		keepMotion(&artwork, motion)
		raw, err := json.Marshal(artwork)
		if err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE albums SET artwork = ?, updated_at = ? WHERE id = ?`, string(raw), formatTime(now), id)
		return struct{}{}, err
	})
	return err
}

// SetCoverStates records the outcome of a record's cover.<ext> and, for an
// album, artist.<ext>. An empty state leaves that column as it is; playlists
// have no artist cover and music videos have no folder cover columns.
func (s *Store) SetCoverStates(ctx context.Context, kind domain.ResourceKind, id string, cover, artist domain.CoverState, now time.Time) error {
	table, err := recordTable(kind)
	if err != nil {
		return err
	}
	set, args := []string{"updated_at = ?"}, []any{formatTime(now)}
	if cover != "" && kind != domain.ResourceMusicVideo {
		set, args = append(set, "cover_state = ?"), append(args, string(cover))
	}
	if artist != "" && kind == domain.ResourceAlbum {
		set, args = append(set, "artist_cover_state = ?"), append(args, string(artist))
	}
	res, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET `+strings.Join(set, ", ")+` WHERE id = ?`, append(args, id)...)
	return requireRow(res, err)
}

// SetCatalogState records what a required read said about a record.
func (s *Store) SetCatalogState(ctx context.Context, kind domain.ResourceKind, id string, state domain.CatalogState, now time.Time) error {
	table, err := recordTable(kind)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET catalog_state = ?, updated_at = ? WHERE id = ?`, string(state), formatTime(now), id)
	return requireRow(res, err)
}

// SetRecordPin pins a record to storefront: its runs read it there.
func (s *Store) SetRecordPin(ctx context.Context, kind domain.ResourceKind, id, storefront string, now time.Time) error {
	table, err := recordTable(kind)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET pinned_storefront = ?, updated_at = ? WHERE id = ?`, strings.ToLower(storefront), formatTime(now), id)
	return requireRow(res, err)
}

// SetRecordPreviewMetadata fills display metadata on an unresolved album or
// playlist record that still has no name, without marking it resolved or
// altering its tracks, files, catalog_state, storefront_read or pins.
func (s *Store) SetRecordPreviewMetadata(ctx context.Context, kind domain.ResourceKind, id string, meta JobPreviewMetadata) (bool, error) {
	artwork, err := json.Marshal(domain.Artwork{URL: meta.ArtworkURL, Colors: meta.ArtworkColors})
	if err != nil {
		return false, err
	}
	var res sql.Result
	switch kind {
	case domain.ResourceAlbum:
		res, err = s.db.ExecContext(ctx, `UPDATE albums SET
			name = ?, artist_name = ?, artist_id = ?, artist_url = ?, release_date = ?, genre = ?,
			content_rating = ?, artwork = ?, release_track_count = ?
			WHERE id = ? AND resolved_at IS NULL AND name = ''`,
			meta.Title, meta.ArtistName, meta.ArtistID, meta.ArtistURL, meta.ReleaseDate, meta.Genre,
			meta.ContentRating, string(artwork), meta.ReleaseTrackCount, id)
	case domain.ResourcePlaylist:
		res, err = s.db.ExecContext(ctx, `UPDATE playlists SET
			name = ?, curator_name = ?, artwork = ?
			WHERE id = ? AND resolved_at IS NULL AND name = ''`,
			meta.Title, meta.CuratorName, string(artwork), id)
	case domain.ResourceMusicVideo:
		res, err = s.db.ExecContext(ctx, `UPDATE music_videos SET
			name = ?, artist_name = ?, artist_id = ?, artist_url = ?, album_name = ?, release_date = ?, genre = ?,
			duration_ms = ?, content_rating = ?, artwork = ?
			WHERE id = ? AND resolved_at IS NULL AND name = ''`,
			meta.Title, meta.ArtistName, meta.ArtistID, meta.ArtistURL, meta.AlbumName, meta.ReleaseDate, meta.Genre,
			meta.DurationMS, meta.ContentRating, string(artwork), id)
	default:
		return false, fmt.Errorf("unknown record kind %q", kind)
	}
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// SetPaused sets a record's paused flag. The picker skips paused records.
func (s *Store) SetPaused(ctx context.Context, kind domain.ResourceKind, id string, paused bool, now time.Time) error {
	table, err := recordTable(kind)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET paused = ?, updated_at = ? WHERE id = ?`, paused, formatTime(now), id)
	return requireRow(res, err)
}

// DeleteRecord removes a record with its tracks, files rows, sources and
// runs and leaves a tombstone, in one transaction; files on disk stay. It
// returns a job_deleted tombstone event per run. A record with a queued or
// running run is refused with ErrRunActive.
func (s *Store) DeleteRecord(ctx context.Context, kind domain.ResourceKind, id string, now time.Time) ([]domain.Event, error) {
	return s.deleteRecord(ctx, kind, id, now, DeleteRecordOptions{})
}

// DeleteRecordOptions controls optional transactional guards on DeleteRecord.
type DeleteRecordOptions struct {
	// PreservePausedIncomplete refuses deletion with ErrRecordPausedIncomplete
	// inside the write transaction if the record is paused and still has
	// unfinished tracks or slots (including secondary quality slots).
	PreservePausedIncomplete bool
}

// ErrRecordPausedIncomplete is returned by DeleteRecordWithOptions when
// PreservePausedIncomplete is set and the record is paused with unfinished work.
var ErrRecordPausedIncomplete = errors.New("record is paused with unfinished tracks")

// DeleteRecordWithOptions behaves like DeleteRecord while enforcing opts inside
// the same SQLite write transaction so concurrent Pause calls cannot race past
// ClearAll's protection.
func (s *Store) DeleteRecordWithOptions(ctx context.Context, kind domain.ResourceKind, id string, now time.Time, opts DeleteRecordOptions) ([]domain.Event, error) {
	return s.deleteRecord(ctx, kind, id, now, opts)
}

func (s *Store) deleteRecord(ctx context.Context, kind domain.ResourceKind, id string, now time.Time, opts DeleteRecordOptions) ([]domain.Event, error) {
	var rev uint64
	tombstones, err := withTx(ctx, s.db, func(tx *sql.Tx) ([]domain.Event, error) {
		table, err := recordTable(kind)
		if err != nil {
			return nil, err
		}
		var (
			name   string
			paused bool
			state  string
		)
		if err := tx.QueryRowContext(ctx, `SELECT name, paused, state FROM `+table+` WHERE id = ?`, id).Scan(&name, &paused, &state); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, ErrRecordNotFound
			}
			return nil, err
		}
		if err := refuseActiveRun(ctx, tx, kind, id); err != nil {
			return nil, err
		}
		if opts.PreservePausedIncomplete && paused {
			incomplete := state != string(domain.RecordComplete)
			if !incomplete {
				var hasUnfinished bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+unfinishedSlotJoinSQL(kind, "?")+`)`, id).Scan(&hasUnfinished); err != nil {
					return nil, err
				}
				incomplete = hasUnfinished
			}
			if incomplete {
				return nil, ErrRecordPausedIncomplete
			}
		}
		runIDs, err := recordRunIDs(ctx, tx, kind, id)
		if err != nil {
			return nil, err
		}
		tombstones := make([]domain.Event, 0, len(runIDs))
		for _, runID := range runIDs {
			ev, err := deleteRun(ctx, tx, runID)
			if err != nil {
				return nil, err
			}
			tombstones = append(tombstones, ev)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM files WHERE owner_kind = '`+string(kind)+`' AND owner_id = ?`, id)
		if err != nil {
			return nil, fmt.Errorf("delete %s %s: %w", kind, id, err)
		}
		deletedFiles, _ := res.RowsAffected()
		var stmts []string
		switch kind {
		case domain.ResourceAlbum:
			stmts = append(stmts, `DELETE FROM tracks WHERE album_id = ?`)
		case domain.ResourcePlaylist:
			stmts = append(stmts, `DELETE FROM playlist_tracks WHERE playlist_id = ?`)
		}
		stmts = append(stmts,
			`DELETE FROM resource_sources WHERE resource_kind = '`+string(kind)+`' AND resource_id = ?`,
			`DELETE FROM `+table+` WHERE id = ?`,
		)
		for _, stmt := range stmts {
			if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
				return nil, fmt.Errorf("delete %s %s: %w", kind, id, err)
			}
		}
		if deletedFiles > 0 {
			if rev, err = bumpFilesRevTx(ctx, tx, metaFilesExtRevKey, now); err != nil {
				return nil, err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO deleted_resources(resource_kind, resource_id, name, deleted_at) VALUES(?, ?, ?, ?)
			ON CONFLICT(resource_kind, resource_id) DO UPDATE SET name = excluded.name, deleted_at = excluded.deleted_at`,
			string(kind), id, name, formatTime(now))
		return tombstones, err
	})
	if err == nil && rev > 0 {
		storeMaxUint64(&s.filesExtRev, rev)
	}
	return tombstones, err
}

func recordRunIDs(ctx context.Context, tx *sql.Tx, kind domain.ResourceKind, id string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM runs WHERE resource_kind = ? AND resource_id = ?`, string(kind), id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var runID string
		if err := rows.Scan(&runID); err != nil {
			return nil, err
		}
		ids = append(ids, runID)
	}
	return ids, rows.Err()
}

// RecordRuns returns every run of a record, a run whose overrides do not
// decode among them (ErrCorruptOverrides).
func (s *Store) RecordRuns(ctx context.Context, kind domain.ResourceKind, id string) ([]domain.Job, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+jobColumns+` FROM runs j WHERE j.resource_kind = ? AND j.resource_id = ?`, string(kind), id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Job
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil && !errors.Is(err, ErrCorruptOverrides) {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

// RefuseActiveRun returns ErrRunActive when the record currently has a queued
// or running job.
func (s *Store) RefuseActiveRun(ctx context.Context, kind domain.ResourceKind, id string) error {
	return refuseActiveRun(ctx, s.db, kind, id)
}

func refuseActiveRun(ctx context.Context, q rowQueryer, kind domain.ResourceKind, id string) error {
	var active bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runs WHERE resource_kind = ? AND resource_id = ? AND status IN ('queued','running'))`,
		string(kind), id).Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrRunActive
	}
	return nil
}
