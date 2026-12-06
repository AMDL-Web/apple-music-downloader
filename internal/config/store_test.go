package config

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestFileStoreWithFFmpegOverride(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	disk := Default()
	disk.Tools.FFmpeg = "/usr/local/bin/ffmpeg"
	if err := saveConfig(path, disk); err != nil {
		t.Fatal(err)
	}

	const bundled = "/Applications/AMDL.app/Contents/Resources/bin/ffmpeg"
	store := NewFileStoreWithFFmpeg(disk, path, bundled)

	if got := store.Get().Tools.FFmpeg; got != bundled {
		t.Fatalf("live tools.ffmpeg = %q, want %q", got, bundled)
	}
	if got := store.Saved().Tools.FFmpeg; got != disk.Tools.FFmpeg {
		t.Fatalf("saved tools.ffmpeg = %q, want %q", got, disk.Tools.FFmpeg)
	}
	if pending := store.PendingRestart(store.Saved()); len(pending) != 0 {
		t.Fatalf("PendingRestart(Saved) = %v, want empty", pending)
	}

	// Updating a runtime key keeps both the disk tools.ffmpeg and the live override.
	updated, err := store.UpdateAndSave(func(cur Config) (Config, error) {
		cur.Logging.Level = "debug"
		return cur, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Get().Tools.FFmpeg; got != bundled {
		t.Fatalf("live tools.ffmpeg after runtime update = %q, want %q", got, bundled)
	}
	if pending := store.PendingRestart(updated); len(pending) != 0 {
		t.Fatalf("PendingRestart(updated) = %v, want empty", pending)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Tools.FFmpeg != disk.Tools.FFmpeg {
		t.Fatalf("disk tools.ffmpeg after update = %q, want %q", reloaded.Tools.FFmpeg, disk.Tools.FFmpeg)
	}

	// Reload keeps the process override while applying runtime edits from disk.
	if err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := store.Get().Tools.FFmpeg; got != bundled {
		t.Fatalf("live tools.ffmpeg after Reload = %q, want %q", got, bundled)
	}

	// Restart keys other than tools.ffmpeg are still reported in PendingRestart.
	updated, err = store.UpdateAndSave(func(cur Config) (Config, error) {
		cur.Catalog.Language = "ja-JP"
		return cur, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pending := store.PendingRestart(updated); !reflect.DeepEqual(pending, []string{"catalog.language"}) {
		t.Fatalf("PendingRestart after catalog.language change = %v, want [catalog.language]", pending)
	}
}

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
	disk.Catalog.Language = "zh-Hant_TW"
	if err := saveConfig(path, disk); err != nil {
		t.Fatal(err)
	}
	if got := store.Saved().Catalog.Language; got != "zh-Hant_TW" {
		t.Fatalf("Saved() after external edit = %q, want zh-Hant_TW", got)
	}
}
