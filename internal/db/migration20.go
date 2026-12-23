package db

import (
	"context"
	"database/sql"
)

func migrateTo20(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	return execAll(ctx, tx, []string{
		`CREATE TABLE IF NOT EXISTS cloud_account_state (
 account_id TEXT PRIMARY KEY NOT NULL,
 persistent_library_id TEXT NOT NULL,
 last_daap_revision INTEGER NOT NULL DEFAULT 0,
 updated_at TEXT NOT NULL
 )`,
		`CREATE TABLE IF NOT EXISTS cloud_jobs (
 id TEXT PRIMARY KEY NOT NULL,
 kind TEXT NOT NULL,
 account_id TEXT NOT NULL,
 target_storefront TEXT NOT NULL,
 source_url TEXT NOT NULL DEFAULT '',
 source_storefront TEXT NOT NULL DEFAULT '',
 title TEXT NOT NULL,
 artist_name TEXT NOT NULL DEFAULT '',
 artwork_url TEXT NOT NULL DEFAULT '',
 options_json TEXT NOT NULL,
 input_json TEXT NOT NULL DEFAULT '{}',
 resolved_playlist_id TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL,
 error TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL,
 started_at TEXT,
 finished_at TEXT,
 updated_at TEXT NOT NULL
 )`,
		`CREATE INDEX IF NOT EXISTS idx_cloud_jobs_queue ON cloud_jobs(status,created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_cloud_jobs_account ON cloud_jobs(account_id,created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS cloud_job_items (
 id TEXT PRIMARY KEY NOT NULL,
 job_id TEXT NOT NULL REFERENCES cloud_jobs(id) ON DELETE CASCADE,
 position INTEGER NOT NULL,
 source_kind TEXT NOT NULL,
 source_ref TEXT NOT NULL,
 source_storefront TEXT NOT NULL DEFAULT '',
 isrc TEXT NOT NULL DEFAULT '',
 title TEXT NOT NULL DEFAULT '',
 artist_name TEXT NOT NULL DEFAULT '',
 album_name TEXT NOT NULL DEFAULT '',
 duration_ms INTEGER NOT NULL DEFAULT 0,
 status TEXT NOT NULL,
 outcome TEXT NOT NULL DEFAULT '',
 reason TEXT NOT NULL DEFAULT '',
 cloud_id INTEGER NOT NULL DEFAULT 0,
 universal_id TEXT NOT NULL DEFAULT '',
 target_catalog_id TEXT NOT NULL DEFAULT '',
 local_path TEXT NOT NULL DEFAULT '',
 uploaded_bytes INTEGER NOT NULL DEFAULT 0,
 format TEXT NOT NULL DEFAULT '',
 codec TEXT NOT NULL DEFAULT '',
 playlist_appended INTEGER NOT NULL DEFAULT 0,
 error TEXT NOT NULL DEFAULT '',
 updated_at TEXT NOT NULL,
 dedupe_key TEXT NOT NULL DEFAULT '',
 UNIQUE(job_id,position)
 )`,
		`CREATE TABLE IF NOT EXISTS cloud_upload_ledger (
 account_id TEXT NOT NULL,
 dedupe_key TEXT NOT NULL,
 source_ref TEXT NOT NULL,
 cloud_id INTEGER NOT NULL,
 universal_id TEXT NOT NULL,
 title TEXT NOT NULL,
 artist_name TEXT NOT NULL,
 album_name TEXT NOT NULL,
 format TEXT NOT NULL,
 codec TEXT NOT NULL,
 uploaded_at TEXT NOT NULL,
 PRIMARY KEY(account_id,dedupe_key)
 )`,
		`CREATE INDEX IF NOT EXISTS idx_cloud_ledger_id ON cloud_upload_ledger(account_id,cloud_id)`,
	})
}
