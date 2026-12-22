package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"amdl/internal/domain"
)

// ErrRecordNotFound is returned when no album or playlist record has the id.
var ErrRecordNotFound = errors.New("record not found")

// Tombstoned returns which of ids were deleted as records of kind and not
// added again since.
func (s *Store) Tombstoned(ctx context.Context, kind domain.ResourceKind, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	args := []any{string(kind)}
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT resource_id FROM deleted_resources WHERE resource_kind = ? AND resource_id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// RecordSources returns why a record exists, oldest first.
func (s *Store) RecordSources(ctx context.Context, kind domain.ResourceKind, id string) ([]domain.RecordSource, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT source FROM resource_sources WHERE resource_kind = ? AND resource_id = ? ORDER BY added_at, source`, string(kind), id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.RecordSource
	for rows.Next() {
		var source string
		if err := rows.Scan(&source); err != nil {
			return nil, err
		}
		out = append(out, domain.RecordSource(source))
	}
	return out, rows.Err()
}

// GetAlbum returns the album record with id, or ErrRecordNotFound.
func (s *Store) GetAlbum(ctx context.Context, id string) (domain.Album, error) {
	return getAlbum(ctx, s.readDB, id)
}

// GetPlaylist returns the playlist record with id, or ErrRecordNotFound.
func (s *Store) GetPlaylist(ctx context.Context, id string) (domain.Playlist, error) {
	return getPlaylist(ctx, s.readDB, id)
}

// GetMusicVideo returns the music-video record with id, or ErrRecordNotFound.
func (s *Store) GetMusicVideo(ctx context.Context, id string) (domain.MusicVideo, error) {
	return getMusicVideo(ctx, s.readDB, id)
}

const albumColumns = `id, name, artist_name, artist_id, artist_url, release_date, genre, upc, content_rating, artwork, resolved_at,
	release_track_count, withheld_count, storefront_read, pinned_storefront, catalog_state, wanted_all, paused, priority, overrides, cover_state, artist_cover_state,
	tracks_wanted, tracks_done, tracks_failed, tracks_given_up, tracks_missing, state, added_at, refreshed_at, completed_at, updated_at`

func getAlbum(ctx context.Context, q rowQueryer, id string) (domain.Album, error) {
	a, err := scanAlbum(q.QueryRowContext(ctx, `SELECT `+albumColumns+` FROM albums WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Album{}, ErrRecordNotFound
	}
	return a, err
}

func scanAlbum(row jobScanner) (domain.Album, error) {
	var (
		a                                               domain.Album
		artwork, catalogState, overrides, cover, artist string
		state, added, updated                           string
		resolved, refreshed, completed                  sql.NullString
	)
	err := row.Scan(
		&a.ID, &a.Name, &a.ArtistName, &a.ArtistID, &a.ArtistURL, &a.ReleaseDate, &a.Genre, &a.UPC, &a.ContentRating, &artwork, &resolved,
		&a.ReleaseTrackCount, &a.WithheldCount, &a.StorefrontRead, &a.PinnedStorefront, &catalogState, &a.WantedAll, &a.Paused, &a.Priority, &overrides, &cover, &artist,
		&a.TracksWanted, &a.TracksDone, &a.TracksFailed, &a.TracksGivenUp, &a.TracksMissing, &state, &added, &refreshed, &completed, &updated)
	if err != nil {
		return domain.Album{}, err
	}
	if a.Artwork, err = decodeArtwork(artwork); err != nil {
		return domain.Album{ID: a.ID}, fmt.Errorf("album %s: %w", a.ID, err)
	}
	if a.Overrides, err = decodeOverrides(overrides); err != nil {
		return domain.Album{ID: a.ID}, fmt.Errorf("album %s: %w", a.ID, err)
	}
	a.CatalogState = domain.CatalogState(catalogState)
	a.CoverState, a.ArtistCoverState = domain.CoverState(cover), domain.CoverState(artist)
	a.State = domain.RecordState(state)
	a.ResolvedAt, a.RefreshedAt, a.CompletedAt = parseOptionalTime(resolved), parseOptionalTime(refreshed), parseOptionalTime(completed)
	a.AddedAt, a.UpdatedAt = parseTime(added), parseTime(updated)
	return a, nil
}

const playlistColumns = `id, name, curator_name, artwork, resolved_at, storefront_read, pinned_storefront, catalog_state, last_modified, paused, priority, overrides, cover_state,
	tracks_wanted, tracks_done, tracks_failed, tracks_given_up, tracks_missing, state, added_at, refreshed_at, completed_at, updated_at`

