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

var backfillV17 = []string{
	`UPDATE run_items
		SET quality_label = COALESCE((
			SELECT f.quality_label FROM files f
			WHERE f.last_run_id = run_items.job_id
			  AND f.song_id = run_items.adam_id
			  AND f.slot = run_items.slot
			  AND f.quality_label <> ''
			LIMIT 1
		), '')
		WHERE quality_label = ''
		  AND status IN ('completed', 'skipped_existing')`,
	`UPDATE tracks
		SET artwork_url = COALESCE((
			SELECT ri.artwork_url FROM run_items ri
			WHERE ri.owner_kind = 'album'
			  AND ri.owner_id = tracks.album_id
			  AND ri.adam_id = tracks.song_id
			  AND ri.kind = 'music-video'
			  AND ri.artwork_url <> ''
			ORDER BY ri.updated_at DESC
			LIMIT 1
		), '')
		WHERE kind = 'music-video' AND artwork_url = ''`,
	`UPDATE playlist_tracks
		SET artwork_url = COALESCE((
			SELECT ri.artwork_url FROM run_items ri
			WHERE ri.owner_kind = 'playlist'
			  AND ri.owner_id = playlist_tracks.playlist_id
			  AND ri.adam_id = playlist_tracks.song_id
			  AND ri.kind = 'music-video'
			  AND ri.artwork_url <> ''
			ORDER BY ri.updated_at DESC
			LIMIT 1
		), '')
		WHERE kind = 'music-video' AND artwork_url = ''`,
}
