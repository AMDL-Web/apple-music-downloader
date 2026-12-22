package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// migrateTo19 materializes activity_at on albums, playlists, and music_videos,
// backfills it from existing runs (falling back to added_at), indexes it for
// early-stop SortActivity queries, adds a covering partial index on runs for
// index-only MAX(COALESCE(finished_at, updated_at)) lookups, and installs
// triggers on runs so activity_at stays atomically synchronized on every run
// insert, update, or delete.
func migrateTo19(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	for _, alter := range []struct {
		name string
		stmt string
	}{
		{"albums.activity_at", `ALTER TABLE albums ADD COLUMN activity_at TEXT NOT NULL DEFAULT ''`},
		{"playlists.activity_at", `ALTER TABLE playlists ADD COLUMN activity_at TEXT NOT NULL DEFAULT ''`},
		{"music_videos.activity_at", `ALTER TABLE music_videos ADD COLUMN activity_at TEXT NOT NULL DEFAULT ''`},
	} {
		if _, err := tx.ExecContext(ctx, alter.stmt); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
				return fmt.Errorf("add %s: %w", alter.name, err)
			}
		}
	}
	return execAll(ctx, tx, schemaV19)
}

const (
	backfillV19AlbumActivitySQL = `UPDATE albums
		SET activity_at = a.max_activity
		FROM temp._tmp_v19_run_activity a
		WHERE a.resource_kind = 'album'
		  AND a.resource_id = albums.id`

	backfillV19PlaylistActivitySQL = `UPDATE playlists
		SET activity_at = a.max_activity
		FROM temp._tmp_v19_run_activity a
		WHERE a.resource_kind = 'playlist'
		  AND a.resource_id = playlists.id`

	backfillV19MusicVideoActivitySQL = `UPDATE music_videos
		SET activity_at = a.max_activity
		FROM temp._tmp_v19_run_activity a
		WHERE a.resource_kind = 'music-video'
		  AND a.resource_id = music_videos.id`
)

