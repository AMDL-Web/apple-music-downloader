package db

import (
	"database/sql"
	"reflect"
	"testing"
)

func TestMigrateTo21Preserves20(t *testing.T) {
	t.Parallel()
	path := create1xDatabase(t)
	old, err := sql.Open(DriverName, path)
	if err != nil {
		t.Fatal(err)
	}
	old.SetMaxOpenConns(1)
	defer old.Close()
	if err = migrateWith(t.Context(), old, 20, migrationEnv{now: now()}); err != nil {
		t.Fatal(err)
	}
	before := dumpAll(t, old)
	if err = migrateWith(t.Context(), old, 21, migrationEnv{now: now()}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, dumpAll(t, old)) {
		t.Fatal("existing rows changed")
	}
	for _, name := range []string{"cloud_account_state", "cloud_jobs", "cloud_job_items", "cloud_upload_ledger"} {
		if len(columnsOf(t, old, name)) == 0 {
			t.Errorf("missing %s", name)
		}
	}
}
