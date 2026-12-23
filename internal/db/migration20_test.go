package db

import (
	"database/sql"
	"reflect"
	"testing"
)

func TestMigrateTo20Preserves19(t *testing.T) {
	t.Parallel()
	path := create1xDatabase(t)
	old, err := sql.Open(DriverName, path)
	if err != nil {
		t.Fatal(err)
	}
	old.SetMaxOpenConns(1)
	if err = migrateWith(t.Context(), old, 19, migrationEnv{now: now()}); err != nil {
		t.Fatal(err)
	}
	before := dumpAll(t, old)
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if !reflect.DeepEqual(before, dumpAll(t, store.db)) {
		t.Fatal("existing rows changed")
	}
	for _, name := range []string{"cloud_account_state", "cloud_jobs", "cloud_job_items", "cloud_upload_ledger"} {
		if len(columnsOf(t, store.db, name)) == 0 {
			t.Errorf("missing %s", name)
		}
	}
}
