package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/alacrepair"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/media"
)

type fileFingerprint struct {
	sha256  [sha256.Size]byte
	size    int64
	modTime time.Time
}

func captureFileFingerprint(t *testing.T, path string) fileFingerprint {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return fileFingerprint{
		sha256:  sha256.Sum256(raw),
		size:    info.Size(),
		modTime: info.ModTime(),
	}
}

func assertFileUntouched(t *testing.T, path string, want fileFingerprint) {
	t.Helper()
	got := captureFileFingerprint(t, path)
	if got.sha256 != want.sha256 || got.size != want.size {
		t.Fatalf("original audio file %s was altered! size %d->%d sha256 equal=%t",
			path, want.size, got.size, got.sha256 == want.sha256)
	}
	if !got.modTime.Equal(want.modTime) {
		t.Fatalf("original audio file %s mtime changed: %v -> %v", path, want.modTime, got.modTime)
	}
}

func assertDirHasOnly(t *testing.T, dir string, wantNames []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir %s: %v", dir, err)
	}
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(got)
	want := append([]string(nil), wantNames...)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected files / staging leftovers in %s:\ngot:  %v\nwant: %v", dir, got, want)
	}
}

// makeReadOnlyDirEnforced sets dir to 0o555 and verifies that creating a temp
// file inside it actually fails on this OS/user. On Windows NTFS (where
// os.Geteuid() == -1 and chmod 0o555 does not block directory writes) or when
// running as root, the probe succeeds; permissions are restored and false is
// returned so callers can skip only the POSIX-permission subcase cleanly.
func makeReadOnlyDirEnforced(t *testing.T, dir string) bool {
	t.Helper()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatalf("chmod %s 0555: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	probe, err := os.CreateTemp(dir, ".ro-probe-*")
	if err == nil {
		name := probe.Name()
		_ = probe.Close()
		_ = os.Remove(name)
		_ = os.Chmod(dir, 0o755)
		return false
	}
	return true
}

func writePureGoALACFile(t *testing.T, path string) {
	t.Helper()
	const frameLen = 4096
	pkts := make([][]byte, 2)
	for i := range pkts {
		l := make([]int32, frameLen)
		r := make([]int32, frameLen)
		for s := range frameLen {
			idx := i*frameLen + s
			l[s] = int32(((idx * 17) % 8000) - 4000)
			r[s] = int32(((idx * 23) % 8000) - 4000)
		}
		pkts[i] = buildTestALACEscapePkt(16, 2, l, r, nil)
	}
	raw := buildTestALACMP4(44100, 16, 2, frameLen, pkts)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	fixed := time.Unix(1700001234, 0).UTC()
	_ = os.Chtimes(path, fixed, fixed)
}

type failingMigrationStore struct {
	MigrationFileStore
	err error
}

func (s failingMigrationStore) UpdateFileMigrated(context.Context, db.DoneFile, string, string, int64, time.Time) (bool, error) {
	return false, s.err
}

type failingFaststartStore struct {
	FileStore
	err error
}

func (s failingFaststartStore) UpdateFileSize(context.Context, db.DoneFile, int64, time.Time) error {
	return s.err
}

// TestChaosFaststartCancelAndWriteErrorsPreserveOriginals ensures faststart
// cancellation, disk-space exhaustion, read-only directory write errors, and
// DB update failures never corrupt or leave staging debris beside original M4As.
func TestChaosFaststartCancelAndWriteErrorsPreserveOriginals(t *testing.T) {
	t.Parallel()

	t.Run("CancelMidBatchPreservesRemainingOriginals", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		names := []string{"01.m4a", "02.m4a", "03.m4a"}
		fps := make([]fileFingerprint, len(names))
		for i, name := range names {
			p := filepath.Join(dir, name)
			payload := bytes.Repeat([]byte{byte(0x11 + i)}, 2048)
			if err := os.WriteFile(p, makeMinimalTailMP4(payload), 0o600); err != nil {
				t.Fatal(err)
			}
			ts := time.Unix(1700000100+int64(i*60), 0).UTC()
			_ = os.Chtimes(p, ts, ts)
			fps[i] = captureFileFingerprint(t, p)
		}

		file2Reached := make(chan struct{}, 1)
		cancelIssued := make(chan struct{})
		var calls atomic.Int32
		tool := &FaststartTool{
			DownloadsDir: func() string { return dir },
			Concurrency:  1,
			FreeSpaceFn: func(string) (uint64, error) {
				if calls.Add(1) == 2 {
					select {
					case file2Reached <- struct{}{}:
					default:
					}
					<-cancelIssued
				}
				return 1 << 40, nil
			},
		}
		mgr := NewManager(&memMetaStore{}, nil, tool)
		defer mgr.Close()

		opts := Options{Scope: ScopeDir, PreserveModTime: BoolPtr(true)}
		if _, err := mgr.StartRun(ToolIDFaststartM4A, opts); err != nil {
			t.Fatalf("StartRun: %v", err)
		}
		select {
		case <-file2Reached:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for file 2 in faststart run")
		}
		if _, err := mgr.Cancel(ToolIDFaststartM4A); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		close(cancelIssued)

		snap := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
		if snap.State != StateCancelled || snap.LastRun == nil || !snap.LastRun.Cancelled || snap.LastRun.Failed != 0 {
			t.Fatalf("unexpected cancelled snap: %+v", snap)
		}
		// File 1 migrated cleanly; Files 2 & 3 must remain byte-for-byte untouched.
		if pr, err := media.ProbeFaststart(filepath.Join(dir, "01.m4a")); err != nil || pr.Status != media.FaststartCompliant {
			t.Fatalf("01.m4a probe = (%+v, %v), want compliant", pr, err)
		}
		assertFileUntouched(t, filepath.Join(dir, "02.m4a"), fps[1])
		assertFileUntouched(t, filepath.Join(dir, "03.m4a"), fps[2])
		assertDirHasOnly(t, dir, names)
	})

	t.Run("DiskFullAndReadOnlyDirLeaveOriginalsIntact", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p1 := filepath.Join(dir, "01.m4a")
		if err := os.WriteFile(p1, makeMinimalTailMP4(bytes.Repeat([]byte{0x42}, 1024)), 0o600); err != nil {
			t.Fatal(err)
		}
		ts := time.Unix(1700000500, 0).UTC()
		_ = os.Chtimes(p1, ts, ts)
		fp1 := captureFileFingerprint(t, p1)

		// Disk full via FreeSpaceFn=0 -> original must remain untouched and zero staging debris.
		tool := &FaststartTool{
			DownloadsDir: func() string { return dir },
			Concurrency:  1,
			FreeSpaceFn:  func(string) (uint64, error) { return 0, nil },
		}
		sum, err := tool.Run(t.Context(), Options{Scope: ScopeDir}, nil)
		if err == nil || sum.Failed != 1 || sum.Migrated != 0 {
			t.Fatalf("disk full Run = (%+v, %v), want error & Failed=1", sum, err)
		}
		assertFileUntouched(t, p1, fp1)
		assertDirHasOnly(t, dir, []string{"01.m4a"})

		// Read-only directory write error (probe whether chmod 0o555 actually blocks writes on this OS/user).
		t.Run("ReadOnlyDir", func(t *testing.T) {
			roDir := filepath.Join(dir, "readonly")
			if err := os.MkdirAll(roDir, 0o755); err != nil {
				t.Fatal(err)
			}
			roFile := filepath.Join(roDir, "locked.m4a")
			if err := os.WriteFile(roFile, makeMinimalTailMP4(bytes.Repeat([]byte{0x99}, 1024)), 0o600); err != nil {
				t.Fatal(err)
			}
			_ = os.Chtimes(roFile, ts, ts)
			roFP := captureFileFingerprint(t, roFile)
			if !makeReadOnlyDirEnforced(t, roDir) {
				t.Skip("OS/user ignores 0o555 directory permissions")
			}

			roTool := &FaststartTool{DownloadsDir: func() string { return roDir }, Concurrency: 1}
			roSum, roErr := roTool.Run(t.Context(), Options{Scope: ScopeDir}, nil)
			if roErr != nil || roSum.Failed != 1 || roSum.Migrated != 0 {
				t.Fatalf("read-only dir Run = (%+v, %v), want Failed=1 Migrated=0", roSum, roErr)
			}
			assertFileUntouched(t, roFile, roFP)
			assertDirHasOnly(t, roDir, []string{"locked.m4a"})
		})
	})

	t.Run("DBUpdateErrorSurfacedCleanly", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := filepath.Join(dir, "db_err.m4a")
		if err := os.WriteFile(p, makeMinimalTailMP4(bytes.Repeat([]byte{0x77}, 1024)), 0o600); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "a1", SongID: "s1", Slot: domain.SlotMain}
		tool := &FaststartTool{
			Store: failingFaststartStore{
				FileStore: &stubFileStore{files: []db.DoneFile{{Key: key, Path: p}}},
				err:       errors.New("sqlite busy"),
			},
			Concurrency: 1,
		}
		sum, err := tool.Run(t.Context(), Options{Scope: ScopeDB}, nil)
		if err != nil || sum.Failed != 1 || sum.LastError == "" {
			t.Fatalf("DB error Run = (%+v, %v), want Failed=1 with LastError", sum, err)
		}
		assertDirHasOnly(t, dir, []string{"db_err.m4a"})
	})
}

