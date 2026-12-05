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
		cur.Wrapper.Address = "http://127.0.0.1:29999"
		return cur, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pending := store.PendingRestart(updated); !reflect.DeepEqual(pending, []string{"wrapper.address"}) {
		t.Fatalf("PendingRestart after wrapper.address change = %v, want [wrapper.address]", pending)
	}
}

func TestSavedCacheReflectsDiskChanges(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	disk := Default()
	disk.Wrapper.Address = "http://127.0.0.1:20020"
	if err := saveConfig(path, disk); err != nil {
		t.Fatal(err)
	}
	store := NewFileStore(disk, path)
	if got := store.Saved().Wrapper.Address; got != "http://127.0.0.1:20020" {
		t.Fatalf("first Saved() = %q, want 20020", got)
	}
	// Second read hits cache cleanly.
	if got := store.Saved().Wrapper.Address; got != "http://127.0.0.1:20020" {
		t.Fatalf("cached Saved() = %q, want 20020", got)
	}
	// External edit to disk changes size/mtime and invalidates the cache.
	disk.Wrapper.Address = "http://127.0.0.1:200210"
	if err := saveConfig(path, disk); err != nil {
		t.Fatal(err)
	}
	if got := store.Saved().Wrapper.Address; got != "http://127.0.0.1:200210" {
		t.Fatalf("Saved() after external edit = %q, want 200210", got)
	}
}

func TestFileStoreWithWrapperAddressOverride(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	disk := Default()
	disk.Wrapper.Address = "http://wrapper-manager:8080"
	if err := saveConfig(path, disk); err != nil {
		t.Fatal(err)
	}

	const managed = "http://127.0.0.1:41234"
	store := NewFileStoreWithOptions(disk, path, FileStoreOptions{WrapperAddress: managed})

	if got := store.Get().Wrapper.Address; got != managed {
		t.Fatalf("live wrapper.address = %q, want %q", got, managed)
	}
	if got := store.Saved().Wrapper.Address; got != managed {
		t.Fatalf("saved wrapper.address = %q, want %q", got, managed)
	}
	if pending := store.PendingRestart(store.Saved()); len(pending) != 0 {
		t.Fatalf("PendingRestart(Saved) = %v, want empty", pending)
	}

	// Updating another setting sees the managed address in mutate(cur) so
	// managed_wrapper checks do not reject unrelated Settings saves.
	updated, err := store.UpdateAndSave(func(cur Config) (Config, error) {
		if cur.Wrapper.Address != managed {
			t.Fatalf("mutate cur.Wrapper.Address = %q, want %q", cur.Wrapper.Address, managed)
		}
		cur.Logging.Level = "debug"
		return cur, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pending := store.PendingRestart(updated); len(pending) != 0 {
		t.Fatalf("PendingRestart(updated) = %v, want empty", pending)
	}
	if got := store.Get().Logging.Level; got != "debug" {
		t.Fatalf("live logging.level = %q, want debug", got)
	}
}
