package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"amdl/internal/domain"
)

// ErrAccountNotFound is returned when no account has the id.
var ErrAccountNotFound = errors.New("account not found")

const accountColumns = `id, name, region, position, library_sync, apple_library, enabled, state, added_at, seen_at`

func scanAccount(row jobScanner) (domain.Account, error) {
	var (
		a            domain.Account
		state, added string
		seen         sql.NullString
	)
	if err := row.Scan(&a.ID, &a.Name, &a.Region, &a.Position, &a.LibrarySync, &a.AppleLibrary, &a.Enabled, &state, &added, &seen); err != nil {
		return domain.Account{}, err
	}
	a.State = domain.AccountState(state)
	a.AddedAt = parseTime(added)
	a.SeenAt = parseOptionalTime(seen)
	return a, nil
}

// ListAccounts returns every account, the default (position 0) first.
func (s *Store) ListAccounts(ctx context.Context) ([]domain.Account, error) {
	return listAccounts(ctx, s.readDB)
}

func listAccounts(ctx context.Context, q rowsQueryer) ([]domain.Account, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+accountColumns+` FROM accounts ORDER BY position, added_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Account{}
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetAccount returns the account with id, or ErrAccountNotFound.
func (s *Store) GetAccount(ctx context.Context, id string) (domain.Account, error) {
	a, err := scanAccount(s.readDB.QueryRowContext(ctx, `SELECT `+accountColumns+` FROM accounts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Account{}, ErrAccountNotFound
	}
	return a, err
}

// SeenAccount is one account a discovery found.
type SeenAccount struct {
	ID     string
	Name   string
	Region string
}

// AccountDiscovery is one discovery's result, applied by SyncAccounts.
type AccountDiscovery struct {
	// Seen are the accounts the wrapper reports, in its order.
	Seen []SeenAccount
	// Complete says Seen is every account the wrapper holds, so an account
	// not in it is marked missing. A discovery that could not tell (the
	// wrapper did not answer) leaves the states alone.
	Complete bool
	// Adopt is the account that takes over the rows without an account
	// (account_id '', the anchor and Apple library cache of a database from
	// before accounts) when the table has no account yet. It becomes the
	// default, with its library-sync switch set to AdoptLibrarySync and its
	// Apple library switch on, as the single account had them. Empty, or an
	// id not in Seen, adopts the first of Seen with an id.
	Adopt            string
	AdoptLibrarySync bool
	Now              time.Time
}

// AccountsSync reports what SyncAccounts changed.
type AccountsSync struct {
	// Added are the accounts seen for the first time.
	Added []string
	// Adopted is the account that took over the rows without an account;
	// empty when there was no adoption.
	Adopted string
}

