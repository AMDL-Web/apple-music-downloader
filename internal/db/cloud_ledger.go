package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"

	"amdl/internal/domain"
)

func (s *Store) CloudIdentity(ctx context.Context, account string) (string, uint32, error) {
	var id string
	var rev uint32
	read := func() error {
		return s.readDB.QueryRowContext(ctx, `SELECT persistent_library_id,last_daap_revision FROM cloud_account_state WHERE account_id=?`, account).Scan(&id, &rev)
	}
	err := read()
	if errors.Is(err, sql.ErrNoRows) {
		var b [8]byte
		rand.Read(b[:])
		_, err = s.db.ExecContext(ctx, `INSERT INTO cloud_account_state(account_id,persistent_library_id,updated_at) VALUES(?,?,?) ON CONFLICT(account_id) DO NOTHING`, account, fmt.Sprintf("%X", b), formatTime(now()))
		if err == nil {
			err = read()
		}
	}
	return id, rev, err
}

func (s *Store) CloudUpload(ctx context.Context, account, key string) (domain.CloudJobItem, bool, error) {
	var i domain.CloudJobItem
	err := s.readDB.QueryRowContext(ctx, `SELECT cloud_id,universal_id,title,artist_name,album_name,format,codec FROM cloud_upload_ledger WHERE account_id=? AND dedupe_key=?`, account, key).Scan(&i.CloudID, &i.UniversalID, &i.Title, &i.ArtistName, &i.AlbumName, &i.Format, &i.Codec)
	if errors.Is(err, sql.ErrNoRows) {
		return i, false, nil
	}
	return i, err == nil, err
}

// A non-nil snapshot is authoritative even when empty. Local deletes pass
// nil for revision so a later delta still covers other devices' edits.
func (s *Store) ReconcileCloudUploads(ctx context.Context, account string, revision *uint32, deleted []uint32, snapshot map[uint32]bool) error {
	return s.cloudWrite(ctx, func(tx *sql.Tx) error {
		if snapshot != nil {
			rows, err := tx.QueryContext(ctx, `SELECT DISTINCT cloud_id FROM cloud_upload_ledger WHERE account_id=?`, account)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id uint32
				if err := rows.Scan(&id); err != nil {
					return err
				}
				if !snapshot[id] {
					deleted = append(deleted, id)
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		for _, id := range deleted {
			if _, err := tx.ExecContext(ctx, `DELETE FROM cloud_upload_ledger WHERE account_id=? AND cloud_id=?`, account, id); err != nil {
				return err
			}
		}
		if revision != nil {
			_, err := tx.ExecContext(ctx, `UPDATE cloud_account_state SET last_daap_revision=?,updated_at=? WHERE account_id=?`, *revision, formatTime(now()), account)
			return err
		}
		return nil
	})
}
