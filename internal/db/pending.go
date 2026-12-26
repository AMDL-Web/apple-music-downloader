package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"amdl/internal/domain"
)

// ErrPendingNotFound is returned when no pending add has the id.
var ErrPendingNotFound = errors.New("pending add not found")

// ErrPendingStorefrontConflict is returned when an artist pending add is
// submitted for a different storefront than an existing pending add for the
// same artist.
var ErrPendingStorefrontConflict = errors.New("pending artist storefront conflict")

// PendingStorefrontConflictError describes an incompatible storefront merge on
// an existing artist pending_adds row.
type PendingStorefrontConflictError struct {
	CatalogID           string
	ExistingStorefront  string
	RequestedStorefront string
}

func (e *PendingStorefrontConflictError) Error() string {
	existing := e.ExistingStorefront
	if existing == "" {
		existing = "default"
	}
	requested := e.RequestedStorefront
	if requested == "" {
		requested = "default"
	}
	return fmt.Sprintf("artist %s already has a pending download for storefront %s; wait for it to finish or remove it before adding storefront %s",
		e.CatalogID, existing, requested)
}

func (e *PendingStorefrontConflictError) Unwrap() error { return ErrPendingStorefrontConflict }

const pendingColumns = `id, kind, catalog_id, album_hint, source, priority, paused, include, overrides, added_at, attempts, last_error, state, storefront`

func scanPending(row jobScanner) (domain.PendingAdd, error) {
	var (
		p                                     domain.PendingAdd
		kind, source, overrides, added, state string
	)
	if err := row.Scan(&p.ID, &kind, &p.CatalogID, &p.AlbumHint, &source, &p.Priority, &p.Paused, &p.Include, &overrides,
		&added, &p.Attempts, &p.LastError, &state, &p.Storefront); err != nil {
		return domain.PendingAdd{}, err
	}
	var err error
	if p.Overrides, err = decodeOverrides(overrides); err != nil {
		return domain.PendingAdd{}, fmt.Errorf("pending add %d: %w", p.ID, err)
	}
	p.Kind, p.Source, p.State = domain.PendingAddKind(kind), domain.RecordSource(source), domain.PendingAddState(state)
	p.AddedAt = parseTime(added)
	return p, nil
}

const upsertPendingSQL = `INSERT INTO pending_adds(kind, catalog_id, album_hint, source, priority, paused, include, overrides, added_at, state, storefront)
	VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)
	ON CONFLICT(kind, catalog_id) DO UPDATE SET
		album_hint = CASE WHEN excluded.album_hint <> '' THEN excluded.album_hint ELSE album_hint END,
		priority = MIN(priority, excluded.priority),
		paused = paused AND excluded.paused,
		include = CASE
			WHEN kind = 'artist' THEN excluded.include
			WHEN include = '' THEN excluded.include
			ELSE include
		END,
		overrides = CASE WHEN excluded.overrides <> '' THEN excluded.overrides ELSE overrides END,
		storefront = CASE WHEN storefront = '' THEN excluded.storefront ELSE storefront END,
		attempts = 0, last_error = '', state = 'pending'`

func mergedPendingArtistTx(ctx context.Context, tx *sql.Tx, p domain.PendingAdd) (string, error) {
	if p.Kind != domain.PendingArtist {
		return p.Include, nil
	}
	incomingSF := strings.ToLower(strings.TrimSpace(p.Storefront))
	var existingInclude, existingSF string
	err := tx.QueryRowContext(ctx, `SELECT include, storefront FROM pending_adds WHERE kind = ? AND catalog_id = ?`, string(p.Kind), p.CatalogID).
		Scan(&existingInclude, &existingSF)
	if errors.Is(err, sql.ErrNoRows) {
		if p.Include == "" {
			return "", nil
		}
		if norm, ok := domain.ParseArtistInclude(p.Include); ok {
			return norm, nil
		}
		return domain.ArtistIncludeAll, nil
	}
	if err != nil {
		return "", err
	}
	existingSF = strings.ToLower(strings.TrimSpace(existingSF))
	if existingSF != incomingSF {
		return "", &PendingStorefrontConflictError{
			CatalogID:           p.CatalogID,
			ExistingStorefront:  existingSF,
			RequestedStorefront: incomingSF,
		}
	}
	return domain.UnionArtistInclude(existingInclude, p.Include), nil
}

