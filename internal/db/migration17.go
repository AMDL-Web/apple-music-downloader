package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// migrateTo17 adds quality_label to run_items (so JobItem exposes the saved
// tier/quality directly without requiring a secondary record read) and
// artwork_url to tracks and playlist_tracks (so embedded music videos carry
// their independent still directly on GET /library/{kind}/{id}).
// Existing rows are backfilled from files and run_items where available.
func migrateTo17(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	for _, alter := range []struct {
		name string
		stmt string
	}{
		{"run_items.quality_label", `ALTER TABLE run_items ADD COLUMN quality_label TEXT NOT NULL DEFAULT ''`},
		{"tracks.artwork_url", `ALTER TABLE tracks ADD COLUMN artwork_url TEXT NOT NULL DEFAULT ''`},
		{"playlist_tracks.artwork_url", `ALTER TABLE playlist_tracks ADD COLUMN artwork_url TEXT NOT NULL DEFAULT ''`},
	} {
		if _, err := tx.ExecContext(ctx, alter.stmt); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
				return fmt.Errorf("add %s: %w", alter.name, err)
			}
		}
	}
	return execAll(ctx, tx, backfillV17)
}

const (
	backfillV17RunItemQualitySQL = `UPDATE run_items
		SET quality_label = q.quality_label
		FROM temp._tmp_v17_file_quality q
		WHERE run_items.quality_label = ''
		  AND run_items.status IN ('completed', 'skipped_existing')
		  AND q.last_run_id = run_items.job_id
		  AND q.song_id = run_items.adam_id
		  AND q.slot = run_items.slot`

	backfillV17AlbumTrackArtworkSQL = `UPDATE tracks
		SET artwork_url = a.artwork_url
		FROM temp._tmp_v17_mv_artwork a
		WHERE tracks.kind = 'music-video'
		  AND tracks.artwork_url = ''
		  AND a.owner_kind = 'album'
		  AND a.owner_id = tracks.album_id
		  AND a.adam_id = tracks.song_id`

	backfillV17PlaylistTrackArtworkSQL = `UPDATE playlist_tracks
		SET artwork_url = a.artwork_url
		FROM temp._tmp_v17_mv_artwork a
		WHERE playlist_tracks.kind = 'music-video'
		  AND playlist_tracks.artwork_url = ''
		  AND a.owner_kind = 'playlist'
		  AND a.owner_id = playlist_tracks.playlist_id
		  AND a.adam_id = playlist_tracks.song_id`
)

var backfillV17 = []string{
	`DROP TABLE IF EXISTS temp._tmp_v17_file_quality`,
	`CREATE TEMP TABLE _tmp_v17_file_quality (
		last_run_id TEXT NOT NULL,
		song_id TEXT NOT NULL,
		slot TEXT NOT NULL,
		quality_label TEXT NOT NULL,
		PRIMARY KEY (last_run_id, song_id, slot)
	) WITHOUT ROWID`,
	`INSERT OR IGNORE INTO temp._tmp_v17_file_quality(last_run_id, song_id, slot, quality_label)
		SELECT last_run_id, song_id, slot, quality_label
		FROM files
		WHERE last_run_id <> '' AND quality_label <> ''`,
	backfillV17RunItemQualitySQL,
	`DROP TABLE IF EXISTS temp._tmp_v17_file_quality`,

	`DROP TABLE IF EXISTS temp._tmp_v17_mv_artwork`,
	`CREATE TEMP TABLE _tmp_v17_mv_artwork (
		owner_kind TEXT NOT NULL,
		owner_id TEXT NOT NULL,
		adam_id TEXT NOT NULL,
		artwork_url TEXT NOT NULL,
		PRIMARY KEY (owner_kind, owner_id, adam_id)
	) WITHOUT ROWID`,
	`INSERT OR IGNORE INTO temp._tmp_v17_mv_artwork(owner_kind, owner_id, adam_id, artwork_url)
		SELECT owner_kind, owner_id, adam_id, artwork_url
		FROM run_items
		WHERE kind = 'music-video'
		  AND artwork_url <> ''
		  AND owner_id <> ''
		  AND adam_id <> ''
		ORDER BY updated_at DESC`,
	backfillV17AlbumTrackArtworkSQL,
	backfillV17PlaylistTrackArtworkSQL,
	`DROP TABLE IF EXISTS temp._tmp_v17_mv_artwork`,
}
