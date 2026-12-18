package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"amdl/internal/domain"
)

// rowQueryer is satisfied by *sql.DB and *sql.Tx.
type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// recordTable is the table that holds records of kind.
func recordTable(kind domain.ResourceKind) (string, error) {
	switch kind {
	case domain.ResourceAlbum:
		return "albums", nil
	case domain.ResourcePlaylist:
		return "playlists", nil
	case domain.ResourceMusicVideo:
		return "music_videos", nil
	}
	return "", fmt.Errorf("unknown record kind %q", kind)
}

// rollupCountsSQL is the full aggregate. Point reads add a predicate on the
// track primary key *inside* the same GROUP BY, never on an individual slot:
// any slot can set a flag and an unavailable main excludes the whole song.
var rollupCountsSQL = map[domain.ResourceKind]string{
	domain.ResourceAlbum:      rollupQuery(domain.ResourceAlbum, 0),
	domain.ResourcePlaylist:   rollupQuery(domain.ResourcePlaylist, 0),
	domain.ResourceMusicVideo: rollupQuery(domain.ResourceMusicVideo, 0),
}

var rollupSongSQL = map[domain.ResourceKind]string{
	domain.ResourceAlbum:      rollupQuery(domain.ResourceAlbum, 1),
	domain.ResourcePlaylist:   rollupQuery(domain.ResourcePlaylist, 1),
	domain.ResourceMusicVideo: rollupQuery(domain.ResourceMusicVideo, 1),
}

func rollupQuery(kind domain.ResourceKind, songs int) string {
	from := `FROM tracks t
			LEFT JOIN files f ON f.owner_kind = 'album' AND f.owner_id = t.album_id AND f.song_id = t.song_id
			WHERE t.album_id = ? AND t.wanted = 1 AND t.availability = 'available'`
	keyCol := `t.song_id`
	switch kind {
	case domain.ResourcePlaylist:
		from = `FROM playlist_tracks t
			LEFT JOIN files f ON f.owner_kind = 'playlist' AND f.owner_id = t.playlist_id AND f.song_id = t.song_id
			WHERE t.playlist_id = ? AND t.removed_at IS NULL AND t.availability = 'available'`
	case domain.ResourceMusicVideo:
		from = `FROM music_videos t
			LEFT JOIN files f ON f.owner_kind = 'music-video' AND f.owner_id = t.id AND f.song_id = t.id
			WHERE t.id = ?`
		keyCol = `t.id`
	}
	if songs == 1 {
		from += ` AND ` + keyCol + ` = ?`
	} else if songs > 1 {
		from += ` AND ` + keyCol + ` IN (` + placeholders(songs) + `)`
	}
	return `SELECT COUNT(*),
			COALESCE(SUM(is_done), 0),
			COALESCE(SUM(is_failed), 0),
			COALESCE(SUM(is_given_up), 0),
			COALESCE(SUM(is_missing), 0)
		FROM (
			SELECT
				MAX(CASE WHEN f.slot = 'main' AND f.audio_state = 'done' THEN 1 ELSE 0 END) AS is_done,
				MAX(CASE WHEN f.audio_state = 'failed' THEN 1 ELSE 0 END) AS is_failed,
				MAX(CASE WHEN f.audio_state = 'given_up' THEN 1 ELSE 0 END) AS is_given_up,
				MAX(CASE WHEN f.audio_state = 'missing' THEN 1 ELSE 0 END) AS is_missing,
				MAX(CASE WHEN f.slot = 'main' AND f.audio_state = 'unavailable' THEN 1 ELSE 0 END) AS is_unavail
			` + from + ` GROUP BY ` + keyCol + `
		)
		WHERE is_unavail = 0`
}

func scanCounts(row *sql.Row) (domain.Rollup, error) {
	var r domain.Rollup
	err := row.Scan(&r.TracksWanted, &r.TracksDone, &r.TracksFailed, &r.TracksGivenUp, &r.TracksMissing)
	return r, err
}

// computeRollup derives a record's rollup from its tracks and files. The
// stored columns must always equal it (recomputeRollup).
func computeRollup(ctx context.Context, q rowQueryer, kind domain.ResourceKind, id string) (domain.Rollup, error) {
	table, err := recordTable(kind)
	if err != nil {
		return domain.Rollup{}, err
	}
	var resolved bool
	if err := q.QueryRowContext(ctx, `SELECT resolved_at IS NOT NULL FROM `+table+` WHERE id = ?`, id).Scan(&resolved); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Rollup{}, ErrRecordNotFound
		}
		return domain.Rollup{}, fmt.Errorf("read %s %s: %w", kind, id, err)
	}
	r, err := scanCounts(q.QueryRowContext(ctx, rollupCountsSQL[kind], id))
	if err != nil {
		return domain.Rollup{}, fmt.Errorf("count tracks of %s %s: %w", kind, id, err)
	}
	r.State = rollupState(resolved, r.TracksWanted, r.TracksDone)
	return r, nil
}

func rollupState(resolved bool, wanted, done int) domain.RecordState {
	switch {
	case wanted == 0 || done == 0:
		return domain.RecordNone
	case !resolved:
		// Files an unresolved record already holds (the 1.x import) count,
		// but its track list is not read yet, so it cannot be complete.
		return domain.RecordPartial
	case done == wanted:
		return domain.RecordComplete
	default:
		return domain.RecordPartial
	}
}

