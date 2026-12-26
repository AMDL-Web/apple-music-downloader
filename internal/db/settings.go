package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"amdl/internal/config"
)

// Well-known config_meta keys persisted in amdl.db.
const (
	MetaConfigInitialized       = "config_initialized"
	MetaLegacyConfigImport      = "legacy_config_imported"
	MetaArtistSeparatorImported = "artist_separator_imported"
	MetaClassicAACBackfilled    = "classic_aac_backfilled"
	MetaLegacyHooksImport       = "legacy_hooks_imported"
	MetaHooksEnabled            = "hooks_enabled"
	metaBoolTrue                = "1"
	metaBoolFalse               = "0"
)

// WebhookRow is one persisted webhook entry in webhook_hooks, ordered by Position.
type WebhookRow struct {
	Name      string
	Position  int
	EntryJSON json.RawMessage
}

// readOnlySQLiteURI builds a cross-platform SQLite file: URI (RFC 8089 /
// https://www.sqlite.org/uri.html) for strict read-only inspection. Ensuring a
// leading slash produces file:///C:/... on Windows (empty authority) rather
// than file://C:/... (which SQLite rejects as an invalid URI authority).
func readOnlySQLiteURI(path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return readOnlySQLiteURIFromSlash(filepath.ToSlash(absPath)), nil
}

func readOnlySQLiteURIFromSlash(slashPath string) string {
	return sqliteFileURI(slashPath, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1000)"+extraWriterDSNParams)
}

func sqliteFileURI(slashPath, params string) string {
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	u := url.URL{
		Scheme:   "file",
		Path:     slashPath,
		RawQuery: params,
	}
	return u.String()
}

// InspectRuntimeConfig reads config_meta(config_initialized) and runtime_config
// from the SQLite database at path in strict read-only mode without creating
// files, changing permissions, creating backups, or running schema migrations.
// When path does not exist or predates the v13 runtime_config tables, it
// returns (false, nil, nil).
func InspectRuntimeConfig(ctx context.Context, path string) (initialized bool, entries map[string]json.RawMessage, err error) {
	if _, statErr := os.Stat(path); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return false, nil, nil
		}
		return false, nil, statErr
	}
	dsn, err := readOnlySQLiteURI(path)
	if err != nil {
		return false, nil, err
	}
	database, err := sql.Open(DriverName, dsn)
	if err != nil {
		return false, nil, err
	}
	defer func() { _ = database.Close() }()
	database.SetMaxOpenConns(1)

	hasMeta, hasConfig := false, false
	trows, err := database.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ('config_meta', 'runtime_config')`)
	if err != nil {
		return false, nil, fmt.Errorf("inspect sqlite tables: %w", err)
	}
	for trows.Next() {
		var name string
		if err := trows.Scan(&name); err != nil {
			_ = trows.Close()
			return false, nil, fmt.Errorf("scan sqlite table: %w", err)
		}
		switch name {
		case "config_meta":
			hasMeta = true
		case "runtime_config":
			hasConfig = true
		}
	}
	if err := trows.Err(); err != nil {
		_ = trows.Close()
		return false, nil, fmt.Errorf("iterate sqlite tables: %w", err)
	}
	_ = trows.Close()

	if hasMeta {
		var val string
		err := database.QueryRowContext(ctx, `SELECT value FROM config_meta WHERE key = ?`, MetaConfigInitialized).Scan(&val)
		if err == nil {
			initialized = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return false, nil, fmt.Errorf("inspect config_meta: %w", err)
		}
	}
	if !hasConfig {
		return initialized, nil, nil
	}
	rows, err := database.QueryContext(ctx, `SELECT key, value_json FROM runtime_config ORDER BY key ASC`)
	if err != nil {
		return false, nil, fmt.Errorf("inspect runtime_config: %w", err)
	}
	defer rows.Close()
	entries = map[string]json.RawMessage{}
	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			return false, nil, fmt.Errorf("scan runtime_config: %w", err)
		}
		entries[key] = json.RawMessage(val)
	}
	if err := rows.Err(); err != nil {
		return false, nil, fmt.Errorf("iterate runtime_config: %w", err)
	}
	return initialized, entries, nil
}

// LoadRuntimeConfig returns every persisted runtime_config key -> JSON value.
func (s *Store) LoadRuntimeConfig(ctx context.Context) (map[string]json.RawMessage, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT key, value_json FROM runtime_config ORDER BY key ASC`)
	if err != nil {
		return nil, fmt.Errorf("query runtime_config: %w", err)
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			return nil, fmt.Errorf("scan runtime_config: %w", err)
		}
		out[key] = json.RawMessage(val)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate runtime_config: %w", err)
	}
	return out, nil
}