func getPlaylist(ctx context.Context, q rowQueryer, id string) (domain.Playlist, error) {
	p, err := scanPlaylist(q.QueryRowContext(ctx, `SELECT `+playlistColumns+` FROM playlists WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Playlist{}, ErrRecordNotFound
	}
	return p, err
}

func scanPlaylist(row jobScanner) (domain.Playlist, error) {
	var (
		p                                              domain.Playlist
		artwork, catalogState, overrides, cover, state string
		added, updated                                 string
		resolved, refreshed, completed                 sql.NullString
	)
	err := row.Scan(
		&p.ID, &p.Name, &p.CuratorName, &artwork, &resolved, &p.StorefrontRead, &p.PinnedStorefront, &catalogState, &p.LastModified, &p.Paused, &p.Priority, &overrides, &cover,
		&p.TracksWanted, &p.TracksDone, &p.TracksFailed, &p.TracksGivenUp, &p.TracksMissing, &state, &added, &refreshed, &completed, &updated)
	if err != nil {
		return domain.Playlist{}, err
	}
	if p.Artwork, err = decodeArtwork(artwork); err != nil {
		return domain.Playlist{ID: p.ID}, fmt.Errorf("playlist %s: %w", p.ID, err)
	}
	if p.Overrides, err = decodeOverrides(overrides); err != nil {
		return domain.Playlist{ID: p.ID}, fmt.Errorf("playlist %s: %w", p.ID, err)
	}
	p.CatalogState = domain.CatalogState(catalogState)
	p.CoverState = domain.CoverState(cover)
	p.State = domain.RecordState(state)
	p.ResolvedAt, p.RefreshedAt, p.CompletedAt = parseOptionalTime(resolved), parseOptionalTime(refreshed), parseOptionalTime(completed)
	p.AddedAt, p.UpdatedAt = parseTime(added), parseTime(updated)
	return p, nil
}

const musicVideoColumns = `id, name, artist_name, artist_id, artist_url, album_name, album_id, release_date, genre, duration_ms, isrc, content_rating,
	artwork, resolved_at, storefront_read, pinned_storefront, catalog_state, paused, priority, overrides,
	tracks_wanted, tracks_done, tracks_failed, tracks_given_up, tracks_missing, state, added_at, refreshed_at, completed_at, updated_at`

// A standalone video has one main file. Join on its complete key so listing a
// page costs one query, and a reset or missing file never advertises old specs.
const videoFileJoin = ` LEFT JOIN files vf ON vf.owner_kind = 'music-video'
	AND vf.owner_id = r.id AND vf.song_id = r.id AND vf.slot = 'main' AND vf.audio_state = 'done'`
const videoFileColumns = `, vf.codec, vf.quality_label, vf.file_size, vf.last_run_id`

type videoFileRow struct {
	codec, quality, run sql.NullString
	size                sql.NullInt64
}

func (v videoFileRow) spec() *domain.VideoFileSpec {
	if v.codec.String == "" && v.quality.String == "" && v.size.Int64 <= 0 {
		return nil
	}
	return &domain.VideoFileSpec{Codec: v.codec.String, QualityLabel: v.quality.String, FileSize: v.size.Int64, LastJobID: v.run.String}
}

func getMusicVideo(ctx context.Context, q rowQueryer, id string) (domain.MusicVideo, error) {
	mv, err := scanMusicVideo(q.QueryRowContext(ctx, `SELECT `+qualifyColumns("r.", musicVideoColumns)+videoFileColumns+` FROM music_videos r`+videoFileJoin+` WHERE r.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MusicVideo{}, ErrRecordNotFound
	}
	return mv, err
}

func scanMusicVideo(row jobScanner) (domain.MusicVideo, error) {
	var (
		file                                    videoFileRow
		mv                                      domain.MusicVideo
		artwork, catalogState, overrides, state string
		added, updated                          string
		resolved, refreshed, completed          sql.NullString
	)
	err := row.Scan(
		&mv.ID, &mv.Name, &mv.ArtistName, &mv.ArtistID, &mv.ArtistURL, &mv.AlbumName, &mv.AlbumID, &mv.ReleaseDate, &mv.Genre, &mv.DurationMS, &mv.ISRC, &mv.ContentRating,
		&artwork, &resolved, &mv.StorefrontRead, &mv.PinnedStorefront, &catalogState, &mv.Paused, &mv.Priority, &overrides,
		&mv.TracksWanted, &mv.TracksDone, &mv.TracksFailed, &mv.TracksGivenUp, &mv.TracksMissing, &state, &added, &refreshed, &completed, &updated,
		&file.codec, &file.quality, &file.size, &file.run)
	if err != nil {
		return domain.MusicVideo{}, err
	}
	mv.File = file.spec()
	if mv.Artwork, err = decodeArtwork(artwork); err != nil {
		return domain.MusicVideo{ID: mv.ID}, fmt.Errorf("music-video %s: %w", mv.ID, err)
	}
	if mv.Overrides, err = decodeOverrides(overrides); err != nil {
		return domain.MusicVideo{ID: mv.ID}, fmt.Errorf("music-video %s: %w", mv.ID, err)
	}
	mv.CatalogState = domain.CatalogState(catalogState)
	mv.State = domain.RecordState(state)
	mv.ResolvedAt, mv.RefreshedAt, mv.CompletedAt = parseOptionalTime(resolved), parseOptionalTime(refreshed), parseOptionalTime(completed)
	mv.AddedAt, mv.UpdatedAt = parseTime(added), parseTime(updated)
	return mv, nil
}

const albumTracksSQL = `SELECT album_id, song_id, kind, disc_number, track_number, song_number, name, artist_name, artwork_url, duration_ms,
			has_lyrics, isrc, wanted, availability, list_position
		FROM tracks WHERE album_id = ?`

func scanAlbumTrack(row jobScanner) (domain.Track, error) {
	var t domain.Track
	var availability string
	err := row.Scan(&t.AlbumID, &t.SongID, &t.Kind, &t.DiscNumber, &t.TrackNumber, &t.SongNumber, &t.Name, &t.ArtistName, &t.ArtworkURL, &t.DurationMS,
		&t.HasLyrics, &t.ISRC, &t.Wanted, &availability, &t.ListPosition)
	t.Availability = domain.Availability(availability)
	return t, err
}

// ListAlbumTracks returns an album record's tracks in list order; tracks no
// read has listed yet (placeholders) come first.
func (s *Store) ListAlbumTracks(ctx context.Context, albumID string) ([]domain.Track, error) {
	rows, err := s.readDB.QueryContext(ctx, albumTracksSQL+` ORDER BY list_position, song_id`, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Track{}
	for rows.Next() {
		t, err := scanAlbumTrack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

const playlistTracksSQL = `SELECT playlist_id, song_id, kind, position, name, artist_name, album_name, artwork_url, duration_ms, has_lyrics,
			availability, removed_at
		FROM playlist_tracks WHERE playlist_id = ?`

// A refresh only needs the NULL bit; defer timestamp parsing to list reads.
func scanPlaylistTrack(row jobScanner) (domain.PlaylistTrack, sql.NullString, error) {
	var t domain.PlaylistTrack
	var availability string
	var removed sql.NullString
	err := row.Scan(&t.PlaylistID, &t.SongID, &t.Kind, &t.Position, &t.Name, &t.ArtistName, &t.AlbumName, &t.ArtworkURL, &t.DurationMS,
		&t.HasLyrics, &availability, &removed)
	t.Availability = domain.Availability(availability)
	return t, removed, err
}

// ListPlaylistTracks returns a playlist record's songs by position, removed
// ones included.
func (s *Store) ListPlaylistTracks(ctx context.Context, playlistID string) ([]domain.PlaylistTrack, error) {
	rows, err := s.readDB.QueryContext(ctx, playlistTracksSQL+` ORDER BY position, song_id`, playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.PlaylistTrack{}
	for rows.Next() {
		t, removed, err := scanPlaylistTrack(rows)
		if err != nil {
			return nil, err
		}
		t.RemovedAt = parseOptionalTime(removed)
		out = append(out, t)
	}
	return out, rows.Err()
}

// RecordRef names a record and the class its runs get.
type RecordRef struct {
	Kind     domain.ResourceKind
	ID       string
	Priority int
}

// ListEligibleRecords returns the records the picker should queue a run for,
// by priority class then age: not paused, catalog state ok, no queued or
// running run, and either unresolved or with a wanted, available track whose
// slot is pending or failed and due at now.
//
// The query drives due-slot lookups from idx_files_due(audio_state, next_attempt_at)
// via due_owners so completed libraries with zero due slots avoid per-record
// correlated scans over files and tracks.
func (s *Store) ListEligibleRecords(ctx context.Context, now time.Time) ([]RecordRef, error) {
	stamp := formatTime(now)
	rows, err := s.readDB.QueryContext(ctx, `WITH due_owners(kind, id) AS (
			SELECT DISTINCT f.owner_kind, f.owner_id FROM files f WHERE f.audio_state = 'pending'
			UNION
			SELECT DISTINCT f.owner_kind, f.owner_id FROM files f WHERE f.audio_state = 'failed' AND (f.next_attempt_at IS NULL OR f.next_attempt_at <= ?)
		),
		eligible(kind, id, priority, added_at) AS (
			SELECT 'album', a.id, a.priority, a.added_at FROM albums a
				WHERE a.paused = 0 AND a.catalog_state = 'ok' AND a.resolved_at IS NULL
				AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.resource_kind = 'album' AND r.resource_id = a.id AND r.status IN ('queued','running'))
			UNION
			SELECT 'album', a.id, a.priority, a.added_at FROM due_owners d
				JOIN albums a ON d.kind = 'album' AND a.id = d.id
				WHERE a.paused = 0 AND a.catalog_state = 'ok'
				AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.resource_kind = 'album' AND r.resource_id = a.id AND r.status IN ('queued','running'))
				AND EXISTS (SELECT 1 FROM files f JOIN tracks t ON t.album_id = f.owner_id AND t.song_id = f.song_id
					WHERE f.owner_kind = 'album' AND f.owner_id = a.id AND t.wanted = 1 AND t.availability = 'available'
					AND (f.audio_state = 'pending' OR (f.audio_state = 'failed' AND (f.next_attempt_at IS NULL OR f.next_attempt_at <= ?))))
			UNION
			SELECT 'playlist', p.id, p.priority, p.added_at FROM playlists p
				WHERE p.paused = 0 AND p.catalog_state = 'ok' AND p.resolved_at IS NULL
				AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.resource_kind = 'playlist' AND r.resource_id = p.id AND r.status IN ('queued','running'))
			UNION
			SELECT 'playlist', p.id, p.priority, p.added_at FROM due_owners d
				JOIN playlists p ON d.kind = 'playlist' AND p.id = d.id
				WHERE p.paused = 0 AND p.catalog_state = 'ok'
				AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.resource_kind = 'playlist' AND r.resource_id = p.id AND r.status IN ('queued','running'))
				AND EXISTS (SELECT 1 FROM files f JOIN playlist_tracks t ON t.playlist_id = f.owner_id AND t.song_id = f.song_id
					WHERE f.owner_kind = 'playlist' AND f.owner_id = p.id AND t.removed_at IS NULL AND t.availability = 'available'
					AND (f.audio_state = 'pending' OR (f.audio_state = 'failed' AND (f.next_attempt_at IS NULL OR f.next_attempt_at <= ?))))
			UNION
			SELECT 'music-video', m.id, m.priority, m.added_at FROM music_videos m
				WHERE m.paused = 0 AND m.catalog_state = 'ok' AND m.resolved_at IS NULL
				AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.resource_kind = 'music-video' AND r.resource_id = m.id AND r.status IN ('queued','running'))
			UNION
			SELECT 'music-video', m.id, m.priority, m.added_at FROM due_owners d
				JOIN music_videos m ON d.kind = 'music-video' AND m.id = d.id
				WHERE m.paused = 0 AND m.catalog_state = 'ok'
				AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.resource_kind = 'music-video' AND r.resource_id = m.id AND r.status IN ('queued','running'))
				AND EXISTS (SELECT 1 FROM files f
					WHERE f.owner_kind = 'music-video' AND f.owner_id = m.id AND f.song_id = m.id
					AND (f.audio_state = 'pending' OR (f.audio_state = 'failed' AND (f.next_attempt_at IS NULL OR f.next_attempt_at <= ?))))
		)
		SELECT kind, id, priority, added_at FROM eligible
		ORDER BY 3, 4, 2`, stamp, stamp, stamp, stamp)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RecordRef
	for rows.Next() {
		var ref RecordRef
		var kind, added string
		if err := rows.Scan(&kind, &ref.ID, &ref.Priority, &added); err != nil {
			return nil, err
		}
		ref.Kind = domain.ResourceKind(kind)
		out = append(out, ref)
	}
	return out, rows.Err()
}

// ErrCorruptArtwork reports a stored artwork column that does not decode.
var ErrCorruptArtwork = errors.New("decode artwork")

func decodeArtwork(raw string) (domain.Artwork, error) {
	var a domain.Artwork
	if strings.TrimSpace(raw) == "" {
		return a, nil
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return a, fmt.Errorf("%w: %w", ErrCorruptArtwork, err)
	}
	return a, nil
}

// requireRow turns an UPDATE that matched nothing into ErrRecordNotFound.
func requireRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrRecordNotFound
	}
	return nil
}

// withTx runs fn in a transaction and commits when it returns no error.
func withTx[T any](ctx context.Context, database *sql.DB, fn func(tx *sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := fn(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return out, nil
}

// placeholders is n comma-separated "?" for an IN list.
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