// TestChaosALACToFLACCancelAndWriteErrorsPreserveOriginals verifies that
// ALAC->FLAC cancellation, DB commit errors, disk full, read-only directories,
// and existing sibling FLAC collisions NEVER delete or alter original user M4As.
func TestChaosALACToFLACCancelAndWriteErrorsPreserveOriginals(t *testing.T) {
	t.Parallel()

	t.Run("DBCommitErrorRollsBackFLACAndPreservesOriginalM4A", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
		ctx := t.Context()
		now := time.Now().UTC()

		m4aPath := filepath.Join(root, "01. Rollback.m4a")
		writePureGoALACFile(t, m4aPath)
		fp := captureFileFingerprint(t, m4aPath)

		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_rb", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb_rb", SongID: "s1", Slot: domain.SlotMain}
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{Path: m4aPath, Codec: "alac", FileSize: fp.size, Now: now}); err != nil {
			t.Fatal(err)
		}

		tool := &ALACToFLACTool{
			Store:       failingMigrationStore{MigrationFileStore: store, err: errors.New("injected sqlite IO error")},
			Concurrency: 1,
		}
		sum, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil || sum.Failed != 1 || sum.Migrated != 0 {
			t.Fatalf("DB rollback Run = (%+v, %v), want Failed=1 Migrated=0", sum, err)
		}
		// Original M4A MUST stay byte-for-byte intact and rolled-back .flac MUST NOT exist!
		assertFileUntouched(t, m4aPath, fp)
		assertDirHasOnly(t, root, []string{"01. Rollback.m4a"})
	})

	t.Run("CancelMidBatchAndDiskFullPreserveRemainingM4As", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		names := []string{"01.m4a", "02.m4a", "03.m4a"}
		fps := make([]fileFingerprint, len(names))
		for i, name := range names {
			p := filepath.Join(dir, name)
			writePureGoALACFile(t, p)
			fps[i] = captureFileFingerprint(t, p)
		}

		file2Entered := make(chan struct{}, 1)
		releaseCancel := make(chan struct{})
		var calls atomic.Int32
		tool := &ALACToFLACTool{
			DownloadsDir: func() string { return dir },
			Concurrency:  1,
			FreeSpaceFn: func(string) (uint64, error) {
				if calls.Add(1) == 2 {
					select {
					case file2Entered <- struct{}{}:
					default:
					}
					<-releaseCancel
				}
				return 1 << 40, nil
			},
		}
		mgr := NewManager(&memMetaStore{}, nil, tool)
		defer mgr.Close()

		opts := Options{Scope: ScopeDir, PreserveModTime: BoolPtr(true)}
		if _, err := mgr.StartRun(ToolIDALACToFLAC, opts); err != nil {
			t.Fatalf("StartRun: %v", err)
		}
		select {
		case <-file2Entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for file 2 in ALAC->FLAC run")
		}
		if _, err := mgr.Cancel(ToolIDALACToFLAC); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		close(releaseCancel)

		snap := waitUntilIdleOrDone(t, mgr, ToolIDALACToFLAC)
		if snap.State != StateCancelled || snap.LastRun == nil || !snap.LastRun.Cancelled || snap.LastRun.Failed != 0 {
			t.Fatalf("cancelled ALAC->FLAC snap = %+v", snap)
		}
		// 01 became 01.flac; 02.m4a and 03.m4a must be untouched with zero leftovers.
		assertFileUntouched(t, filepath.Join(dir, "02.m4a"), fps[1])
		assertFileUntouched(t, filepath.Join(dir, "03.m4a"), fps[2])
		assertDirHasOnly(t, dir, []string{"01.flac", "02.m4a", "03.m4a"})

		// Now inject disk full on remaining files -> both 02.m4a & 03.m4a stay intact.
		tool.FreeSpaceFn = func(string) (uint64, error) { return 0, nil }
		sum, err := tool.Run(t.Context(), opts, nil)
		if err == nil || sum.Failed != 1 || sum.Migrated != 0 {
			t.Fatalf("disk full ALAC->FLAC Run = (%+v, %v), want error & Failed=1", sum, err)
		}
		assertFileUntouched(t, filepath.Join(dir, "02.m4a"), fps[1])
		assertFileUntouched(t, filepath.Join(dir, "03.m4a"), fps[2])
		assertDirHasOnly(t, dir, []string{"01.flac", "02.m4a", "03.m4a"})
	})

	t.Run("ReadOnlyDirAndSiblingFLACPreserveOriginalM4A", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		m4aPath := filepath.Join(dir, "01. Keep.m4a")
		sibFLAC := filepath.Join(dir, "01. Keep.flac")
		writePureGoALACFile(t, m4aPath)
		if err := os.WriteFile(sibFLAC, []byte("pre-existing-user-flac"), 0o600); err != nil {
			t.Fatal(err)
		}
		fpM4A := captureFileFingerprint(t, m4aPath)
		fpFLAC := captureFileFingerprint(t, sibFLAC)

		tool := &ALACToFLACTool{DownloadsDir: func() string { return dir }, Concurrency: 1}
		sum, err := tool.Run(t.Context(), Options{Scope: ScopeDir}, nil)
		if err != nil || sum.Migrated != 0 || sum.Failed != 0 {
			t.Fatalf("sibling collision Run = (%+v, %v), want Migrated=0 Failed=0", sum, err)
		}
		assertFileUntouched(t, m4aPath, fpM4A)
		assertFileUntouched(t, sibFLAC, fpFLAC)
		assertDirHasOnly(t, dir, []string{"01. Keep.m4a", "01. Keep.flac"})

		t.Run("ReadOnlyDir", func(t *testing.T) {
			roDir := filepath.Join(dir, "ro")
			if err := os.MkdirAll(roDir, 0o755); err != nil {
				t.Fatal(err)
			}
			roM4A := filepath.Join(roDir, "locked.m4a")
			writePureGoALACFile(t, roM4A)
			roFP := captureFileFingerprint(t, roM4A)
			if !makeReadOnlyDirEnforced(t, roDir) {
				t.Skip("OS/user ignores 0o555 directory permissions")
			}

			roTool := &ALACToFLACTool{DownloadsDir: func() string { return roDir }, Concurrency: 1}
			roSum, roErr := roTool.Run(t.Context(), Options{Scope: ScopeDir}, nil)
			if roErr != nil || roSum.Failed != 1 || roSum.Migrated != 0 {
				t.Fatalf("read-only ALAC->FLAC Run = (%+v, %v), want Failed=1 Migrated=0", roSum, roErr)
			}
			assertFileUntouched(t, roM4A, roFP)
			assertDirHasOnly(t, roDir, []string{"locked.m4a"})
		})
	})
}

