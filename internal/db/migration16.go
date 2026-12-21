package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// migrateTo16 adds first-class music_videos records and persists per-track
// media kind ("song" or "music-video") on tracks and playlist_tracks so
// albums and playlists can carry embedded music videos alongside songs.
// Existing rows are preserved untouched, and a second run is a safe no-op.
func migrateTo16(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	for _, alter := range []struct {
		name string
		stmt string
	}{
		{"tracks.kind", `ALTER TABLE tracks ADD COLUMN kind TEXT NOT NULL DEFAULT 'song'`},
		{"playlist_tracks.kind", `ALTER TABLE playlist_tracks ADD COLUMN kind TEXT NOT NULL DEFAULT 'song'`},
	} {
		if _, err := tx.ExecContext(ctx, alter.stmt); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
				return fmt.Errorf("add %s: %w", alter.name, err)
			}
		}
	}
	return execAll(ctx, tx, schemaV16)
}

var schemaV16 = []string{
	`CREATE TABLE IF NOT EXISTS music_videos (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL DEFAULT '',
		artist_name TEXT NOT NULL DEFAULT '',
		artist_id TEXT NOT NULL DEFAULT '',
		artist_url TEXT NOT NULL DEFAULT '',
		album_name TEXT NOT NULL DEFAULT '',
		album_id TEXT NOT NULL DEFAULT '',
		release_date TEXT NOT NULL DEFAULT '',
		genre TEXT NOT NULL DEFAULT '',
		duration_ms INTEGER NOT NULL DEFAULT 0,
		isrc TEXT NOT NULL DEFAULT '',
		content_rating TEXT NOT NULL DEFAULT '',
		artwork TEXT NOT NULL DEFAULT '',
		resolved_at TEXT,
		storefront_read TEXT NOT NULL DEFAULT '',
		pinned_storefront TEXT NOT NULL DEFAULT '',
		catalog_state TEXT NOT NULL DEFAULT 'ok',
		paused INTEGER NOT NULL DEFAULT 0,
		priority INTEGER NOT NULL DEFAULT 1,
		overrides TEXT NOT NULL DEFAULT '',
		tracks_wanted INTEGER NOT NULL DEFAULT 1,
		tracks_done INTEGER NOT NULL DEFAULT 0,
		tracks_failed INTEGER NOT NULL DEFAULT 0,
		tracks_given_up INTEGER NOT NULL DEFAULT 0,
		tracks_missing INTEGER NOT NULL DEFAULT 0,
		state TEXT NOT NULL DEFAULT 'none',
		added_at TEXT NOT NULL,
		refreshed_at TEXT,
		completed_at TEXT,
		updated_at TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_music_videos_state ON music_videos(state, added_at)`,
	`CREATE INDEX IF NOT EXISTS idx_music_videos_pick ON music_videos(paused, priority)`,
	`CREATE INDEX IF NOT EXISTS idx_files_path_fold ON files(path_fold) WHERE path_fold <> ''`,
}