// SyncAccounts applies a discovery in one transaction. A known account takes
// the name and region the wrapper reports (an empty one keeps the stored
// value) and becomes active; a new one is appended after the others with
// apple_library on and library_sync off, except the first account of an empty
// table, which adopts the rows without an account (AccountDiscovery.Adopt). Rows without an account
// found later, when the table has accounts, go to the default account with
// its switches unchanged. With Complete, an account
// the discovery did not report is marked missing; it keeps its row, position
// and switches.
func (s *Store) SyncAccounts(ctx context.Context, d AccountDiscovery) (AccountsSync, error) {
	if d.Now.IsZero() {
		d.Now = now()
	}
	stamp := formatTime(d.Now)
	return withTx(ctx, s.db, func(tx *sql.Tx) (AccountsSync, error) {
		var out AccountsSync
		existing, err := listAccounts(ctx, tx)
		if err != nil {
			return out, err
		}
		known := make(map[string]domain.Account, len(existing))
		next := 0
		for _, a := range existing {
			known[a.ID] = a
			next = max(next, a.Position+1)
		}
		adopt := ""
		if len(existing) == 0 {
			for _, seen := range d.Seen {
				if seen.ID != "" && (adopt == "" || seen.ID == d.Adopt) {
					adopt = seen.ID
				}
			}
		}
		// Precompute which existing IDs are present in this discovery so a
		// newly signed-in account can safely take over a missing legacy row
		// with the same Apple ID name without touching any active row.
		incomingIDs := make(map[string]bool, len(d.Seen))
		for _, seen := range d.Seen {
			if seen.ID != "" {
				incomingIDs[seen.ID] = true
			}
		}
		replacedMissing := make(map[string]bool)
		findMissingByName := func(name string) (domain.Account, bool) {
			name = strings.TrimSpace(name)
			if name == "" {
				return domain.Account{}, false
			}
			for _, a := range existing {
				if a.State != domain.AccountMissing || incomingIDs[a.ID] || replacedMissing[a.ID] {
					continue
				}
				if strings.EqualFold(strings.TrimSpace(a.Name), name) {
					return a, true
				}
			}
			return domain.Account{}, false
		}
		seenIDs := make(map[string]bool, len(d.Seen))
		if adopt != "" {
			next = 1
		}
		for _, seen := range d.Seen {
			if seen.ID == "" || seenIDs[seen.ID] {
				continue
			}
			seenIDs[seen.ID] = true
			region := strings.ToLower(strings.TrimSpace(seen.Region))
			if _, ok := known[seen.ID]; ok {
				if _, err := tx.ExecContext(ctx, `UPDATE accounts SET
					name = CASE WHEN ? <> '' THEN ? ELSE name END,
					region = CASE WHEN ? <> '' THEN ? ELSE region END,
					state = 'active', seen_at = ? WHERE id = ?`,
					seen.Name, seen.Name, region, region, stamp, seen.ID); err != nil {
					return out, fmt.Errorf("update account %s: %w", seen.ID, err)
				}
				continue
			}
			position, librarySync, appleLibrary, enabled := next, false, true, true
			var replacing *domain.Account
			if old, ok := findMissingByName(seen.Name); ok {
				replacing = &old
				replacedMissing[old.ID] = true
				position, librarySync, appleLibrary, enabled = old.Position, old.LibrarySync, old.AppleLibrary, old.Enabled
			} else if seen.ID == adopt {
				position, librarySync, appleLibrary, enabled = 0, d.AdoptLibrarySync, true, true
			} else {
				next++
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO accounts(`+accountColumns+`) VALUES(?, ?, ?, ?, ?, ?, ?, 'active', ?, ?)`,
				seen.ID, seen.Name, region, position, librarySync, appleLibrary, enabled, stamp, stamp); err != nil {
				return out, fmt.Errorf("add account %s: %w", seen.ID, err)
			}
			if replacing != nil {
				// Only a running worker can have a receipt in flight. Preserve the
				// original claimant across further replacements until this run ends.
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO config_meta(key,value,updated_at)
					SELECT ? || id,account_id,? FROM cloud_jobs WHERE account_id=? AND status='running'`,
					cloudJobMigratedMetaPrefix, stamp, replacing.ID); err != nil {
					return out, fmt.Errorf("record migrating cloud job claimant: %w", err)
				}
				if err := transferAccountRows(ctx, tx, replacing.ID, seen.ID); err != nil {
					return out, err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM accounts WHERE id = ?`, replacing.ID); err != nil {
					return out, fmt.Errorf("remove replaced account %s: %w", replacing.ID, err)
				}
			}
			out.Added = append(out.Added, seen.ID)
		}
		if adopt == "" && len(existing) > 0 {
			// Rows without an account left behind by an earlier discovery
			// go to the default account.
			unowned, err := hasUnowned(ctx, tx)
			if err != nil {
				return out, err
			}
			if unowned {
				current, err := listAccounts(ctx, tx)
				if err != nil {
					return out, err
				}
				if len(current) > 0 {
					adopt = current[0].ID
				}
			}
		}
		if adopt != "" {
			if err := adoptUnowned(ctx, tx, adopt); err != nil {
				return out, err
			}
			out.Adopted = adopt
		}
		if d.Complete {
			for _, a := range existing {
				if !seenIDs[a.ID] && !replacedMissing[a.ID] && a.State != domain.AccountMissing {
					if _, err := tx.ExecContext(ctx, `UPDATE accounts SET state = 'missing' WHERE id = ?`, a.ID); err != nil {
						return out, fmt.Errorf("mark account %s missing: %w", a.ID, err)
					}
				}
			}
		}
		current, err := listAccounts(ctx, tx)
		if err != nil {
			return out, err
		}
		if promoted, changed := promoteEnabledDefault(current); changed {
			if err := renumberAccounts(ctx, tx, promoted); err != nil {
				return out, err
			}
		}
		return out, nil
	})
}

// accountTables are the tables whose rows belong to one account (keyed by
// account_id). Child rows in cloud_job_items reference cloud_jobs(id) and must
// be deleted explicitly before deleting cloud_jobs because Store connections
// do not enable PRAGMA foreign_keys.
var accountTables = []string{
	"library_sync_anchor",
	"apple_library_items",
	"apple_library_playlist_tracks",
	"apple_library_meta",
	"cloud_account_state",
	"cloud_upload_ledger",
	"cloud_jobs",
}

// hasUnowned reports whether any table holds rows without an account.
func hasUnowned(ctx context.Context, tx *sql.Tx) (bool, error) {
	for _, table := range accountTables {
		var found int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM `+table+` WHERE account_id = '' LIMIT 1`).Scan(&found)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("look for %s rows without an account: %w", table, err)
		}
	}
	return false, nil
}

// adoptUnowned hands the rows without an account to id.
func adoptUnowned(ctx context.Context, tx *sql.Tx, id string) error {
	return transferAccountRows(ctx, tx, "", id)
}

// transferAccountRows moves every per-account table's rows from fromID to toID,
// keeping any row toID already holds on conflict and dropping leftovers.
func transferAccountRows(ctx context.Context, tx *sql.Tx, fromID, toID string) error {
	for _, table := range accountTables {
		if _, err := tx.ExecContext(ctx, `UPDATE OR IGNORE `+table+` SET account_id = ? WHERE account_id = ?`, toID, fromID); err != nil {
			return fmt.Errorf("transfer %s rows from %q to %q: %w", table, fromID, toID, err)
		}
		if table == "cloud_jobs" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM cloud_job_items WHERE job_id IN (SELECT id FROM cloud_jobs WHERE account_id = ?)`, fromID); err != nil {
				return fmt.Errorf("clean transferred cloud_job_items rows for %q: %w", fromID, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE account_id = ?`, fromID); err != nil {
			return fmt.Errorf("clean transferred %s rows for %q: %w", table, fromID, err)
		}
	}
	return nil
}