// AddPending stores an add that needs a catalog read, one row per (kind,
// catalog id). Adding an existing one re-arms it (pending, no attempts),
// keeps the higher priority class, unpauses it unless the new add is paused,
// takes the new add's overrides and album hint when it has them, and takes
// the exact shelf-set union for artist includes (e.g. albums,music_videos +
// live -> albums,live,music_videos) when the storefront matches. Merging an
// artist pending add across incompatible storefronts is refused with
// ErrPendingStorefrontConflict so selections for one storefront are never
// silently executed against another. For other kinds, the storefront the add
// is read in is the first one given: a later add keeps it unless the row had
// none. It returns the stored row.
func (s *Store) AddPending(ctx context.Context, p domain.PendingAdd) (domain.PendingAdd, error) {
	if p.Kind == "" || p.CatalogID == "" || p.Source == "" {
		return domain.PendingAdd{}, fmt.Errorf("add pending: kind, catalog id and source are required")
	}
	if p.Priority == 0 {
		p.Priority = domain.PriorityManual
	}
	p.Storefront = strings.ToLower(strings.TrimSpace(p.Storefront))
	overrides, err := encodeOverrides(p.Overrides)
	if err != nil {
		return domain.PendingAdd{}, err
	}
	return withTx(ctx, s.db, func(tx *sql.Tx) (domain.PendingAdd, error) {
		mergedInclude, err := mergedPendingArtistTx(ctx, tx, p)
		if err != nil {
			if errors.Is(err, ErrPendingStorefrontConflict) {
				return domain.PendingAdd{}, err
			}
			return domain.PendingAdd{}, fmt.Errorf("merge pending include %s %s: %w", p.Kind, p.CatalogID, err)
		}
		if _, err := tx.ExecContext(ctx, upsertPendingSQL,
			string(p.Kind), p.CatalogID, p.AlbumHint, string(p.Source), p.Priority, p.Paused, mergedInclude, overrides, formatTime(p.AddedAt), p.Storefront); err != nil {
			return domain.PendingAdd{}, fmt.Errorf("add pending %s %s: %w", p.Kind, p.CatalogID, err)
		}
		return scanPending(tx.QueryRowContext(ctx, `SELECT `+pendingColumns+` FROM pending_adds WHERE kind = ? AND catalog_id = ?`, string(p.Kind), p.CatalogID))
	})
}

// AddPendingBatch upserts all adds in one transaction with a prepared statement.
func (s *Store) AddPendingBatch(ctx context.Context, adds []domain.PendingAdd) error {
	if len(adds) == 0 {
		return nil
	}
	encoded := make([]string, len(adds))
	for i := range adds {
		if adds[i].Kind == "" || adds[i].CatalogID == "" || adds[i].Source == "" {
			return fmt.Errorf("add pending: kind, catalog id and source are required")
		}
		var err error
		if encoded[i], err = encodeOverrides(adds[i].Overrides); err != nil {
			return err
		}
	}
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		stmt, err := tx.PrepareContext(ctx, upsertPendingSQL)
		if err != nil {
			return struct{}{}, err
		}
		defer stmt.Close()
		for i, p := range adds {
			if p.Priority == 0 {
				p.Priority = domain.PriorityManual
			}
			sf := strings.ToLower(strings.TrimSpace(p.Storefront))
			p.Storefront = sf
			mergedInclude, err := mergedPendingArtistTx(ctx, tx, p)
			if err != nil {
				if errors.Is(err, ErrPendingStorefrontConflict) {
					return struct{}{}, err
				}
				return struct{}{}, fmt.Errorf("merge pending include %s %s: %w", p.Kind, p.CatalogID, err)
			}
			if _, err := stmt.ExecContext(ctx,
				string(p.Kind), p.CatalogID, p.AlbumHint, string(p.Source), p.Priority, p.Paused, mergedInclude, encoded[i], formatTime(p.AddedAt), sf); err != nil {
				return struct{}{}, fmt.Errorf("add pending %s %s: %w", p.Kind, p.CatalogID, err)
			}
		}
		return struct{}{}, nil
	})
	return err
}