// Full and incremental updates share the completion timestamp transition.
const rollupFinishSQL = `, completed_at = CASE WHEN ? = 'complete' THEN COALESCE(CASE WHEN state = 'complete' THEN completed_at END, ?) END,
			state = ?, updated_at = ? WHERE id = ?`

// recomputeRollup is used for structural changes and large file batches.
func recomputeRollup(ctx context.Context, tx *sql.Tx, kind domain.ResourceKind, id string, now time.Time) error {
	r, err := computeRollup(ctx, tx, kind, id)
	if err != nil {
		return err
	}
	table, _ := recordTable(kind)
	stamp := formatTime(now)
	_, err = tx.ExecContext(ctx, `UPDATE `+table+` SET tracks_wanted = ?, tracks_done = ?, tracks_failed = ?, tracks_given_up = ?, tracks_missing = ?`+rollupFinishSQL,
		r.TracksWanted, r.TracksDone, r.TracksFailed, r.TracksGivenUp, r.TracksMissing,
		string(r.State), stamp, string(r.State), stamp, id)
	if err != nil {
		return fmt.Errorf("store rollup of %s %s: %w", kind, id, err)
	}
	return nil
}

// Bound the size of the IN list and the work done before a large batch.
// An unscoped reset or more than this many targets gets one full recount.
const maxRollupSongs = 32

type rollupChange struct {
	kind   domain.ResourceKind
	id     string
	query  string
	args   []any
	before domain.Rollup
}

func captureSong(ctx context.Context, tx *sql.Tx, k domain.FileKey) (rollupChange, error) {
	return captureRollup(ctx, tx, k.OwnerKind, k.OwnerID, []string{k.SongID})
}

func captureRollup(ctx context.Context, tx *sql.Tx, kind domain.ResourceKind, id string, songs []string) (rollupChange, error) {
	c := rollupChange{kind: kind, id: id}
	// Batch APIs also accept absent keys. Defer owner validation to the
	// write so a missing slot is still skipped rather than failing a batch.
	if len(songs) == 0 || len(songs) > maxRollupSongs || rollupSongSQL[kind] == "" {
		return c, nil
	}
	c.query = rollupSongSQL[kind]
	if len(songs) > 1 {
		c.query = rollupQuery(kind, len(songs))
	}
	c.args = make([]any, 1, len(songs)+1)
	c.args[0] = id
	for _, song := range songs {
		c.args = append(c.args, song)
	}
	var err error
	c.before, err = scanCounts(tx.QueryRowContext(ctx, c.query, c.args...))
	return c, err
}

func (c rollupChange) apply(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if c.query == "" {
		return recomputeRollup(ctx, tx, c.kind, c.id, now)
	}
	after, err := scanCounts(tx.QueryRowContext(ctx, c.query, c.args...))
	if err != nil || after == c.before {
		return err
	}
	table, err := recordTable(c.kind)
	if err != nil {
		return err
	}
	var resolved bool
	var wanted, done int
	if err := tx.QueryRowContext(ctx, `SELECT resolved_at IS NOT NULL, tracks_wanted, tracks_done FROM `+table+` WHERE id = ?`, c.id).
		Scan(&resolved, &wanted, &done); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRecordNotFound
		}
		return err
	}
	dw, dd := after.TracksWanted-c.before.TracksWanted, after.TracksDone-c.before.TracksDone
	state := rollupState(resolved, wanted+dw, done+dd)
	stamp := formatTime(now)
	_, err = tx.ExecContext(ctx, `UPDATE `+table+` SET tracks_wanted = tracks_wanted + ?, tracks_done = tracks_done + ?,
			tracks_failed = tracks_failed + ?, tracks_given_up = tracks_given_up + ?, tracks_missing = tracks_missing + ?`+rollupFinishSQL,
		dw, dd, after.TracksFailed-c.before.TracksFailed, after.TracksGivenUp-c.before.TracksGivenUp, after.TracksMissing-c.before.TracksMissing,
		string(state), stamp, string(state), stamp, c.id)
	return err
}

// A batch may span owners and include multiple slots of a song. IN and
// GROUP BY count each song once. Only apply the changes of owners actually
// written, so e.g. a stale check cannot cause a full recount.
type rollupBatch map[domain.ResourceRef][]string

func (b rollupBatch) add(k domain.FileKey) {
	ref := domain.ResourceRef{Kind: k.OwnerKind, ID: k.OwnerID}
	if len(b[ref]) <= maxRollupSongs && !slices.Contains(b[ref], k.SongID) {
		b[ref] = append(b[ref], k.SongID)
	}
}

func (b rollupBatch) capture(ctx context.Context, tx *sql.Tx) (map[domain.ResourceRef]rollupChange, error) {
	changes := make(map[domain.ResourceRef]rollupChange, len(b))
	for ref, songs := range b {
		change, err := captureRollup(ctx, tx, ref.Kind, ref.ID, songs)
		if err != nil {
			return nil, err
		}
		changes[ref] = change
	}
	return changes, nil
}