// ResetLegacyAccountsForMigration clears all legacy account rows while moving
// the default account's per-account rows (library sync anchor, Apple library
// cache, and cloud library state/ledger/jobs) back to unowned (account_id = ”)
// so the first native account signed in adopts them.
func (s *Store) ResetLegacyAccountsForMigration(ctx context.Context) error {
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		existing, err := listAccounts(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		if len(existing) > 0 {
			defID := existing[0].ID
			if _, err := tx.ExecContext(ctx, `DELETE FROM cloud_job_items WHERE job_id IN (SELECT id FROM cloud_jobs WHERE account_id <> ?)`, defID); err != nil {
				return struct{}{}, fmt.Errorf("prune legacy cloud_job_items rows: %w", err)
			}
			for _, table := range accountTables {
				if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE account_id <> ?`, defID); err != nil {
					return struct{}{}, fmt.Errorf("prune legacy %s rows: %w", table, err)
				}
			}
			if err := transferAccountRows(ctx, tx, defID, ""); err != nil {
				return struct{}{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM config_meta WHERE key GLOB ?`, cloudJobMigratedMetaPrefix+"*"); err != nil {
			return struct{}{}, fmt.Errorf("clear legacy cloud job migration metadata: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM accounts`); err != nil {
			return struct{}{}, fmt.Errorf("clear legacy accounts: %w", err)
		}
		return struct{}{}, nil
	})
	return err
}

// AccountPatch changes an account's switches or position; a nil field stays.
type AccountPatch struct {
	Enabled      *bool
	LibrarySync  *bool
	AppleLibrary *bool
	// Position moves the account there, shifting the ones between; 0 makes
	// it the default. A position past the end moves it last.
	Position *int
}

// UpdateAccount applies p to the account with id and returns it.
func (s *Store) UpdateAccount(ctx context.Context, id string, p AccountPatch) (domain.Account, error) {
	return withTx(ctx, s.db, func(tx *sql.Tx) (domain.Account, error) {
		accounts, err := listAccounts(ctx, tx)
		if err != nil {
			return domain.Account{}, err
		}
		from := -1
		for i, a := range accounts {
			if a.ID == id {
				from = i
			}
		}
		if from < 0 {
			return domain.Account{}, ErrAccountNotFound
		}
		if p.LibrarySync != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET library_sync = ? WHERE id = ?`, *p.LibrarySync, id); err != nil {
				return domain.Account{}, err
			}
		}
		if p.AppleLibrary != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET apple_library = ? WHERE id = ?`, *p.AppleLibrary, id); err != nil {
				return domain.Account{}, err
			}
		}
		if p.Enabled != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET enabled = ? WHERE id = ?`, *p.Enabled, id); err != nil {
				return domain.Account{}, err
			}
			accounts[from].Enabled = *p.Enabled
		}
		order := accounts
		orderChanged := false
		if p.Position != nil {
			to := min(max(*p.Position, 0), len(order)-1)
			moved := order[from]
			order = append(append([]domain.Account{}, order[:from]...), order[from+1:]...)
			order = append(order[:to], append([]domain.Account{moved}, order[to:]...)...)
			orderChanged = true
		}
		if promoted, changed := promoteEnabledDefault(order); changed {
			order = promoted
			orderChanged = true
		}
		if orderChanged {
			if err := renumberAccounts(ctx, tx, order); err != nil {
				return domain.Account{}, err
			}
		}
		a, err := scanAccount(tx.QueryRowContext(ctx, `SELECT `+accountColumns+` FROM accounts WHERE id = ?`, id))
		return a, err
	})
}

// promoteEnabledDefault keeps position 0 on an enabled account whenever one
// exists (preferring an active enabled account over a missing one), so
// disabling or deleting the default account hands the default role to the next
// usable account immediately.
func promoteEnabledDefault(order []domain.Account) ([]domain.Account, bool) {
	if len(order) <= 1 || order[0].Enabled {
		return order, false
	}
	promote := -1
	for i := 1; i < len(order); i++ {
		if order[i].Enabled && order[i].State == domain.AccountActive {
			promote = i
			break
		}
	}
	if promote < 0 {
		for i := 1; i < len(order); i++ {
			if order[i].Enabled {
				promote = i
				break
			}
		}
	}
	if promote <= 0 {
		return order, false
	}
	picked := order[promote]
	next := make([]domain.Account, 0, len(order))
	next = append(next, picked)
	next = append(next, order[:promote]...)
	next = append(next, order[promote+1:]...)
	return next, true
}

// renumberAccounts stores order's positions as 0, 1, 2 and so on.
func renumberAccounts(ctx context.Context, tx *sql.Tx, order []domain.Account) error {
	for i, a := range order {
		if a.Position == i {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET position = ? WHERE id = ?`, i, a.ID); err != nil {
			return fmt.Errorf("move account %s: %w", a.ID, err)
		}
	}
	return nil
}

