package config

import (
	"path/filepath"
	"testing"
)

func TestSavedCacheReflectsDiskChanges(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	disk := Default()
	disk.Catalog.Language = "en-US"
	if err := saveConfig(path, disk); err != nil {
		t.Fatal(err)
	}
	store := NewFileStore(disk, path)
	if got := store.Saved().Catalog.Language; got != "en-US" {
		t.Fatalf("first Saved() = %q, want en-US", got)
	}
	// Second read hits cache cleanly.
	if got := store.Saved().Catalog.Language; got != "en-US" {
		t.Fatalf("cached Saved() = %q, want en-US", got)
	}
	// External edit to disk changes size/mtime and invalidates the cache.
	disk.Catalog.Language = "zh-Hans_CN"
	if err := saveConfig(path, disk); err != nil {
		t.Fatal(err)
	}
	if got := store.Saved().Catalog.Language; got != "zh-Hans_CN" {
		t.Fatalf("Saved() after external edit = %q, want zh-Hans_CN", got)
	}
}