// ListPending returns the pending adds in state, oldest first; an empty state
// lists every row.
func (s *Store) ListPending(ctx context.Context, state domain.PendingAddState) ([]domain.PendingAdd, error) {
	query, args := `SELECT `+pendingColumns+` FROM pending_adds`, []any{}
	if state != "" {
		query += ` WHERE state = ?`
		args = append(args, string(state))
	}
	rows, err := s.readDB.QueryContext(ctx, query+` ORDER BY priority, added_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.PendingAdd{}
	for rows.Next() {
		p, err := scanPending(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeletePending removes a pending add: the resolver did it, or the user
// dropped it. Runs that name the record the add would have made (the 1.x
// import's stopped jobs) name none when that record does not exist and no
// other add will make it, as migration 8 left them (detachRunsOfMissingRecord).
func (s *Store) DeletePending(ctx context.Context, id int64) error {
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, deletePendingTx(ctx, tx, id)
	})
	return err
}

// CompletePending finishes a pending add after the resolver turns resolved into
// records. When a concurrent AddPending widened an artist add's include or
// changed the row's overrides or paused state while the catalog read was in
// flight, it keeps the row pending (narrowing an unchanged-overrides artist
// union to the unresolved complement) and reports remaining = true so the
// resolver runs again.
func (s *Store) CompletePending(ctx context.Context, resolved domain.PendingAdd) (bool, error) {
	resOverrides, err := encodeOverrides(resolved.Overrides)
	if err != nil {
		return false, err
	}
	return withTx(ctx, s.db, func(tx *sql.Tx) (bool, error) {
		var (
			curInclude, curOverrides, curStorefront string
			curPaused                               bool
		)
		if err := tx.QueryRowContext(ctx, `SELECT include, overrides, paused, storefront FROM pending_adds WHERE id = ?`, resolved.ID).
			Scan(&curInclude, &curOverrides, &curPaused, &curStorefront); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return false, err
		}
		sameMeta := curOverrides == resOverrides &&
			curPaused == resolved.Paused &&
			strings.EqualFold(strings.TrimSpace(curStorefront), strings.TrimSpace(resolved.Storefront))
		if resolved.Kind == domain.PendingArtist {
			norm := func(v string) string {
				if parsed, ok := domain.ParseArtistInclude(v); ok {
					return parsed
				}
				return domain.ArtistIncludeAll
			}
			curInc, resInc := norm(curInclude), norm(resolved.Include)
			if curInc != resInc {
				nextInc := curInc
				if sameMeta {
					rem, hasRem := domain.SubtractArtistInclude(curInc, resInc)
					if !hasRem {
						if err := deletePendingTx(ctx, tx, resolved.ID); err != nil && !errors.Is(err, ErrPendingNotFound) {
							return false, err
						}
						return false, nil
					}
					nextInc = rem
				}
				if _, err := tx.ExecContext(ctx, `UPDATE pending_adds SET include = ?, attempts = 0, last_error = '', state = 'pending' WHERE id = ?`,
					nextInc, resolved.ID); err != nil {
					return false, err
				}
				return true, nil
			}
		}
		if !sameMeta {
			if _, err := tx.ExecContext(ctx, `UPDATE pending_adds SET attempts = 0, last_error = '', state = 'pending' WHERE id = ?`,
				resolved.ID); err != nil {
				return false, err
			}
			return true, nil
		}
		if err := deletePendingTx(ctx, tx, resolved.ID); err != nil && !errors.Is(err, ErrPendingNotFound) {
			return false, err
		}
		return false, nil
	})
}

func deletePendingTx(ctx context.Context, tx *sql.Tx, id int64) error {
	var kind, catalogID, albumHint string
	if err := tx.QueryRowContext(ctx, `SELECT kind, catalog_id, album_hint FROM pending_adds WHERE id = ?`, id).
		Scan(&kind, &catalogID, &albumHint); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPendingNotFound
		}
		return err
	}
	if err := requirePendingRow(tx.ExecContext(ctx, `DELETE FROM pending_adds WHERE id = ?`, id)); err != nil {
		return err
	}
	switch domain.PendingAddKind(kind) {
	case domain.PendingAlbum:
		return detachRunsOfMissingRecord(ctx, tx, domain.ResourceAlbum, catalogID)
	case domain.PendingPlaylist:
		return detachRunsOfMissingRecord(ctx, tx, domain.ResourcePlaylist, catalogID)
	case domain.PendingSong:
		if albumHint != "" {
			return detachRunsOfMissingRecord(ctx, tx, domain.ResourceAlbum, albumHint)
		}
	}
	return nil
}

// detachRunsOfMissingRecord stores no record on the runs of kind/id when that
// record does not exist and no pending add will make it: an add of the same
// kind and id, or a song add whose album hint is the album. A run must not
// name a record that is not there, since a retry or a record delete of it
// would find none.
func detachRunsOfMissingRecord(ctx context.Context, tx *sql.Tx, kind domain.ResourceKind, id string) error {
	table, err := recordTable(kind)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE runs SET resource_kind = NULL, resource_id = NULL
		WHERE resource_kind = ?1 AND resource_id = ?2
		AND NOT EXISTS (SELECT 1 FROM `+table+` r WHERE r.id = ?2)
		AND NOT EXISTS (SELECT 1 FROM pending_adds p WHERE p.kind = ?1 AND p.catalog_id = ?2)
		AND NOT (?1 = 'album' AND EXISTS (SELECT 1 FROM pending_adds p WHERE p.kind = 'song' AND p.album_hint = ?2))`,
		string(kind), id)
	if err != nil {
		return fmt.Errorf("detach the runs of %s %s: %w", kind, id, err)
	}
	return nil
}

// RecordPendingFailure counts a failed resolve of a pending add and, when
// giveUp is set, moves it to failed.
func (s *Store) RecordPendingFailure(ctx context.Context, id int64, errText string, giveUp bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE pending_adds SET attempts = attempts + 1, last_error = ?,
		state = CASE WHEN ? THEN 'failed' ELSE state END WHERE id = ?`, errText, giveUp, id)
	return requirePendingRow(res, err)
}

// RetryPending re-arms a failed pending add.
func (s *Store) RetryPending(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE pending_adds SET attempts = 0, last_error = '', state = 'pending' WHERE id = ?`, id)
	return requirePendingRow(res, err)
}

func requirePendingRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrPendingNotFound
	}
	return nil
}
