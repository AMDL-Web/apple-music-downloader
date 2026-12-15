package jobs

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
)

func TestCheckSkipsReplacedMissingFiles(t *testing.T) {
	t.Parallel()
	root, ctx := t.TempDir(), t.Context()
	store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
	now := time.Unix(1700000000, 0).UTC()
	_, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "r", SongIDs: []string{"1", "2"}, Source: domain.SourceManual, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	complete := func(song, name, codec string, stamp time.Time) {
		t.Helper()
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "r", SongID: song, Slot: domain.SlotMain}
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{Path: filepath.Join(root, name), Codec: codec, FileSize: 123, Now: stamp}); err != nil {
			t.Fatal(err)
		}
	}
	complete("1", "A.m4a", "alac", now)
	complete("2", "same.m4a", "alac", now)
	files, err := store.DoneFiles(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	missing, _, _, _ := (&Manager{}).scanMissingFiles(files, nil, true)
	if len(missing) != 2 {
		t.Fatalf("missing before re-download = %+v", missing)
	}
	// Change only the path on one slot and only the timestamp on the other.
	complete("1", "B.flac", "flac", now)
	complete("2", "same.m4a", "alac", now.Add(time.Nanosecond))
	changed, err := store.MarkFilesMissing(ctx, missing, now.Add(time.Second))
	if err != nil || len(changed) != 0 {
		t.Fatalf("stale check changed records %v: %v", changed, err)
	}
	for i, want := range []string{"B.flac", "same.m4a"} {
		f, err := store.GetFile(ctx, files[i].Key)
		if err != nil || f.AudioState != domain.AudioDone || f.Path != want || f.FileSize != 123 || f.CheckedAt != nil {
			t.Fatalf("after stale check: %+v, %v", f, err)
		}
	}
}

func TestScanMissingFilesIncrementalDirFingerprint(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("local POSIX dir fingerprinting only runs on linux/darwin")
	}
	root := t.TempDir()
	// Skip if test temp dir is on a network/FUSE filesystem where fingerprinting
	// intentionally stays disabled.
	if _, local := statLocalDirIdentity(root, newLocalFSDevCache()); !local {
		t.Skip("temp dir is not on a local POSIX filesystem")
	}

	album1 := filepath.Join(root, "Artist A", "Album 1")
	album2 := filepath.Join(root, "Artist B", "Album 2")
	for _, dir := range []string{album1, album2} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var files []db.DoneFile
	addTrack := func(albumID, dir, name string) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("m4a"), 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, db.DoneFile{
			Key:  domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: albumID, SongID: name, Slot: domain.SlotMain},
			Path: p,
		})
	}
	addTrack("alb-1", album1, "01. One.m4a")
	addTrack("alb-1", album1, "02. Two.m4a")
	addTrack("alb-2", album2, "01. Alpha.m4a")
	addTrack("alb-2", album2, "02. Beta.m4a")

	m := &Manager{}
	// Default 2s settle guard must not cache brand-new directories.
	missing, _, freshCache, stats0 := m.scanMissingFiles(files, nil, false)
	if len(missing) != 0 || stats0.readDirs != 2 || stats0.skippedDirs != 0 {
		t.Fatalf("racy scan = missing:%d stats:%+v, want 0 missing and 2 readDirs", len(missing), stats0)
	}
	if len(freshCache) != 0 {
		t.Fatalf("brand-new dirs were cached despite settle guard: %d", len(freshCache))
	}

	// Disable settle-age delay to deterministically test cache population, hits,
	// invalidation, and Force bypass.
	m.check.dirSettleAge = -1

	missing, dirs1, cache1, stats1 := m.scanMissingFiles(files, nil, false)
	if len(missing) != 0 || stats1.readDirs != 2 || stats1.skippedDirs != 0 {
		t.Fatalf("cold scan = missing:%d stats:%+v, want 2 readDirs", len(missing), stats1)
	}
	m.check.updateDirCache(true, dirs1, cache1)

	// Second scan skips both unchanged directories via single stat.
	missing, dirs2, cache2, stats2 := m.scanMissingFiles(files, nil, false)
	if len(missing) != 0 || stats2.readDirs != 0 || stats2.skippedDirs != 2 {
		t.Fatalf("warm scan = missing:%d stats:%+v, want 0 readDirs and 2 skippedDirs", len(missing), stats2)
	}
	m.check.updateDirCache(true, dirs2, cache2)

	// Force=true bypasses the cache and re-reads every directory.
	missing, _, _, statsForce := m.scanMissingFiles(files, nil, true)
	if len(missing) != 0 || statsForce.readDirs != 2 || statsForce.skippedDirs != 0 {
		t.Fatalf("forced scan = missing:%d stats:%+v, want 2 readDirs", len(missing), statsForce)
	}

	// Adding a new expected file to DB for album1 invalidates only album1 via filesHash.
	extra := db.DoneFile{
		Key:  domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1", SongID: "03. Missing.m4a", Slot: domain.SlotMain},
		Path: filepath.Join(album1, "03. Missing.m4a"),
	}
	missing, _, _, statsAdded := m.scanMissingFiles(append(append([]db.DoneFile(nil), files...), extra), nil, false)
	if len(missing) != 1 || missing[0] != extra {
		t.Fatalf("added expected file missing = %+v, want [%+v]", missing, extra.Key)
	}
	if statsAdded.readDirs != 1 || statsAdded.skippedDirs != 1 {
		t.Fatalf("added expected file stats = %+v, want 1 readDir + 1 skippedDir", statsAdded)
	}

	// Deleting a file in album1 invalidates album1 even if mtime is restored
	// (because ctime advances on unlink + utimes). Sleep briefly past Linux's
	// coarse filesystem clock tick (typically 1-4ms) since we bypassed the 2s
	// settle guard above.
	time.Sleep(15 * time.Millisecond)
	origStat, err := os.Stat(album1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(files[0].Path); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(album1, origStat.ModTime(), origStat.ModTime())
	missing, _, _, statsDel := m.scanMissingFiles(files, nil, false)
	if len(missing) != 1 || missing[0] != files[0] {
		t.Fatalf("after delete missing = %+v, want [%+v]", missing, files[0].Key)
	}
	if statsDel.readDirs != 1 || statsDel.skippedDirs != 1 {
		t.Fatalf("after delete stats = %+v, want 1 readDir + 1 skippedDir", statsDel)
	}
}

