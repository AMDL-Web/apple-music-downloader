package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"amdl/internal/domain"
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
	return backfillCodecFallback(ctx, tx)
}

// backfillCodecFallback uses linear indexed scans on run_events(type, id) and
// primary-key lookups on run_items and files so upgrade startup stays fast on
// large histories (and returns immediately when no codec_fallback events exist).
func backfillCodecFallback(ctx context.Context, tx *sql.Tx) error {
	var hasFallback int
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM run_events WHERE type = 'codec_fallback' AND item_id <> '' LIMIT 1)`,
	).Scan(&hasFallback); err != nil {
		return fmt.Errorf("check codec_fallback events: %w", err)
	}
	if hasFallback == 0 {
		return nil
	}

	type fallbackEvent struct {
		fromCodec string
		reason    string
	}
	// latestFallback maps item_id -> actual to_codec -> latest codec_fallback event.
	latestFallback := make(map[string]map[string]fallbackEvent)
	rows, err := tx.QueryContext(ctx,
		`SELECT item_id, payload FROM run_events WHERE type = 'codec_fallback' AND item_id <> '' ORDER BY id ASC`,
	)
	if err != nil {
		return fmt.Errorf("scan codec_fallback events: %w", err)
	}
	for rows.Next() {
		var itemID, payload string
		if err := rows.Scan(&itemID, &payload); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read codec_fallback event: %w", err)
		}
		fromCodec, toCodec, reason, ok := parseCodecFallbackEvent(payload)
		if !ok {
			continue
		}
		byCodec := latestFallback[itemID]
		if byCodec == nil {
			byCodec = make(map[string]fallbackEvent, 2)
			latestFallback[itemID] = byCodec
		}
		byCodec[toCodec] = fallbackEvent{fromCodec: fromCodec, reason: reason}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate codec_fallback events: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close codec_fallback events: %w", err)
	}
	if len(latestFallback) == 0 {
		return nil
	}

	// Single linear pass over item_completed events using idx_run_events_type_id.
	// Only decode rows for item_ids that actually recorded a codec_fallback.
	type completedInfo struct {
		latestExplicitEmpty bool
		lastNonEmptyFrom    string
	}
	completed := make(map[string]completedInfo, len(latestFallback))
	rows, err = tx.QueryContext(ctx,
		`SELECT item_id, payload FROM run_events WHERE type = 'item_completed' AND item_id <> '' ORDER BY id ASC`,
	)
	if err != nil {
		return fmt.Errorf("scan item_completed events: %w", err)
	}
	for rows.Next() {
		var itemID, payload string
		if err := rows.Scan(&itemID, &payload); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read item_completed event: %w", err)
		}
		if _, wanted := latestFallback[itemID]; !wanted {
			continue
		}
		info := completed[itemID]
		info.latestExplicitEmpty = false
		if fallbackFrom, hasString := parseItemCompletedFallbackFrom(payload); hasString {
			if fallbackFrom == "" {
				info.latestExplicitEmpty = true
			} else {
				info.lastNonEmptyFrom = fallbackFrom
			}
		}
		completed[itemID] = info
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate item_completed events: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close item_completed events: %w", err)
	}

	candidateIDs := make([]string, 0, len(latestFallback))
	for itemID := range latestFallback {
		if completed[itemID].latestExplicitEmpty {
			continue
		}
		candidateIDs = append(candidateIDs, itemID)
	}
	if len(candidateIDs) == 0 {
		return nil
	}

	type itemUpdate struct {
		id      string
		encoded string
	}
	type ownedFileKey struct {
		ownerKind string
		ownerID   string
		runID     string
		songID    string
		slot      string
		codec     string
	}
	type unownedFileKey struct {
		runID  string
		songID string
		slot   string
		codec  string
	}
	type fileValue struct {
		updatedAt string
		encoded   string
	}

	var itemUpdates []itemUpdate
	ownedFileUpdates := make(map[ownedFileKey]fileValue)
	unownedFileUpdates := make(map[unownedFileKey]fileValue)

	const batchSize = 500
	for start := 0; start < len(candidateIDs); start += batchSize {
		end := min(start+batchSize, len(candidateIDs))
		chunk := candidateIDs[start:end]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		query := `SELECT id, job_id, adam_id, slot, owner_kind, owner_id, codec, updated_at
			FROM run_items
			WHERE codec_fallback = ''
				AND status = 'completed'
				AND trim(codec) <> ''
				AND id IN (` + placeholders(len(chunk)) + `)`
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("load candidate run_items: %w", err)
		}
		for rows.Next() {
			var id, jobID, adamID, slot, ownerKind, ownerID, codec, updatedAt string
			if err := rows.Scan(&id, &jobID, &adamID, &slot, &ownerKind, &ownerID, &codec, &updatedAt); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan candidate run_item: %w", err)
			}
			actual := strings.ToLower(strings.TrimSpace(codec))
			fbEv, ok := latestFallback[id][actual]
			if !ok {
				continue
			}
			req := completed[id].lastNonEmptyFrom
			if req == "" {
				req = fbEv.fromCodec
			}
			encoded := domain.NewCodecFallback(req, actual, fbEv.reason).MarshalColumn()
			if encoded == "" {
				continue
			}
			itemUpdates = append(itemUpdates, itemUpdate{id: id, encoded: encoded})
			if jobID == "" || adamID == "" || slot == "" {
				continue
			}
			if ownerKind != "" && ownerID != "" {
				k := ownedFileKey{
					ownerKind: ownerKind, ownerID: ownerID,
					runID: jobID, songID: adamID, slot: slot, codec: actual,
				}
				if prev, exists := ownedFileUpdates[k]; !exists || updatedAt > prev.updatedAt {
					ownedFileUpdates[k] = fileValue{updatedAt: updatedAt, encoded: encoded}
				}
			} else {
				k := unownedFileKey{runID: jobID, songID: adamID, slot: slot, codec: actual}
				if prev, exists := unownedFileUpdates[k]; !exists || updatedAt > prev.updatedAt {
					unownedFileUpdates[k] = fileValue{updatedAt: updatedAt, encoded: encoded}
				}
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate candidate run_items: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close candidate run_items: %w", err)
		}
	}

	if len(itemUpdates) == 0 {
		return nil
	}

	itemStmt, err := tx.PrepareContext(ctx, `UPDATE run_items SET codec_fallback = ? WHERE id = ? AND codec_fallback = ''`)
	if err != nil {
		return fmt.Errorf("prepare run_items codec_fallback backfill: %w", err)
	}
	defer itemStmt.Close()
	for _, u := range itemUpdates {
		if _, err := itemStmt.ExecContext(ctx, u.encoded, u.id); err != nil {
			return fmt.Errorf("backfill run_item %s codec_fallback: %w", u.id, err)
		}
	}

	if len(ownedFileUpdates) > 0 {
		fileStmt, err := tx.PrepareContext(ctx, `UPDATE files
			SET codec_fallback = ?
			WHERE owner_kind = ? AND owner_id = ? AND song_id = ? AND slot = ?
				AND codec_fallback = ''
				AND audio_state = 'done'
				AND last_run_id = ?
				AND lower(trim(codec)) = ?`)
		if err != nil {
			return fmt.Errorf("prepare files codec_fallback backfill: %w", err)
		}
		defer fileStmt.Close()
		for k, v := range ownedFileUpdates {
			if _, err := fileStmt.ExecContext(ctx, v.encoded, k.ownerKind, k.ownerID, k.songID, k.slot, k.runID, k.codec); err != nil {
				return fmt.Errorf("backfill file %s/%s/%s/%s codec_fallback: %w", k.ownerKind, k.ownerID, k.songID, k.slot, err)
			}
		}
	}

	if len(unownedFileUpdates) > 0 {
		type pkFileUpdate struct {
			ownerKind string
			ownerID   string
			songID    string
			slot      string
			encoded   string
		}
		var matched []pkFileUpdate
		rows, err := tx.QueryContext(ctx, `SELECT owner_kind, owner_id, song_id, slot, last_run_id, codec
			FROM files
			WHERE codec_fallback = ''
				AND audio_state = 'done'
				AND trim(codec) <> ''
				AND last_run_id <> ''`)
		if err != nil {
			return fmt.Errorf("scan files for unowned codec_fallback backfill: %w", err)
		}
		for rows.Next() {
			var ownerKind, ownerID, songID, slot, lastRunID, codec string
			if err := rows.Scan(&ownerKind, &ownerID, &songID, &slot, &lastRunID, &codec); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan file for unowned codec_fallback backfill: %w", err)
			}
			k := unownedFileKey{runID: lastRunID, songID: songID, slot: slot, codec: strings.ToLower(strings.TrimSpace(codec))}
			if v, ok := unownedFileUpdates[k]; ok {
				matched = append(matched, pkFileUpdate{
					ownerKind: ownerKind, ownerID: ownerID, songID: songID, slot: slot, encoded: v.encoded,
				})
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate files for unowned codec_fallback backfill: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close files for unowned codec_fallback backfill: %w", err)
		}
		if len(matched) > 0 {
			stmt, err := tx.PrepareContext(ctx, `UPDATE files
				SET codec_fallback = ?
				WHERE owner_kind = ? AND owner_id = ? AND song_id = ? AND slot = ? AND codec_fallback = ''`)
			if err != nil {
				return fmt.Errorf("prepare unowned files codec_fallback backfill: %w", err)
			}
			defer stmt.Close()
			for _, u := range matched {
				if _, err := stmt.ExecContext(ctx, u.encoded, u.ownerKind, u.ownerID, u.songID, u.slot); err != nil {
					return fmt.Errorf("backfill unowned file %s/%s/%s/%s codec_fallback: %w", u.ownerKind, u.ownerID, u.songID, u.slot, err)
				}
			}
		}
	}

	return nil
}

func parseCodecFallbackEvent(payload string) (fromCodec, toCodec, reason string, ok bool) {
	if strings.TrimSpace(payload) == "" {
		return "", "", "", false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(payload), &obj); err != nil {
		return "", "", "", false
	}
	from, okFrom := obj["from_codec"].(string)
	to, okTo := obj["to_codec"].(string)
	if !okFrom || !okTo {
		return "", "", "", false
	}
	from = strings.ToLower(strings.TrimSpace(from))
	to = strings.ToLower(strings.TrimSpace(to))
	if from == "" || to == "" || from == to {
		return "", "", "", false
	}
	if r, okReason := obj["reason"].(string); okReason {
		reason = strings.TrimSpace(r)
	}
	return from, to, reason, true
}

func parseItemCompletedFallbackFrom(payload string) (value string, hasString bool) {
	if strings.TrimSpace(payload) == "" {
		return "", false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(payload), &obj); err != nil {
		return "", false
	}
	raw, ok := obj["fallback_from"].(string)
	if !ok {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(raw)), true
}