// DeleteAccount removes the account with id and everything amdl keeps for
// it alone: its library-sync anchor, Apple library cache, and iCloud Music
// Library state (cloud_account_state, cloud_upload_ledger, cloud_jobs, and
// their cloud_job_items). Records, files and runs stay. The accounts after it
// move up, so a deleted default hands that role to the next account.
// Leave a running worker's entire batch of account files alone until it
// exits. A cancelled sibling can own a file the running job is still using.
func (s *Store) DeleteAccount(ctx context.Context, id string) error {
	running, err := withTx(ctx, s.db, func(tx *sql.Tx) (bool, error) {
		res, err := tx.ExecContext(ctx, `DELETE FROM accounts WHERE id = ?`, id)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return false, err
		} else if n == 0 {
			return false, ErrAccountNotFound
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO config_meta(key,value,updated_at) VALUES(?,'1',?)`,
			accountsTableActiveMetaKey, formatTime(now())); err != nil {
			return false, err
		}
		var running bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cloud_jobs WHERE account_id=? AND status='running')`, id).Scan(&running); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM config_meta WHERE key IN (SELECT ? || id FROM cloud_jobs WHERE account_id = ?)`, cloudJobMigratedMetaPrefix, id); err != nil {
			return false, fmt.Errorf("delete cloud job migration metadata for account %s: %w", id, err)
		}
		// Read ownership here, including any SyncAccounts replacements. Removing
		// the job makes its staged files eligible only when this transaction commits.
		if _, err := tx.ExecContext(ctx, `UPDATE config_meta SET value=json_set(value,'$.AccountID',?)
			WHERE key IN (SELECT ? || id FROM cloud_jobs WHERE account_id=?)`, id, cloudCleanupPendingMetaPrefix, id); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM cloud_job_items WHERE job_id IN (SELECT id FROM cloud_jobs WHERE account_id = ?)`, id); err != nil {
			return false, fmt.Errorf("delete the cloud_job_items rows of account %s: %w", id, err)
		}
		for _, table := range accountTables {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE account_id = ?`, id); err != nil {
				return false, fmt.Errorf("delete the %s rows of account %s: %w", table, id, err)
			}
		}
		rest, err := listAccounts(ctx, tx)
		if err != nil {
			return false, err
		}
		if promoted, changed := promoteEnabledDefault(rest); changed {
			rest = promoted
		}
		return running, renumberAccounts(ctx, tx, rest)
	})
	if err == nil && !running {
		s.CleanupCloudFiles(context.WithoutCancel(ctx), id, "")
	}
	return err
}
