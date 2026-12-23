package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// migrateTo20 adds an uploaded flag to apple_library_items and
// apple_library_playlist_tracks so user-uploaded iCloud songs (i.*) stay
// distinct from withdrawn catalog tracks that also lack a catalog_id.
func migrateTo20(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	for _, alter := range []struct {
		name string
		stmt string
	}{
		{"apple_library_items.uploaded", `ALTER TABLE apple_library_items ADD COLUMN uploaded INTEGER NOT NULL DEFAULT 0`},
		{"apple_library_playlist_tracks.uploaded", `ALTER TABLE apple_library_playlist_tracks ADD COLUMN uploaded INTEGER NOT NULL DEFAULT 0`},
	} {
		if _, err := tx.ExecContext(ctx, alter.stmt); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
				return fmt.Errorf("add %s: %w", alter.name, err)
			}
		}
	}
	// Invalidate cached tracks for any playlist that already holds non-catalog
	// library songs (catalog_id = ''), so the next sync re-fetches them and
	// populates the new uploaded flag even when tracks_version did not change.
	if _, err := tx.ExecContext(ctx, `
		UPDATE apple_library_items
		SET tracks_version = '', tracks_read_at = ''
		WHERE kind = 'playlists'
		  AND EXISTS (
			SELECT 1 FROM apple_library_playlist_tracks t
			WHERE t.account_id = apple_library_items.account_id
			  AND t.playlist_id = apple_library_items.item_id
			  AND t.catalog_id = ''
		  )`); err != nil {
		return fmt.Errorf("invalidate cached playlists with non-catalog tracks: %w", err)
	}
	return nil
}