// TestChaosALACRepairCancelAndFaultsPreserveOriginals tests mid-flight
// cancellation, corrupt remote proofs, HTTP 500/malformed responses, read-only
// directory write failures, and cancel racing with DB sync on ALACRepairTool.
func TestChaosALACRepairCancelAndFaultsPreserveOriginals(t *testing.T) {
	t.Parallel()

	t.Run("CancelMidRemoteRequestPreservesOriginalAndCountsCancelledNotFailed", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		track1 := filepath.Join(dir, "01. Damaged.m4a")
		track2 := filepath.Join(dir, "02. Damaged.m4a")
		buildDamagedALACFileForUpgradeTest(t, track1, "JPTES2601001", true)
		buildDamagedALACFileForUpgradeTest(t, track2, "JPTES2601002", true)
		fp1 := captureFileFingerprint(t, track1)
		fp2 := captureFileFingerprint(t, track2)

		reqEntered := make(chan struct{}, 1)
		releaseServer := make(chan struct{})
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case reqEntered <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-releaseServer:
			}
		}))
		defer srv.Close()
		defer close(releaseServer)

		cfg := config.Default()
		cfg.Download.DownloadsDir = dir
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		tool := &ALACRepairTool{
			Config:      func() config.Config { return cfg },
			Concurrency: 1,
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{
					Endpoint:          srv.URL,
					HTTPClient:        srv.Client(),
					SkipURLValidation: true,
				})
			},
		}
		mgr := NewManager(&memMetaStore{}, nil, tool)
		defer mgr.Close()

		if _, err := mgr.StartRun(ToolIDALACRepair, Options{Scope: ScopeDir, Dir: dir}); err != nil {
			t.Fatalf("StartRun: %v", err)
		}
		select {
		case <-reqEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for repair HTTP request")
		}
		if _, err := mgr.Cancel(ToolIDALACRepair); err != nil {
			t.Fatalf("Cancel: %v", err)
		}

		snap := waitUntilIdleOrDone(t, mgr, ToolIDALACRepair)
		if snap.State != StateCancelled || snap.LastRun == nil || !snap.LastRun.Cancelled {
			t.Fatalf("cancelled ALACRepair snap = %+v, want StateCancelled & LastRun.Cancelled=true", snap)
		}
		if snap.LastRun.Failed != 0 || snap.LastRun.LastError != "" {
			t.Fatalf("mid-flight cancel polluted failure counters: Failed=%d LastError=%q",
				snap.LastRun.Failed, snap.LastRun.LastError)
		}
		assertFileUntouched(t, track1, fp1)
		assertFileUntouched(t, track2, fp2)
		assertDirHasOnly(t, dir, []string{"01. Damaged.m4a", "02. Damaged.m4a"})
	})

	t.Run("CorruptProofHTTP500AndMalformedJSONPreserveOriginals", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		pBadProof := filepath.Join(dir, "01. BadProof.m4a")
		pHTTP500 := filepath.Join(dir, "02. HTTP500.m4a")
		pBadJSON := filepath.Join(dir, "03. BadJSON.m4a")
		buildDamagedALACFileForUpgradeTest(t, pBadProof, "JPTES2602001", true)
		buildDamagedALACFileForUpgradeTest(t, pHTTP500, "JPTES2602002", true)
		buildDamagedALACFileForUpgradeTest(t, pBadJSON, "JPTES2602003", true)
		fp1 := captureFileFingerprint(t, pBadProof)
		fp2 := captureFileFingerprint(t, pHTTP500)
		fp3 := captureFileFingerprint(t, pBadJSON)

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Track struct {
					ISRC string `json:"isrc"`
				} `json:"track"`
				Frames []struct {
					Pkt0         int   `json:"pkt0"`
					TargetSample int64 `json:"target_sample"`
				} `json:"frames"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.Track.ISRC {
			case "JPTES2602001":
				var patches []map[string]any
				for _, f := range req.Frames {
					patches = append(patches, map[string]any{
						"pkt0":          f.Pkt0,
						"target_sample": f.TargetSample,
						"l":             1234,
						"r":             5678,
						"proof_sha256":  "0000000000000000000000000000000000000000000000000000000000000000",
					})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"protocol_version": "v2",
					"request_id":       "req-tampered",
					"status":           "matched",
					"patches":          patches,
				})
			case "JPTES2602002":
				http.Error(w, `{"error":"internal server failure"}`, http.StatusInternalServerError)
			case "JPTES2602003":
				_, _ = w.Write([]byte(`{"protocol_version":"v2","status":`))
			}
		}))
		defer srv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = dir
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		tool := &ALACRepairTool{
			Config:      func() config.Config { return cfg },
			Concurrency: 2,
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{
					Endpoint:          srv.URL,
					HTTPClient:        srv.Client(),
					SkipURLValidation: true,
				})
			},
		}
		sum, err := tool.Run(t.Context(), Options{Scope: ScopeDir, Dir: dir}, nil)
		if err != nil || sum.Failed != 3 || sum.Migrated != 0 {
			t.Fatalf("faulty server Run = (%+v, %v), want Failed=3 Migrated=0", sum, err)
		}
		assertFileUntouched(t, pBadProof, fp1)
		assertFileUntouched(t, pHTTP500, fp2)
		assertFileUntouched(t, pBadJSON, fp3)
		assertDirHasOnly(t, dir, []string{"01. BadProof.m4a", "02. HTTP500.m4a", "03. BadJSON.m4a"})
	})

	t.Run("InjectedClientFaultPreservesOriginalAndDBDamage", func(t *testing.T) {
		t.Parallel()
		// Deterministic OS-independent coverage (including Windows & root):
		// a repair failure under ScopeDB must leave both the original M4A and
		// its recorded DB ALACDamage untouched with zero staging debris.
		root := t.TempDir()
		trackPath := filepath.Join(root, "01. Fault.m4a")
		buildDamagedALACFileForUpgradeTest(t, trackPath, "JPTES2603002", true)
		fp := captureFileFingerprint(t, trackPath)

		store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
		ctx := t.Context()
		now := time.Now().UTC()
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_fault", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb_fault", SongID: "s1", Slot: domain.SlotMain}
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: fp.size,
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":"injected write/remote fault"}`, http.StatusInternalServerError)
		}))
		defer srv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		tool := &ALACRepairTool{
			Store:       store,
			Config:      func() config.Config { return cfg },
			Concurrency: 1,
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{
					Endpoint:          srv.URL,
					HTTPClient:        srv.Client(),
					SkipURLValidation: true,
				})
			},
		}
		sum, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil || sum.Failed != 1 || sum.Migrated != 0 {
			t.Fatalf("injected fault repair Run = (%+v, %v), want Failed=1 Migrated=0", sum, err)
		}
		assertFileUntouched(t, trackPath, fp)
		assertDirHasOnly(t, root, []string{"01. Fault.m4a"})
		got, err := store.GetFile(ctx, key)
		if err != nil || !got.ALACDamage.HasEscapeDamage() {
			t.Fatalf("DB ALACDamage cleared despite repair failure: %+v, %v", got, err)
		}
	})

	t.Run("ReadOnlyDirWriteErrorPreservesOriginalAndDBDamage", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		roDir := filepath.Join(root, "readonly")
		if err := os.MkdirAll(roDir, 0o755); err != nil {
			t.Fatal(err)
		}
		trackPath := filepath.Join(roDir, "01. Locked.m4a")
		l1, r1 := buildDamagedALACFileForUpgradeTest(t, trackPath, "JPTES2603001", true)
		fp := captureFileFingerprint(t, trackPath)
		if !makeReadOnlyDirEnforced(t, roDir) {
			t.Skip("OS/user ignores 0o555 directory permissions")
		}

		store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
		ctx := t.Context()
		now := time.Now().UTC()
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_ro", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb_ro", SongID: "s1", Slot: domain.SlotMain}
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: fp.size,
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}

		srv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2603001": {l1, r1}})
		defer srv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		tool := &ALACRepairTool{
			Store:       store,
			Config:      func() config.Config { return cfg },
			Concurrency: 1,
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{
					Endpoint:          srv.URL,
					HTTPClient:        srv.Client(),
					SkipURLValidation: true,
				})
			},
		}
		sum, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil || sum.Failed != 1 || sum.Migrated != 0 {
			t.Fatalf("read-only repair Run = (%+v, %v), want Failed=1 Migrated=0", sum, err)
		}
		assertFileUntouched(t, trackPath, fp)
		assertDirHasOnly(t, roDir, []string{"01. Locked.m4a"})

		// DB damage record must NOT have been cleared when disk write failed!
		got, err := store.GetFile(ctx, key)
		if err != nil || !got.ALACDamage.HasEscapeDamage() {
			t.Fatalf("DB ALACDamage cleared despite failed write: %+v, %v", got, err)
		}
	})

	t.Run("CancelRacingAfterDiskRepairStillSyncsDB", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		track1 := filepath.Join(root, "01. SyncRace.m4a")
		l1, r1 := buildDamagedALACFileForUpgradeTest(t, track1, "JPTES2604001", true)

		store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		now := time.Now().UTC()

		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_sync", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sync", SongID: "s1", Slot: domain.SlotMain}
		info, _ := os.Stat(track1)
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: track1, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}

		// Wrap the store so we cancel ctx inside UpdateFileALACDamage's caller
		// path by cancelling via an instrumented Store wrapper that verifies
		// syncDBRepaired receives a non-cancelled context!
		var sawCancelledCtx atomic.Bool
		ctxCheckingStore := &cancelCheckingRepairStore{
			ALACRepairFileStore: store,
			onUpdate: func(uCtx context.Context) {
				if uCtx.Err() != nil {
					sawCancelledCtx.Store(true)
				}
			},
		}

		// Cancel ctx as soon as the mock repair server writes the response so
		// ctx is cancelled before syncDBRepaired runs (or right after RepairFile).
		baseSrv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2604001": {l1, r1}})
		defer baseSrv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		tool := &ALACRepairTool{
			Store:       ctxCheckingStore,
			Config:      func() config.Config { return cfg },
			Concurrency: 1,
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{
					Endpoint:          baseSrv.URL,
					HTTPClient:        baseSrv.Client(),
					SkipURLValidation: true,
				})
			},
		}

		// Directly exercise syncDBRepaired with an already-cancelled ctx:
		// a file already repaired on disk MUST still update DB cleanly!
		cancel()
		doneFiles, err := store.DoneFiles(context.Background(), "", "")
		if err != nil || len(doneFiles) != 1 {
			t.Fatalf("DoneFiles = (%d, %v)", len(doneFiles), err)
		}
		tool.syncDBRepaired(ctx, alacRepairCandidate{path: track1, dbFile: &doneFiles[0]}, alacrepair.RepairOutcome{
			Status:         "matched",
			RepairedFrames: 1,
			EndpointHost:   "repair.example.com",
		}, true, info.Size())

		if sawCancelledCtx.Load() {
			t.Fatal("syncDBRepaired passed a cancelled ctx to DB store after file repair succeeded on disk")
		}
		got, err := store.GetFile(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		if got.ALACDamage == nil || !got.ALACDamage.RemoteRepaired {
			t.Fatalf("DB was not updated with RemoteRepaired=true when ctx was cancelled: %+v", got.ALACDamage)
		}
	})
}