// SaveRuntimeConfig atomically upserts the provided dotted config keys into
// runtime_config. Keys omitted from entries stay untouched.
func (s *Store) SaveRuntimeConfig(ctx context.Context, entries map[string]json.RawMessage) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin runtime_config save: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := upsertRuntimeConfigTx(ctx, tx, entries, formatTime(now()), false); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit runtime_config save: %w", err)
	}
	return nil
}

// GetConfigMeta returns the config_meta value for key and whether it exists.
func (s *Store) GetConfigMeta(ctx context.Context, key string) (string, bool, error) {
	return getConfigMeta(ctx, s.readDB, key)
}

func getConfigMeta(ctx context.Context, q rowQueryer, key string) (string, bool, error) {
	var val string
	err := q.QueryRowContext(ctx, `SELECT value FROM config_meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("get config_meta %s: %w", key, err)
	}
	return val, true, nil
}

// SetConfigMeta upserts one config_meta key.
func (s *Store) SetConfigMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO config_meta (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, formatTime(now()),
	)
	if err != nil {
		return fmt.Errorf("set config_meta %s: %w", key, err)
	}
	return nil
}

// DeleteConfigMeta deletes one config_meta key if present.
func (s *Store) DeleteConfigMeta(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM config_meta WHERE key = ?`, key)
	if err != nil {
		return fmt.Errorf("delete config_meta %s: %w", key, err)
	}
	return nil
}

// ImportLegacyConfig atomically imports legacy config.yaml entries into
// runtime_config once (guarded by MetaLegacyConfigImport) and also marks
// MetaConfigInitialized. Existing runtime_config rows are preserved via
// INSERT OR IGNORE so a partial state cannot lose newer writes.
func (s *Store) ImportLegacyConfig(ctx context.Context, entries map[string]json.RawMessage) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin legacy config import: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existing string
	err = tx.QueryRowContext(ctx, `SELECT value FROM config_meta WHERE key = ?`, MetaLegacyConfigImport).Scan(&existing)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("check %s: %w", MetaLegacyConfigImport, err)
	}

	ts := formatTime(now())
	if err := upsertRuntimeConfigTx(ctx, tx, entries, ts, true); err != nil {
		return false, err
	}
	for _, mk := range []string{MetaLegacyConfigImport, MetaConfigInitialized} {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO config_meta (key, value, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			mk, metaBoolTrue, ts,
		); err != nil {
			return false, fmt.Errorf("mark %s: %w", mk, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit legacy config import: %w", err)
	}
	return true, nil
}

// SeedInitialConfig applies first-start seeds (--init / local defaults) when
// MetaConfigInitialized has not yet been recorded, then unconditionally marks
// MetaConfigInitialized so later starts never overwrite settings saved via API.
func (s *Store) SeedInitialConfig(ctx context.Context, entries map[string]json.RawMessage) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin initial config seed: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existing string
	err = tx.QueryRowContext(ctx, `SELECT value FROM config_meta WHERE key = ?`, MetaConfigInitialized).Scan(&existing)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("check %s: %w", MetaConfigInitialized, err)
	}

	ts := formatTime(now())
	if err := upsertRuntimeConfigTx(ctx, tx, entries, ts, true); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO config_meta (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		MetaConfigInitialized, metaBoolTrue, ts,
	); err != nil {
		return false, fmt.Errorf("mark %s: %w", MetaConfigInitialized, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit initial config seed: %w", err)
	}
	return true, nil
}

