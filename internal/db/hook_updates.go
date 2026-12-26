package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"amdl/internal/domain"
	"amdl/internal/pathformat"
)

// ApplyHookFile commits a verified file and its replayable item snapshot
// together. Recheck ownership after probing outside the write transaction.
func (s *Store) ApplyHookFile(ctx context.Context, before, item domain.JobItem, clearDamage bool) (domain.Event, error) {
	key := domain.FileKey{OwnerKind: before.OwnerKind, OwnerID: before.OwnerID, SongID: before.AdamID, Slot: before.Slot}
	path := s.storedPath(item.OutputPath)
	var rev uint64
	ev, err := withTx(ctx, s.db, func(tx *sql.Tx) (domain.Event, error) {
		var zero domain.Event
		if err := checkPathFree(ctx, tx, key, path); err != nil {
			return zero, err
		}
		change, err := captureSong(ctx, tx, key)
		if err != nil {
			return zero, err
		}
		item.UpdatedAt = time.Now().UTC()
		stamp := formatTime(item.UpdatedAt)
		res, err := tx.ExecContext(ctx, `UPDATE files SET path=?,path_fold=?,codec=?,quality_label=?,bit_depth=?,sample_rate=?,bitrate=?,file_size=?,
 alac_damage=CASE WHEN ? THEN '' ELSE alac_damage END,
 lyrics_state=CASE WHEN ? THEN ? ELSE lyrics_state END,updated_at=?
 WHERE audio_state='done' AND path=? AND (last_run_id='' OR last_run_id=?) AND `+fileKeyWhere,
			append([]any{path, pathformat.FoldPath(path), item.Codec, item.QualityLabel, item.BitDepth, item.SampleRate, item.Bitrate, item.FileSize, clearDamage, item.LyricsStatus != before.LyricsStatus, item.LyricsStatus, stamp, s.storedPath(before.OutputPath), before.JobID}, fileKeyArgs(key)...)...)
		if err := requireFileRow(res, err); err != nil {
			return zero, err
		}
		res, err = tx.ExecContext(ctx, `UPDATE run_items SET output_path=?,codec=?,quality_label=?,bit_depth=?,sample_rate=?,bitrate=?,file_size=?,alac_damage=?,lyrics_status=?,updated_at=?
 WHERE id=? AND job_id=? AND status='completed' AND output_path=? AND updated_at=? AND owner_kind=? AND owner_id=? AND adam_id=? AND slot=?`,
			item.OutputPath, item.Codec, item.QualityLabel, item.BitDepth, item.SampleRate, item.Bitrate, item.FileSize, item.ALACDamage.MarshalColumn(), item.LyricsStatus, stamp, before.ID, before.JobID, before.OutputPath, formatTime(before.UpdatedAt), before.OwnerKind, before.OwnerID, before.AdamID, before.Slot)
		if err != nil {
			return zero, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return zero, err
		} else if n != 1 {
			return zero, errors.New("completed item changed while probing")
		}
		if err := change.apply(ctx, tx, item.UpdatedAt); err != nil {
			return zero, err
		}
		if rev, err = bumpFilesRevTx(ctx, tx, metaFilesExtRevKey, item.UpdatedAt); err != nil {
			return zero, err
		}
		raw, err := json.Marshal(item)
		if err != nil {
			return zero, err
		}
		return addEvent(ctx, tx, domain.Event{JobID: before.JobID, ItemID: before.ID, Type: domain.EventHookFileUpdated, Payload: raw})
	})
	if err == nil && rev > 0 {
		storeMaxUint64(&s.filesExtRev, rev)
	}
	return ev, err
}