type cancelCheckingRepairStore struct {
	ALACRepairFileStore
	onUpdate func(context.Context)
}

func (s *cancelCheckingRepairStore) UpdateFileALACDamage(ctx context.Context, file db.DoneFile, dmg *domain.ALACDamage, newSize int64, now time.Time) (bool, error) {
	if s.onUpdate != nil {
		s.onUpdate(ctx)
	}
	return s.ALACRepairFileStore.UpdateFileALACDamage(ctx, file, dmg, newSize, now)
}

func (s *cancelCheckingRepairStore) UpdateFileALACDamageByPath(ctx context.Context, absPath string, dmg *domain.ALACDamage, newSize int64, now time.Time) ([]domain.ResourceRef, error) {
	if s.onUpdate != nil {
		s.onUpdate(ctx)
	}
	return s.ALACRepairFileStore.UpdateFileALACDamageByPath(ctx, absPath, dmg, newSize, now)
}

// TestChaosUpgradeManagerConcurrentBusyAndCloseRaces hammers Manager with
// concurrent StartScan, StartRun, Cancel, Get, List, Dismiss, and Close calls
// across multiple registered tools under -race.
func TestChaosUpgradeManagerConcurrentBusyAndCloseRaces(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for i := range 3 {
		p := filepath.Join(dir, fmt.Sprintf("r%d.m4a", i))
		if err := os.WriteFile(p, makeMinimalTailMP4(bytes.Repeat([]byte{0x55}, 512)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	fsTool := &FaststartTool{DownloadsDir: func() string { return dir }, Concurrency: 2}
	flacTool := &ALACToFLACTool{DownloadsDir: func() string { return dir }, Concurrency: 2}
	mgr := NewManager(&memMetaStore{}, nil, fsTool, flacTool)
	mgr.SetOnChange(func() { _ = mgr.List() })
	mgr.SetOnTransition(func() { _, _ = mgr.Get(ToolIDFaststartM4A) })

	var wg sync.WaitGroup
	ids := []string{ToolIDFaststartM4A, ToolIDALACToFLAC}
	for g := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 15 {
				id := ids[(worker+i)%len(ids)]
				_, _ = mgr.StartScan(id, Options{Scope: ScopeDir})
				_, _ = mgr.Cancel(id)
				_, _ = mgr.Dismiss(context.Background(), id, i%2 == 0)
				_ = mgr.List()
				_, _ = mgr.Get(id)
			}
		}(g)
	}
	wg.Wait()
	mgr.Close()

	// After Close(), new StartScan / StartRun must return context.Canceled immediately.
	if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDir}); !errors.Is(err, context.Canceled) {
		t.Fatalf("StartScan after Close = %v, want context.Canceled", err)
	}
	if _, err := mgr.StartRun(ToolIDFaststartM4A, Options{Scope: ScopeDir}); !errors.Is(err, context.Canceled) {
		t.Fatalf("StartRun after Close = %v, want context.Canceled", err)
	}
}
