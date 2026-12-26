package db

import (
	"context"
	"time"

	"amdl/internal/domain"
)

// PendingSlot is the part of a wanted, available slot needed to correlate a
// pending add with a run. Due uses the same predicate as DueSlots.
type PendingSlot struct {
	SongID    string
	Slot      string
	State     domain.AudioState
	Due       bool
	LastError string
}

// PendingSlots reads a record once for all its waiters. A nonempty songID
// restricts a single-song lookup to its main slot.
func (s *Store) PendingSlots(ctx context.Context, kind domain.ResourceKind, id, songID string, now time.Time) ([]PendingSlot, error) {
	join, err := slotJoin(kind)
	if err != nil {
		return nil, err
	}
	query := "SELECT f.song_id, f.slot, f.audio_state, " + slotDue + ", f.last_error FROM " + join
	args := []any{formatTime(now), id}
	if songID != "" {
		query += " AND f.song_id = ? AND f.slot = 'main'"
		args = append(args, songID)
	}
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingSlot
	for rows.Next() {
		var slot PendingSlot
		if err := rows.Scan(&slot.SongID, &slot.Slot, &slot.State, &slot.Due, &slot.LastError); err != nil {
			return nil, err
		}
		out = append(out, slot)
	}
	return out, rows.Err()
}
