package db

import (
	"context"
	"database/sql"
)

// migrateTo12 adds persisted codec fallback columns (codec_fallback) to
// run_items and files, and conservatively backfills completed tracks whose
// run_events recorded a codec_fallback event leading to their final codec.
// Every existing row across all tables is preserved untouched; only the new
// codec_fallback columns are populated, and a second run is a safe no-op.
func migrateTo12(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	if err := ensureColumn(ctx, tx, "run_items", "codec_fallback", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumn(ctx, tx, "files", "codec_fallback", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return execAll(ctx, tx, schemaV12)
}

var schemaV12 = []string{
	// Backfill completed run_items from the latest persisted codec_fallback
	// event whose to_codec matches run_items.codec. Prefer the latest
	// item_completed event's fallback_from as requested_codec (which preserves
	// the original preferred codec across multi-hop fallbacks such as
	// ec3 -> alac -> aac-lc), falling back to the codec_fallback event's
	// from_codec when no item_completed fallback_from is recorded. Skip rows
	// whose latest item_completed event explicitly recorded an empty
	// fallback_from (clean completion on retry).
	`UPDATE run_items
		SET codec_fallback = (
			SELECT json_object(
				'requested_codec', req.val,
				'actual_codec', lower(trim(run_items.codec)),
				'reason', COALESCE(
					CASE WHEN json_type(e.payload, '$.reason') = 'text'
						THEN trim(json_extract(e.payload, '$.reason'))
					END,
					''
				),
				'is_downgrade', CASE
					WHEN lower(trim(run_items.codec)) = 'aac-lc' THEN json('true')
					WHEN req.val = 'alac' AND lower(trim(run_items.codec)) <> 'alac' THEN json('true')
					WHEN req.val IN ('ec3', 'ac3') AND lower(trim(run_items.codec)) IN ('aac', 'aac-binaural', 'aac-downmix') THEN json('true')
					ELSE json('false')
				END
			)
			FROM run_events e
			JOIN (
				SELECT COALESCE(
					(
						SELECT lower(trim(json_extract(c.payload, '$.fallback_from')))
						FROM run_events c
						WHERE c.item_id = run_items.id
							AND c.type = 'item_completed'
							AND c.payload <> ''
							AND json_valid(c.payload)
							AND json_type(c.payload, '$.fallback_from') = 'text'
							AND trim(json_extract(c.payload, '$.fallback_from')) <> ''
						ORDER BY c.id DESC
						LIMIT 1
					),
					(
						SELECT lower(trim(json_extract(f.payload, '$.from_codec')))
						FROM run_events f
						WHERE f.item_id = run_items.id
							AND f.type = 'codec_fallback'
							AND f.payload <> ''
							AND json_valid(f.payload)
							AND json_type(f.payload, '$.to_codec') = 'text'
							AND lower(trim(json_extract(f.payload, '$.to_codec'))) = lower(trim(run_items.codec))
							AND json_type(f.payload, '$.from_codec') = 'text'
							AND trim(json_extract(f.payload, '$.from_codec')) <> ''
						ORDER BY f.id DESC
						LIMIT 1
					)
				) AS val
			) req
			WHERE e.item_id = run_items.id
				AND e.type = 'codec_fallback'
				AND e.payload <> ''
				AND json_valid(e.payload)
				AND json_type(e.payload, '$.to_codec') = 'text'
				AND lower(trim(json_extract(e.payload, '$.to_codec'))) = lower(trim(run_items.codec))
				AND req.val IS NOT NULL
				AND req.val <> ''
				AND req.val <> lower(trim(run_items.codec))
			ORDER BY e.id DESC
			LIMIT 1
		)
		WHERE codec_fallback = ''
			AND status = 'completed'
			AND trim(codec) <> ''
			AND COALESCE(
				(
					SELECT CASE
						WHEN c.payload <> '' AND json_valid(c.payload) AND json_type(c.payload, '$.fallback_from') = 'text'
						THEN trim(json_extract(c.payload, '$.fallback_from'))
						ELSE '__unknown__'
					END
					FROM run_events c
					WHERE c.item_id = run_items.id
						AND c.type = 'item_completed'
					ORDER BY c.id DESC
					LIMIT 1
				),
				'__unknown__'
			) <> ''
			AND EXISTS (
				SELECT 1 FROM run_events e
				WHERE e.item_id = run_items.id
					AND e.type = 'codec_fallback'
					AND e.payload <> ''
					AND json_valid(e.payload)
					AND json_type(e.payload, '$.to_codec') = 'text'
					AND lower(trim(json_extract(e.payload, '$.to_codec'))) = lower(trim(run_items.codec))
					AND json_type(e.payload, '$.from_codec') = 'text'
					AND trim(json_extract(e.payload, '$.from_codec')) <> ''
					AND lower(trim(json_extract(e.payload, '$.from_codec'))) <> lower(trim(run_items.codec))
			)`,
	// Propagate backfilled run_items codec_fallback to the corresponding done library slot.
	`UPDATE files
		SET codec_fallback = (
			SELECT i.codec_fallback
			FROM run_items i
			WHERE i.job_id = files.last_run_id
				AND i.adam_id = files.song_id
				AND i.slot = files.slot
				AND lower(trim(i.codec)) = lower(trim(files.codec))
				AND i.status = 'completed'
				AND i.codec_fallback <> ''
			ORDER BY i.updated_at DESC
			LIMIT 1
		)
		WHERE codec_fallback = ''
			AND audio_state = 'done'
			AND trim(codec) <> ''
			AND last_run_id <> ''
			AND EXISTS (
				SELECT 1 FROM run_items i
				WHERE i.job_id = files.last_run_id
					AND i.adam_id = files.song_id
					AND i.slot = files.slot
					AND lower(trim(i.codec)) = lower(trim(files.codec))
					AND i.status = 'completed'
					AND i.codec_fallback <> ''
			)`,
}
