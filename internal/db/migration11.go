package db

import (
	"context"
	"database/sql"
)

// migrateTo11 adds persisted ALAC escape-frame damage columns (alac_damage) to
// run_items and files, and backfills historical tracks whose run_events already
// recorded an alac_repaired event with patched_packets > 0. Every existing row
// across all tables is preserved untouched; only the new alac_damage columns
// are populated, and a second run is a safe no-op.
func migrateTo11(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	if err := ensureColumn(ctx, tx, "run_items", "alac_damage", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumn(ctx, tx, "files", "alac_damage", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return execAll(ctx, tx, schemaV11)
}

var schemaV11 = []string{
	// Backfill completed ALAC run_items from the latest persisted alac_repaired
	// event for each item. Legacy events only recorded patched_packets (without
	// distinguishing uncompressed escape frames from compressed packets), so
	// damaged_escape_frames defaults to 0 unless explicitly present in payload.
	`UPDATE run_items
		SET alac_damage = (
			SELECT json_object(
				'patched_packets', CAST(json_extract(e.payload, '$.patched_packets') AS INTEGER),
				'damaged_escape_frames', COALESCE(
					CASE WHEN json_type(e.payload, '$.damaged_escape_frames') IN ('integer', 'real')
						THEN CAST(json_extract(e.payload, '$.damaged_escape_frames') AS INTEGER)
					END,
					0
				)
			)
			FROM run_events e
			WHERE e.item_id = run_items.id
				AND e.type = 'alac_repaired'
				AND (e.phase = '' OR e.phase = 'alac')
				AND e.payload <> ''
				AND json_valid(e.payload)
				AND json_type(e.payload, '$.patched_packets') IN ('integer', 'real')
				AND CAST(json_extract(e.payload, '$.patched_packets') AS INTEGER) > 0
			ORDER BY e.id DESC
			LIMIT 1
		)
		WHERE alac_damage = ''
			AND codec = 'alac'
			AND status = 'completed'
			AND EXISTS (
				SELECT 1 FROM run_events e
				WHERE e.item_id = run_items.id
					AND e.type = 'alac_repaired'
					AND (e.phase = '' OR e.phase = 'alac')
					AND e.payload <> ''
					AND json_valid(e.payload)
					AND json_type(e.payload, '$.patched_packets') IN ('integer', 'real')
					AND CAST(json_extract(e.payload, '$.patched_packets') AS INTEGER) > 0
			)`,
	// Propagate backfilled run_items damage to the corresponding done ALAC library slot.
	`UPDATE files
		SET alac_damage = (
			SELECT i.alac_damage
			FROM run_items i
			WHERE i.job_id = files.last_run_id
				AND i.adam_id = files.song_id
				AND i.slot = files.slot
				AND i.codec = 'alac'
				AND i.status = 'completed'
				AND i.alac_damage <> ''
			ORDER BY i.updated_at DESC
			LIMIT 1
		)
		WHERE alac_damage = ''
			AND audio_state = 'done'
			AND codec = 'alac'
			AND last_run_id <> ''
			AND EXISTS (
				SELECT 1 FROM run_items i
				WHERE i.job_id = files.last_run_id
					AND i.adam_id = files.song_id
					AND i.slot = files.slot
					AND i.codec = 'alac'
					AND i.status = 'completed'
					AND i.alac_damage <> ''
			)`,
}