var schemaV19 = []string{
	// Covering partial index for index-only activity recomputation in backfill and triggers.
	`CREATE INDEX IF NOT EXISTS idx_runs_resource_activity
		ON runs(resource_kind, resource_id, COALESCE(finished_at, updated_at) DESC)
		WHERE resource_id IS NOT NULL`,

	// Backfill activity_at using a WITHOUT ROWID temp table so migration stays O(N log N).
	`DROP TABLE IF EXISTS temp._tmp_v19_run_activity`,
	`CREATE TEMP TABLE _tmp_v19_run_activity (
		resource_kind TEXT NOT NULL,
		resource_id TEXT NOT NULL,
		max_activity TEXT NOT NULL,
		PRIMARY KEY (resource_kind, resource_id)
	) WITHOUT ROWID`,
	`INSERT INTO temp._tmp_v19_run_activity(resource_kind, resource_id, max_activity)
		SELECT resource_kind, resource_id, MAX(COALESCE(finished_at, updated_at))
		FROM runs
		WHERE resource_kind IN ('album', 'playlist', 'music-video')
		  AND resource_id IS NOT NULL
		GROUP BY resource_kind, resource_id`,
	`UPDATE albums SET activity_at = added_at`,
	backfillV19AlbumActivitySQL,
	`UPDATE playlists SET activity_at = added_at`,
	backfillV19PlaylistActivitySQL,
	`UPDATE music_videos SET activity_at = added_at`,
	backfillV19MusicVideoActivitySQL,
	`DROP TABLE IF EXISTS temp._tmp_v19_run_activity`,

	// Composite indexes for SortActivity (ORDER BY r.activity_at DESC, r.id LIMIT ? OFFSET ?).
	`CREATE INDEX IF NOT EXISTS idx_albums_activity_at ON albums(activity_at DESC, id)`,
	`CREATE INDEX IF NOT EXISTS idx_playlists_activity_at ON playlists(activity_at DESC, id)`,
	`CREATE INDEX IF NOT EXISTS idx_music_videos_activity_at ON music_videos(activity_at DESC, id)`,

	// Triggers keeping activity_at atomically synchronized on every runs mutation.
	`CREATE TRIGGER IF NOT EXISTS trg_runs_activity_after_insert
	AFTER INSERT ON runs
	WHEN NEW.resource_id IS NOT NULL
	BEGIN
		UPDATE albums
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'album' AND a.resource_id = NEW.resource_id),
			added_at
		)
		WHERE NEW.resource_kind = 'album' AND id = NEW.resource_id;

		UPDATE playlists
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'playlist' AND a.resource_id = NEW.resource_id),
			added_at
		)
		WHERE NEW.resource_kind = 'playlist' AND id = NEW.resource_id;

		UPDATE music_videos
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'music-video' AND a.resource_id = NEW.resource_id),
			added_at
		)
		WHERE NEW.resource_kind = 'music-video' AND id = NEW.resource_id;
	END`,

	`CREATE TRIGGER IF NOT EXISTS trg_runs_activity_after_update
	AFTER UPDATE OF finished_at, updated_at, resource_kind, resource_id ON runs
	WHEN OLD.resource_id IS NOT NULL OR NEW.resource_id IS NOT NULL
	BEGIN
		UPDATE albums
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'album' AND a.resource_id = OLD.resource_id),
			added_at
		)
		WHERE OLD.resource_kind = 'album' AND OLD.resource_id IS NOT NULL
		  AND (NEW.resource_kind IS NOT OLD.resource_kind OR NEW.resource_id IS NOT OLD.resource_id)
		  AND id = OLD.resource_id;

		UPDATE playlists
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'playlist' AND a.resource_id = OLD.resource_id),
			added_at
		)
		WHERE OLD.resource_kind = 'playlist' AND OLD.resource_id IS NOT NULL
		  AND (NEW.resource_kind IS NOT OLD.resource_kind OR NEW.resource_id IS NOT OLD.resource_id)
		  AND id = OLD.resource_id;

		UPDATE music_videos
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'music-video' AND a.resource_id = OLD.resource_id),
			added_at
		)
		WHERE OLD.resource_kind = 'music-video' AND OLD.resource_id IS NOT NULL
		  AND (NEW.resource_kind IS NOT OLD.resource_kind OR NEW.resource_id IS NOT OLD.resource_id)
		  AND id = OLD.resource_id;

		UPDATE albums
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'album' AND a.resource_id = NEW.resource_id),
			added_at
		)
		WHERE NEW.resource_kind = 'album' AND NEW.resource_id IS NOT NULL
		  AND id = NEW.resource_id;

		UPDATE playlists
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'playlist' AND a.resource_id = NEW.resource_id),
			added_at
		)
		WHERE NEW.resource_kind = 'playlist' AND NEW.resource_id IS NOT NULL
		  AND id = NEW.resource_id;

		UPDATE music_videos
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'music-video' AND a.resource_id = NEW.resource_id),
			added_at
		)
		WHERE NEW.resource_kind = 'music-video' AND NEW.resource_id IS NOT NULL
		  AND id = NEW.resource_id;
	END`,

	`CREATE TRIGGER IF NOT EXISTS trg_runs_activity_after_delete
	AFTER DELETE ON runs
	WHEN OLD.resource_id IS NOT NULL
	BEGIN
		UPDATE albums
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'album' AND a.resource_id = OLD.resource_id),
			added_at
		)
		WHERE OLD.resource_kind = 'album' AND id = OLD.resource_id;

		UPDATE playlists
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'playlist' AND a.resource_id = OLD.resource_id),
			added_at
		)
		WHERE OLD.resource_kind = 'playlist' AND id = OLD.resource_id;

		UPDATE music_videos
		SET activity_at = COALESCE(
			(SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'music-video' AND a.resource_id = OLD.resource_id),
			added_at
		)
		WHERE OLD.resource_kind = 'music-video' AND id = OLD.resource_id;
	END`,
}