func upsertRuntimeConfigTx(ctx context.Context, tx *sql.Tx, entries map[string]json.RawMessage, ts string, ignoreExisting bool) error {
	if len(entries) == 0 {
		return nil
	}
	query := `INSERT INTO runtime_config (key, value_json, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`
	if ignoreExisting {
		query = `INSERT OR IGNORE INTO runtime_config (key, value_json, updated_at) VALUES (?, ?, ?)`
	}
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return fmt.Errorf("prepare runtime_config write: %w", err)
	}
	defer stmt.Close()
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		if _, err := stmt.ExecContext(ctx, key, string(entries[key]), ts); err != nil {
			return fmt.Errorf("write runtime_config %s: %w", key, err)
		}
	}
	return nil
}

// LoadHooksState returns the master switch from config_meta (and whether it
// was explicitly stored) along with all persisted webhook_hooks in display order.
func (s *Store) LoadHooksState(ctx context.Context) (enabled bool, enabledSet bool, webhooks []WebhookRow, err error) {
	tx, err := s.readTx(ctx)
	if err != nil {
		return false, false, nil, err
	}
	defer tx.Rollback()
	if raw, ok, err := getConfigMeta(ctx, tx, MetaHooksEnabled); err != nil {
		return false, false, nil, err
	} else if ok {
		enabledSet = true
		enabled = raw == metaBoolTrue || raw == "true"
	}

	rows, err := tx.QueryContext(ctx, `SELECT name, position, entry_json FROM webhook_hooks ORDER BY position ASC, name ASC`)
	if err != nil {
		return false, false, nil, fmt.Errorf("query webhook_hooks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r WebhookRow
		var raw string
		if err := rows.Scan(&r.Name, &r.Position, &raw); err != nil {
			return false, false, nil, fmt.Errorf("scan webhook_hooks: %w", err)
		}
		r.EntryJSON = json.RawMessage(raw)
		webhooks = append(webhooks, r)
	}
	if err := rows.Err(); err != nil {
		return false, false, nil, fmt.Errorf("iterate webhook_hooks: %w", err)
	}
	return enabled, enabledSet, webhooks, nil
}

// SetHooksEnabled persists the hooks master switch in config_meta.
func (s *Store) SetHooksEnabled(ctx context.Context, enabled bool) error {
	val := metaBoolFalse
	if enabled {
		val = metaBoolTrue
	}
	return s.SetConfigMeta(ctx, MetaHooksEnabled, val)
}

// UpsertWebhookHook inserts or replaces one webhook entry in webhook_hooks.
// Updating an existing entry keeps its position; inserting a new entry appends
// it after the current maximum position.
func (s *Store) UpsertWebhookHook(ctx context.Context, name string, entryJSON []byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin webhook upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	ts := formatTime(now())
	res, err := tx.ExecContext(ctx,
		`UPDATE webhook_hooks SET entry_json = ?, updated_at = ? WHERE name = ?`,
		string(entryJSON), ts, name,
	)
	if err != nil {
		return fmt.Errorf("update webhook %q: %w", name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("webhook %q rows affected: %w", name, err)
	}
	if n == 0 {
		var maxPos int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), 0) FROM webhook_hooks`).Scan(&maxPos); err != nil {
			return fmt.Errorf("read max webhook position: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO webhook_hooks (name, position, entry_json, updated_at) VALUES (?, ?, ?, ?)`,
			name, maxPos+1, string(entryJSON), ts,
		); err != nil {
			return fmt.Errorf("insert webhook %q: %w", name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit webhook upsert: %w", err)
	}
	return nil
}

// DeleteWebhookHook deletes the named webhook entry and reports whether a row
// was removed.
func (s *Store) DeleteWebhookHook(ctx context.Context, name string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM webhook_hooks WHERE name = ?`, name)
	if err != nil {
		return false, fmt.Errorf("delete webhook %q: %w", name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete webhook %q rows affected: %w", name, err)
	}
	return n > 0, nil
}

// ImportLegacyHooks atomically imports the master switch and webhook entries
// from a legacy hooks.yaml once (guarded by MetaLegacyHooksImport). Command
// (exec) entries must never be passed here.
func (s *Store) ImportLegacyHooks(ctx context.Context, enabled bool, webhooks []WebhookRow) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin legacy hooks import: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existing string
	err = tx.QueryRowContext(ctx, `SELECT value FROM config_meta WHERE key = ?`, MetaLegacyHooksImport).Scan(&existing)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("check %s: %w", MetaLegacyHooksImport, err)
	}

	ts := formatTime(now())
	val := metaBoolFalse
	if enabled {
		val = metaBoolTrue
	}
	// Only set hooks_enabled if not already explicitly configured in DB.
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO config_meta (key, value, updated_at) VALUES (?, ?, ?)`,
		MetaHooksEnabled, val, ts,
	); err != nil {
		return false, fmt.Errorf("import %s: %w", MetaHooksEnabled, err)
	}
	if len(webhooks) > 0 {
		stmt, err := tx.PrepareContext(ctx,
			`INSERT OR IGNORE INTO webhook_hooks (name, position, entry_json, updated_at) VALUES (?, ?, ?, ?)`,
		)
		if err != nil {
			return false, fmt.Errorf("prepare legacy webhook insert: %w", err)
		}
		defer stmt.Close()
		for i, w := range webhooks {
			pos := w.Position
			if pos <= 0 {
				pos = i + 1
			}
			if _, err := stmt.ExecContext(ctx, w.Name, pos, string(w.EntryJSON), ts); err != nil {
				return false, fmt.Errorf("import webhook %q: %w", w.Name, err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO config_meta (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		MetaLegacyHooksImport, metaBoolTrue, ts,
	); err != nil {
		return false, fmt.Errorf("mark %s: %w", MetaLegacyHooksImport, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit legacy hooks import: %w", err)
	}
	return true, nil
}

// OutputRuleRow is one persisted row in output_rules.
type OutputRuleRow struct {
	ID       string
	Position int
	RuleJSON json.RawMessage
}

// LoadOutputRules returns all persisted output_rules rows in execution order.
func (s *Store) LoadOutputRules(ctx context.Context) ([]OutputRuleRow, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT id, position, rule_json FROM output_rules ORDER BY position ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("query output_rules: %w", err)
	}
	defer rows.Close()
	out := []OutputRuleRow{}
	for rows.Next() {
		var r OutputRuleRow
		var raw string
		if err := rows.Scan(&r.ID, &r.Position, &raw); err != nil {
			return nil, fmt.Errorf("scan output_rules: %w", err)
		}
		r.RuleJSON = json.RawMessage(raw)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate output_rules: %w", err)
	}
	return out, nil
}

// UpsertOutputRule inserts or replaces one rule row in output_rules. Updating
// preserves its position; inserting appends it after the current maximum.
func (s *Store) UpsertOutputRule(ctx context.Context, id string, ruleJSON []byte) error {
	return s.UpsertOutputRules(ctx, []OutputRuleRow{{ID: id, RuleJSON: ruleJSON}})
}

// UpsertOutputRules inserts or replaces one or more rule rows in a single
// SQLite transaction. Existing rows retain their position; new rows append in
// slice order after the current maximum. Any failure or context cancellation
// rolls back the entire batch.
func (s *Store) UpsertOutputRules(ctx context.Context, entries []OutputRuleRow) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin output rule upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	ts := formatTime(now())
	maxPos := -1
	for _, entry := range entries {
		res, err := tx.ExecContext(ctx,
			`UPDATE output_rules SET rule_json = ?, updated_at = ? WHERE id = ?`,
			string(entry.RuleJSON), ts, entry.ID,
		)
		if err != nil {
			return fmt.Errorf("update output rule %q: %w", entry.ID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("output rule %q rows affected: %w", entry.ID, err)
		}
		if n == 0 {
			if maxPos < 0 {
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), 0) FROM output_rules`).Scan(&maxPos); err != nil {
					return fmt.Errorf("read max output rule position: %w", err)
				}
			}
			maxPos++
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO output_rules (id, position, rule_json, updated_at) VALUES (?, ?, ?, ?)`,
				entry.ID, maxPos, string(entry.RuleJSON), ts,
			); err != nil {
				return fmt.Errorf("insert output rule %q: %w", entry.ID, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit output rule upsert: %w", err)
	}
	return nil
}

// DeleteOutputRule deletes rule id and reports whether a row was removed.
func (s *Store) DeleteOutputRule(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM output_rules WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete output rule %q: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete output rule %q rows affected: %w", id, err)
	}
	return n > 0, nil
}

// ReorderOutputRules updates every rule's position to match ids (1-based).
func (s *Store) ReorderOutputRules(ctx context.Context, ids []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin output rule reorder: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	ts := formatTime(now())
	stmt, err := tx.PrepareContext(ctx, `UPDATE output_rules SET position = ?, updated_at = ? WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare output rule reorder: %w", err)
	}
	defer stmt.Close()
	for i, id := range ids {
		if _, err := stmt.ExecContext(ctx, i+1, ts, id); err != nil {
			return fmt.Errorf("reorder output rule %q: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit output rule reorder: %w", err)
	}
	return nil
}

// ImportArtistSeparator atomically replaces the legacy setting with an ordered
// rule (or records completion and clears the legacy key when ruleJSON is empty).
// The marker outlives deletion so a read-only YAML override cannot resurrect a
// rule the user has removed.
func (s *Store) ImportArtistSeparator(ctx context.Context, id string, ruleJSON json.RawMessage) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	ts := formatTime(now())
	res, err := tx.ExecContext(ctx, `INSERT INTO config_meta(key,value,updated_at) VALUES (?,?,?) ON CONFLICT(key) DO NOTHING`, MetaArtistSeparatorImported, id, ts)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 && len(ruleJSON) > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO output_rules(id,position,rule_json,updated_at)
 SELECT ?,COALESCE(MAX(position),0)+1,?,? FROM output_rules`, id, string(ruleJSON), ts); err != nil {
			return false, err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM runtime_config WHERE key='download.artist_separator'`); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

// BackfillClassicAACQualityPriority runs once per database (guarded by
// MetaClassicAACBackfilled): if runtime_config persists a
// download.quality_priority containing "aac" (or legacy "aac-lc") without
// "aac-classic", it inserts "aac-classic" immediately after "aac". The marker
// is always recorded in the same transaction so a later manual removal of
// "aac-classic" is never undone on subsequent startups.
func (s *Store) BackfillClassicAACQualityPriority(ctx context.Context) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin classic aac backfill: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existing string
	err = tx.QueryRowContext(ctx, `SELECT value FROM config_meta WHERE key = ?`, MetaClassicAACBackfilled).Scan(&existing)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("check %s: %w", MetaClassicAACBackfilled, err)
	}

	ts := formatTime(now())
	changed := false
	var rawJSON string
	err = tx.QueryRowContext(ctx, `SELECT value_json FROM runtime_config WHERE key = ?`, "download.quality_priority").Scan(&rawJSON)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Absent key falls back to config.Default(), which already includes aac-classic.
	case err != nil:
		return false, fmt.Errorf("read download.quality_priority: %w", err)
	default:
		var priority []string
		if err := json.Unmarshal([]byte(rawJSON), &priority); err != nil {
			return false, fmt.Errorf("decode runtime_config key download.quality_priority: %w", err)
		}
		if next, ok := config.BackfillClassicAAC(priority); ok {
			encoded, err := json.Marshal(next)
			if err != nil {
				return false, fmt.Errorf("encode download.quality_priority: %w", err)
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE runtime_config SET value_json = ?, updated_at = ? WHERE key = ?`,
				string(encoded), ts, "download.quality_priority",
			); err != nil {
				return false, fmt.Errorf("update download.quality_priority: %w", err)
			}
			changed = true
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO config_meta (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		MetaClassicAACBackfilled, metaBoolTrue, ts,
	); err != nil {
		return false, fmt.Errorf("mark %s: %w", MetaClassicAACBackfilled, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit classic aac backfill: %w", err)
	}
	return changed, nil
}