func TestScanMissingFilesNeverCachesSymlinkDirectories(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("local POSIX dir fingerprinting only runs on linux/darwin")
	}
	root := t.TempDir()
	targetDir := filepath.Join(root, "targets")
	albumDir := filepath.Join(root, "album")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(targetDir, "real.m4a")
	if err := os.WriteFile(targetFile, []byte("m4a"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(albumDir, "01. Link.m4a")
	if err := os.Symlink(targetFile, linkPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	files := []db.DoneFile{{
		Key:  domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-sym", SongID: "s1", Slot: domain.SlotMain},
		Path: linkPath,
	}}
	m := &Manager{}
	m.check.dirSettleAge = -1

	missing, dirs1, cache1, _ := m.scanMissingFiles(files, nil, false)
	if len(missing) != 0 {
		t.Fatalf("initial symlink scan missing = %+v, want none", missing)
	}
	if len(cache1) != 0 {
		t.Fatalf("directory with symlink was cached: %+v", cache1)
	}
	m.check.updateDirCache(true, dirs1, cache1)

	// Deleting the external target does not touch albumDir's mtime/ctime, so the
	// directory must still be re-checked and detect the broken symlink.
	if err := os.Remove(targetFile); err != nil {
		t.Fatal(err)
	}
	missing, _, _, _ = m.scanMissingFiles(files, nil, false)
	if len(missing) != 1 || missing[0] != files[0] {
		t.Fatalf("after symlink target removal missing = %+v, want [%+v]", missing, files[0].Key)
	}
}

func BenchmarkScanMissingFiles500Albums(b *testing.B) {
	root := b.TempDir()
	const (
		numAlbums = 500
		numTracks = 12
	)
	files := make([]db.DoneFile, 0, numAlbums*numTracks)
	for a := range numAlbums {
		dir := filepath.Join(root, fmt.Sprintf("Artist-%03d", a/5), fmt.Sprintf("Album-%03d", a))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		for tr := range numTracks {
			name := fmt.Sprintf("%02d. Track %02d.m4a", tr+1, tr+1)
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
				b.Fatal(err)
			}
			files = append(files, db.DoneFile{
				Key: domain.FileKey{
					OwnerKind: domain.ResourceAlbum,
					OwnerID:   fmt.Sprintf("alb-%03d", a),
					SongID:    fmt.Sprintf("s-%03d-%02d", a, tr),
					Slot:      domain.SlotMain,
				},
				Path: p,
			})
		}
	}

	m := &Manager{}
	m.check.dirSettleAge = -1
	_, dirs, cache, _ := m.scanMissingFiles(files, nil, false)
	m.check.updateDirCache(true, dirs, cache)
	// Confirm the temp dir supports local POSIX caching.
	_, _, _, warmCheck := m.scanMissingFiles(files, nil, false)
	if warmCheck.skippedDirs != numAlbums {
		b.Skipf("expected %d skipped dirs on warm scan, got %+v", numAlbums, warmCheck)
	}

	b.Run("ColdReadDir_6000Files", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			missing, _, _, stats := m.scanMissingFiles(files, nil, true)
			if len(missing) != 0 || stats.readDirs != numAlbums {
				b.Fatalf("cold scan unexpected: missing=%d stats=%+v", len(missing), stats)
			}
		}
	})
	b.Run("WarmIncrementalStat_6000Files", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			missing, _, _, stats := m.scanMissingFiles(files, nil, false)
			if len(missing) != 0 || stats.skippedDirs != numAlbums {
				b.Fatalf("warm scan unexpected: missing=%d stats=%+v", len(missing), stats)
			}
		}
	})
	_ = time.Second
}
