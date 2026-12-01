package localffmpeg

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func writeFakeBin(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestCurrentAndWriteRecord(t *testing.T) {
	dataDir := t.TempDir()
	binName := BinaryName(runtime.GOOS)
	rel := "versions/ffmpeg-8.1.4-amdl.1/" + binName
	abs := filepath.Join(Dir(dataDir), filepath.FromSlash(rel))
	writeFakeBin(t, abs)

	want := Record{
		Version:     "8.1.4",
		Tag:         "ffmpeg-8.1.4-amdl.1",
		Platform:    runtime.GOOS + "-" + runtime.GOARCH,
		SHA256:      "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		RelPath:     rel,
		InstalledAt: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
	}
	if err := WriteRecord(dataDir, want); err != nil {
		t.Fatalf("WriteRecord: %v", err)
	}
	gotPath, gotRec, ok := Current(dataDir)
	if !ok {
		t.Fatal("Current returned false")
	}
	if gotPath != abs {
		t.Errorf("path = %q, want %q", gotPath, abs)
	}
	if gotRec.Version != want.Version || gotRec.Tag != want.Tag || gotRec.RelPath != want.RelPath {
		t.Errorf("record = %+v, want %+v", gotRec, want)
	}
}

func TestCurrentRejectsUnsafeRelPath(t *testing.T) {
	dataDir := t.TempDir()
	dir := Dir(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dataDir, "outside-ffmpeg")
	writeFakeBin(t, outside)

	raw := `{"version":"8.1.4","rel_path":"../outside-ffmpeg"}`
	if err := os.WriteFile(filepath.Join(dir, InstalledFile), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, _, ok := Current(dataDir); ok {
		t.Fatalf("Current accepted traversal path: %q", p)
	}
}

func TestResolvePrecedenceAndStaleManagedFallback(t *testing.T) {
	dataDir := t.TempDir()
	binName := BinaryName(runtime.GOOS)
	rel := "versions/ffmpeg-8.1.4-amdl.1/" + binName
	managedBin := filepath.Join(Dir(dataDir), filepath.FromSlash(rel))
	writeFakeBin(t, managedBin)
	if err := WriteRecord(dataDir, Record{Version: "8.1.4", RelPath: rel}); err != nil {
		t.Fatal(err)
	}

	sysBin := filepath.Join(t.TempDir(), binName)
	writeFakeBin(t, sysBin)
	customBin := filepath.Join(t.TempDir(), "custom-ffmpeg")
	writeFakeBin(t, customBin)

	look := func(name string) (string, error) {
		switch name {
		case "ffmpeg":
			return sysBin, nil
		case customBin:
			return customBin, nil
		default:
			if fi, err := os.Stat(name); err == nil && !fi.IsDir() {
				return name, nil
			}
			return "", errors.New("not found")
		}
	}

	// Default "ffmpeg" prefers managed over system.
	p, isManaged, err := Resolve(dataDir, "ffmpeg", look)
	if err != nil || !isManaged || p != managedBin {
		t.Fatalf("default resolve = (%q, %v, %v), want (%q, true, nil)", p, isManaged, err, managedBin)
	}

	// Explicit custom path wins over managed.
	p, isManaged, err = Resolve(dataDir, customBin, look)
	if err != nil || isManaged || p != customBin {
		t.Fatalf("custom resolve = (%q, %v, %v), want (%q, false, nil)", p, isManaged, err, customBin)
	}

	// Missing explicit non-managed path returns an error instead of silently falling back.
	if _, _, err := Resolve(dataDir, filepath.Join(t.TempDir(), "missing"), look); err == nil {
		t.Fatal("missing explicit path unexpectedly fell back")
	}

	// Stale managed path falls back to current managed binary.
	staleOld := filepath.Join(Dir(dataDir), "versions", "ffmpeg-8.0.1-old", binName)
	p, isManaged, err = Resolve(dataDir, staleOld, look)
	if err != nil || !isManaged || p != managedBin {
		t.Fatalf("stale managed -> current = (%q, %v, %v), want (%q, true, nil)", p, isManaged, err, managedBin)
	}

	// When the active managed binary is also gone, stale managed path falls back to PATH.
	if err := os.Remove(managedBin); err != nil {
		t.Fatal(err)
	}
	p, isManaged, err = Resolve(dataDir, staleOld, look)
	if err != nil || isManaged || p != sysBin {
		t.Fatalf("stale managed -> system = (%q, %v, %v), want (%q, false, nil)", p, isManaged, err, sysBin)
	}
}
