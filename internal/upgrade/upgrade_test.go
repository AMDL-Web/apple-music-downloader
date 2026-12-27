package upgrade

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/media"
)

type memMetaStore struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memMetaStore) GetConfigMeta(_ context.Context, key string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	return v, ok, nil
}

func (s *memMetaStore) SetConfigMeta(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[key] = value
	return nil
}

type stubFileStore struct {
	mu      sync.Mutex
	files   []db.DoneFile
	updated map[domain.FileKey]int64
}

func (s *stubFileStore) DoneFiles(context.Context, domain.ResourceKind, string) ([]db.DoneFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.DoneFile(nil), s.files...), nil
}

func (s *stubFileStore) UpdateFileSize(_ context.Context, file db.DoneFile, size int64, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.updated == nil {
		s.updated = map[domain.FileKey]int64{}
	}
	s.updated[file.Key] = size
	return nil
}

func makeBox(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func makeMinimalTailMP4(payload []byte) []byte {
	ftyp := makeBox("ftyp", []byte("M4A \x00\x00\x00\x00M4A mp42"))
	mdat := makeBox("mdat", payload)
	chunkOffset := uint32(len(ftyp) + 8)
	stcoPayload := make([]byte, 12)
	binary.BigEndian.PutUint32(stcoPayload[4:8], 1)
	binary.BigEndian.PutUint32(stcoPayload[8:12], chunkOffset)
	stbl := makeBox("stbl", makeBox("stco", stcoPayload))
	minf := makeBox("minf", stbl)
	mdia := makeBox("mdia", minf)
	trak := makeBox("trak", mdia)
	moov := makeBox("moov", trak)
	var out bytes.Buffer
	out.Write(ftyp)
	out.Write(mdat)
	out.Write(moov)
	return out.Bytes()
}

func waitUntilIdleOrDone(t *testing.T, m *Manager, id string) ToolSnapshot {
	t.Helper()
	// StartScan and StartRun register the worker before returning. Join it
	// so persistence has also completed before reloading the manager.
	m.wg.Wait()
	snap, err := m.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestFaststartOldScanExpiresWithoutResettingDismissal(t *testing.T) {
	t.Parallel()
	store := &memMetaStore{m: map[string]string{
		metaKey(ToolIDFaststartM4A): `{"dismissed":true,"probe":{"scanned":4,"compliant":4},"last_run":{"migrated":4}}`,
	}}
	mgr := NewManager(store, nil, &FaststartTool{})
	defer mgr.Close()
	snap, err := mgr.Get(ToolIDFaststartM4A)
	if err != nil || !snap.Dismissed || snap.Probe != nil || snap.LastRun == nil || snap.LastRun.Migrated != 4 {
		t.Fatalf("old state: %+v, %v", snap, err)
	}
}

func TestFaststartConfirmationAndPartialRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := makeMinimalTailMP4(bytes.Repeat([]byte{0xab}, 512))
	add := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), file, 0600); err != nil {
			t.Fatal(err)
		}
	}
	add("a.m4a")
	meta := &memMetaStore{}
	tool := &FaststartTool{DownloadsDir: func() string { return dir }, Concurrency: 1}
	opts := Options{Scope: ScopeDir}
	m := NewManager(meta, nil, tool)
	if _, err := m.StartScan(tool.ID(), opts); err != nil {
		t.Fatal(err)
	}
	waitUntilIdleOrDone(t, m, tool.ID())
	m.Close()
	run := func() ToolSnapshot {
		t.Helper()
		m := NewManager(meta, nil, tool)
		defer m.Close()
		if _, err := m.StartRun(tool.ID(), opts); err != nil {
			t.Fatal(err)
		}
		return waitUntilIdleOrDone(t, m, tool.ID())
	}
	add("b.m4a")
	changed := run()
	if changed.State != StateFailed || changed.LastRun.Migrated != 0 || changed.Probe.Actionable != 2 {
		t.Fatalf("changed plan must stop before writing: %+v", changed)
	}
	calls := 0
	tool.FreeSpaceFn = func(string) (uint64, error) {
		calls++
		if calls == 2 {
			return 0, nil
		}
		return 1 << 40, nil
	}
	partial := run()
	if partial.State != StateFailed || partial.LastRun.Migrated != 1 || partial.Probe.Actionable != 1 ||
		partial.Probe.Compliant != 1 || partial.Probe.EstimatedBytes != int64(len(file)) {
		t.Fatalf("wrong remaining work: %+v", partial.Probe)
	}
	if done := run(); done.State != StateDone || done.LastRun.Migrated != 1 || done.Probe.Actionable != 0 {
		t.Fatalf("retry must only migrate the remaining file: %+v", done)
	}
}

func TestManagerScanRunAndPersist(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	track1 := filepath.Join(dir, "01. Legacy.m4a")
	track2 := filepath.Join(dir, "02. ExtraDir.m4a")
	if err := os.WriteFile(track1, makeMinimalTailMP4(bytes.Repeat([]byte{0xab}, 2048)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(track2, makeMinimalTailMP4(bytes.Repeat([]byte{0xcd}, 1024)), 0o644); err != nil {
		t.Fatal(err)
	}

	key1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: "main"}
	fstore := &stubFileStore{files: []db.DoneFile{{Key: key1, Path: track1}}}
	meta := &memMetaStore{}
	tool := &FaststartTool{
		Store:        fstore,
		DownloadsDir: func() string { return dir },
	}
	mgr := NewManager(meta, nil, tool)
	defer mgr.Close()

	// 1. Default DB scope finds only track1.
	if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatalf("StartScan(db): %v", err)
	}
	snap := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if snap.Probe == nil || snap.Probe.Scanned != 1 || snap.Probe.Actionable != 1 {
		t.Fatalf("unexpected db probe: %+v", snap.Probe)
	}

	// 2. Dir scope finds both track1 and track2.
	if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDir}); err != nil {
		t.Fatalf("StartScan(dir): %v", err)
	}
	snap = waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if snap.Probe == nil || snap.Probe.Scanned != 2 || snap.Probe.Actionable != 2 {
		t.Fatalf("unexpected dir probe: %+v", snap.Probe)
	}

	// 3. Run migration on dir scope; both become compliant and track1 DB size updates.
	if _, err := mgr.StartRun(ToolIDFaststartM4A, Options{Scope: ScopeDir, PreserveModTime: BoolPtr(true)}); err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	snap = waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if snap.State != StateDone || snap.LastRun == nil || snap.LastRun.Migrated != 2 || snap.LastRun.Failed != 0 {
		t.Fatalf("unexpected run snap: %+v", snap)
	}
	if fstore.updated[key1] <= 0 {
		t.Fatalf("expected DB file_size update for %+v", key1)
	}
	for _, p := range []string{track1, track2} {
		pr, err := media.ProbeFaststart(p)
		if err != nil || pr.Status != media.FaststartCompliant {
			t.Fatalf("%s probe after run = (%+v, %v), want compliant", p, pr, err)
		}
	}

	// 4. Dismiss persists across manager reload.
	if _, err := mgr.Dismiss(context.Background(), ToolIDFaststartM4A, true); err != nil {
		t.Fatalf("Dismiss: %v", err)
	}
	mgr2 := NewManager(meta, nil, tool)
	defer mgr2.Close()
	reloaded, err := mgr2.Get(ToolIDFaststartM4A)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Dismissed || reloaded.LastRun == nil || reloaded.LastRun.Migrated != 2 {
		t.Fatalf("persisted reload mismatch: %+v", reloaded)
	}
}

type blockingMetaStore struct {
	mu           sync.Mutex
	m            map[string]string
	calls        int
	firstEntered chan struct{}
	releaseFirst chan struct{}
	failNext     error
}

func (s *blockingMetaStore) GetConfigMeta(_ context.Context, key string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	return v, ok, nil
}

func (s *blockingMetaStore) SetConfigMeta(ctx context.Context, key, value string) error {
	s.mu.Lock()
	s.calls++
	callNum := s.calls
	failErr := s.failNext
	s.mu.Unlock()

	if failErr != nil {
		return failErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if callNum == 1 && s.firstEntered != nil && s.releaseFirst != nil {
		close(s.firstEntered)
		<-s.releaseFirst
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[key] = value
	return nil
}

func TestManagerPersistsInOrderWithBlockingMetaStore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		meta := &blockingMetaStore{
			firstEntered: make(chan struct{}),
			releaseFirst: make(chan struct{}),
		}
		released := false
		release := func() {
			if !released {
				released = true
				close(meta.releaseFirst)
			}
		}
		tool := &FaststartTool{DownloadsDir: func() string { return dir }}
		mgr := NewManager(meta, nil, tool)
		defer func() {
			release()
			mgr.Close()
		}()

		if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDir}); err != nil {
			t.Fatalf("StartScan: %v", err)
		}
		select {
		case <-meta.firstEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for StartScan SetConfigMeta")
		}

		// Dismiss arrives while StartScan's SetConfigMeta is in flight.
		dismissDone := make(chan error, 1)
		dismissDrained := false
		defer func() {
			release()
			if !dismissDrained {
				<-dismissDone
			}
		}()
		go func() {
			_, err := mgr.Dismiss(t.Context(), ToolIDFaststartM4A, true)
			dismissDone <- err
		}()

		// Readers must remain unblocked while persistence is in flight.
		if _, err := mgr.Get(ToolIDFaststartM4A); err != nil {
			t.Fatalf("Manager.Get blocked or failed: %v", err)
		}

		// Dismiss must wait for StartScan's SetConfigMeta rather than racing ahead.
		synctest.Wait()
		select {
		case err := <-dismissDone:
			dismissDrained = true
			t.Fatalf("Dismiss bypassed in-flight StartScan persistence (err=%v)", err)
		default:
		}
		release()

		err := <-dismissDone
		dismissDrained = true
		if err != nil {
			t.Fatalf("Dismiss: %v", err)
		}
		waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)

		reloaded := NewManager(meta, nil, tool)
		defer reloaded.Close()
		snap, err := reloaded.Get(ToolIDFaststartM4A)
		if err != nil {
			t.Fatal(err)
		}
		if !snap.Dismissed {
			t.Fatalf("stale StartScan persist overwrote Dismissed=true in config_meta: %+v", snap)
		}
		if snap.Probe == nil {
			t.Fatalf("persisted Probe lost after concurrent Dismiss: %+v", snap)
		}
	})
}

func TestManagerDismissDoesNotDivergeMemoryOnPersistError(t *testing.T) {
	t.Parallel()
	meta := &blockingMetaStore{failNext: errors.New("sqlite write failed")}
	tool := &FaststartTool{DownloadsDir: func() string { return t.TempDir() }}
	mgr := NewManager(meta, nil, tool)
	defer mgr.Close()

	if _, err := mgr.Dismiss(t.Context(), ToolIDFaststartM4A, true); err == nil {
		t.Fatal("expected Dismiss error when MetaStore fails")
	}
	snap, err := mgr.Get(ToolIDFaststartM4A)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Dismissed || snap.DismissedAt != nil {
		t.Fatalf("failed Dismiss mutated in-memory state: %+v", snap)
	}
}

type cancelDuringFaststartStore struct {
	FileStore
	cancel          context.CancelFunc
	mu              sync.Mutex
	calls           int
	sawCancelledCtx bool
}

func (s *cancelDuringFaststartStore) UpdateFileSize(ctx context.Context, file db.DoneFile, size int64, now time.Time) error {
	s.mu.Lock()
	s.calls++
	n := s.calls
	if ctx.Err() != nil {
		s.sawCancelledCtx = true
	}
	s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.FileStore.UpdateFileSize(ctx, file, size, now)
	if n == 1 && s.cancel != nil {
		s.cancel()
	}
	return err
}

func TestFaststartRunDetachesDBSyncOnCancel(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	track := filepath.Join(dir, "01. Shared.m4a")
	if err := os.WriteFile(track, makeMinimalTailMP4(bytes.Repeat([]byte{0xab}, 1024)), 0o644); err != nil {
		t.Fatal(err)
	}
	key1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain}
	key2 := domain.FileKey{OwnerKind: domain.ResourcePlaylist, OwnerID: "pl1", SongID: "s1", Slot: domain.SlotMain}
	base := &stubFileStore{files: []db.DoneFile{{Key: key1, Path: track}, {Key: key2, Path: track}}}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := &cancelDuringFaststartStore{FileStore: base, cancel: cancel}
	tool := &FaststartTool{Store: store, Concurrency: 1}

	sum, _ := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
	if store.sawCancelledCtx {
		t.Fatal("FaststartTool.Run passed cancellable ctx to UpdateFileSize after file was migrated on disk")
	}
	if sum.Migrated != 1 {
		t.Fatalf("sum.Migrated = %d, want 1 (%+v)", sum.Migrated, sum)
	}
	if base.updated[key1] <= 0 || base.updated[key2] <= 0 {
		t.Fatalf("expected both DB rows updated after disk commit, got %+v", base.updated)
	}
	if sum.remaining == nil || sum.remaining.Actionable != 0 {
		t.Fatalf("remaining probe still counts migrated file as actionable: %+v", sum.remaining)
	}
}

func TestManagerProbeInvalidatesOnDBFileMutations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	store := dbtest.OpenWith(t, db.Options{DownloadsDir: dir})
	now := time.Unix(1700000000, 0).UTC()

	tool := &FaststartTool{Store: store, DownloadsDir: func() string { return dir }}
	mgr := NewManager(store, nil, tool)
	defer mgr.Close()

	// 1. Initial scan on an empty library caches scanned=0.
	if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	snap := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if snap.Probe == nil || snap.Probe.Scanned != 0 {
		t.Fatalf("initial empty probe = %+v, want scanned=0", snap.Probe)
	}

	// 2. Adding a downloaded track must automatically invalidate the cached probe
	// both in the live manager and across manager reload.
	track1 := filepath.Join(dir, "01. Legacy.m4a")
	if err := os.WriteFile(track1, makeMinimalTailMP4(bytes.Repeat([]byte{0xab}, 512)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb1", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	key1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain}
	if err := store.MarkFileDone(ctx, key1, db.FileOutcome{Path: track1, Codec: "alac", FileSize: 512, Now: now}); err != nil {
		t.Fatal(err)
	}
	if afterDownload, err := mgr.Get(ToolIDFaststartM4A); err != nil || afterDownload.Probe != nil {
		t.Fatalf("cached probe survived new download: %+v (err=%v)", afterDownload.Probe, err)
	}
	mgrReloaded := NewManager(store, nil, tool)
	if reloaded, err := mgrReloaded.Get(ToolIDFaststartM4A); err != nil || reloaded.Probe != nil {
		mgrReloaded.Close()
		t.Fatalf("persisted stale probe survived reload after download: %+v (err=%v)", reloaded.Probe, err)
	}
	mgrReloaded.Close()

	// 3. Explicit rescan refreshes the probe with the new actionable track.
	if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	snap = waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if snap.Probe == nil || snap.Probe.Scanned != 1 || snap.Probe.Actionable != 1 {
		t.Fatalf("rescanned probe = %+v, want scanned=1 actionable=1", snap.Probe)
	}

	// 4. Resetting the slot invalidates the cached probe.
	if _, err := store.ResetFiles(ctx, db.FileReset{Kind: domain.ResourceAlbum, ID: "alb1", SongIDs: []string{"s1"}, Now: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if afterReset, err := mgr.Get(ToolIDFaststartM4A); err != nil || afterReset.Probe != nil {
		t.Fatalf("cached probe survived file reset: %+v (err=%v)", afterReset.Probe, err)
	}

	// Re-mark done, rescan, then DeleteRecord must also invalidate the probe.
	if err := store.MarkFileDone(ctx, key1, db.FileOutcome{Path: track1, Codec: "alac", FileSize: 512, Now: now.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	snap = waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if snap.Probe == nil || snap.Probe.Actionable != 1 {
		t.Fatalf("probe before delete = %+v, want actionable=1", snap.Probe)
	}
	if _, err := store.DeleteRecord(ctx, domain.ResourceAlbum, "alb1", now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if afterDelete, err := mgr.Get(ToolIDFaststartM4A); err != nil || afterDelete.Probe != nil {
		t.Fatalf("cached probe survived DeleteRecord: %+v (err=%v)", afterDelete.Probe, err)
	}
}

// B1 regression: expiring the cached display probe must never drop
// confirmedPlan and let StartRun migrate unreviewed newly-added M4A files.
func TestFaststartCacheExpiryRetainsConfirmedPlanAndBlocksUnconfirmedRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	store := dbtest.OpenWith(t, db.Options{DownloadsDir: dir})
	now := time.Unix(1700001000, 0).UTC()

	track1 := filepath.Join(dir, "01. Legacy.m4a")
	if err := os.WriteFile(track1, makeMinimalTailMP4(bytes.Repeat([]byte{0xab}, 512)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb1", SongIDs: []string{"s1", "s2"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	key1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain}
	if err := store.MarkFileDone(ctx, key1, db.FileOutcome{Path: track1, Codec: "alac", FileSize: 512, Now: now}); err != nil {
		t.Fatal(err)
	}

	tool := &FaststartTool{Store: store, DownloadsDir: func() string { return dir }}
	mgr := NewManager(store, nil, tool)
	defer mgr.Close()

	// 1. Scan confirms 1 actionable file.
	if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	snap := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if snap.Probe == nil || snap.Probe.Actionable != 1 {
		t.Fatalf("initial probe = %+v, want actionable=1", snap.Probe)
	}

	// 2. Add a 2nd legacy M4A file; List() must hide the stale probe, yet
	// StartRun must refuse to migrate both unreviewed files.
	track2 := filepath.Join(dir, "02. Legacy.m4a")
	if err := os.WriteFile(track2, makeMinimalTailMP4(bytes.Repeat([]byte{0xcd}, 768)), 0o600); err != nil {
		t.Fatal(err)
	}
	key2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s2", Slot: domain.SlotMain}
	if err := store.MarkFileDone(ctx, key2, db.FileOutcome{Path: track2, Codec: "alac", FileSize: 768, Now: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	listed := mgr.List()
	if len(listed) != 1 || listed[0].Probe != nil {
		t.Fatalf("List() after new download should expire display probe, got %+v", listed)
	}

	// Check persistence reload also hides Probe while preserving confirmedPlan.
	reloadedMgr := NewManager(store, nil, tool)
	defer reloadedMgr.Close()
	if rsnap, err := reloadedMgr.Get(ToolIDFaststartM4A); err != nil || rsnap.Probe != nil {
		t.Fatalf("reloaded Get() = (%+v, %v), want Probe=nil", rsnap, err)
	}
	if _, err := reloadedMgr.StartRun(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatalf("reloaded StartRun: %v", err)
	}
	refused := waitUntilIdleOrDone(t, reloadedMgr, ToolIDFaststartM4A)
	if refused.State != StateFailed || !strings.Contains(refused.LastError, "M4A files changed") {
		t.Fatalf("reloaded StartRun bypassed plan check: %+v", refused)
	}
	if refused.LastRun == nil || refused.LastRun.Migrated != 0 {
		t.Fatalf("reloaded StartRun migrated files without confirmation: %+v", refused.LastRun)
	}
	if refused.Probe == nil || refused.Probe.Actionable != 2 {
		t.Fatalf("refused run should refresh probe to actionable=2, got %+v", refused.Probe)
	}
	for _, p := range []string{track1, track2} {
		pr, err := media.ProbeFaststart(p)
		if err != nil || pr.Status == media.FaststartCompliant {
			t.Fatalf("%s was unexpectedly migrated before review: (%+v, %v)", p, pr, err)
		}
	}

	// Same check on the live manager before rescanning.
	if _, err := mgr.StartRun(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatalf("live StartRun: %v", err)
	}
	liveRefused := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if liveRefused.State != StateFailed || !strings.Contains(liveRefused.LastError, "M4A files changed") || liveRefused.LastRun.Migrated != 0 {
		t.Fatalf("live StartRun bypassed plan check: %+v", liveRefused)
	}
	if liveRefused.Probe == nil || liveRefused.Probe.Actionable != 2 {
		t.Fatalf("live refused probe = %+v, want actionable=2", liveRefused.Probe)
	}

	// 3. After reviewing the refreshed probe (actionable=2), retry migrates both.
	if _, err := mgr.StartRun(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatalf("confirmed StartRun: %v", err)
	}
	done := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if done.State != StateDone || done.LastRun == nil || done.LastRun.Migrated != 2 || done.Probe.Actionable != 0 {
		t.Fatalf("confirmed run = %+v, want StateDone migrated=2 actionable=0", done)
	}
}

type versionedBlockingMetaStore struct {
	*blockingMetaStore
	extRev atomic.Uint64
	upgRev atomic.Uint64
}

func (s *versionedBlockingMetaStore) FilesVersion() (uint64, uint64) {
	return s.extRev.Load(), s.upgRev.Load()
}

// B2 regression: List/Get must remain completely non-blocking even when
// StartScan's SetConfigMeta holds persistSem and the files revision advances.
func TestManagerReadsNeverBlockOnPersistWithFingerprintChange(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		base := &blockingMetaStore{
			firstEntered: make(chan struct{}),
			releaseFirst: make(chan struct{}),
		}
		released := false
		release := func() {
			if !released {
				released = true
				close(base.releaseFirst)
			}
		}
		meta := &versionedBlockingMetaStore{blockingMetaStore: base}
		tool := &FaststartTool{DownloadsDir: func() string { return dir }}
		mgr := NewManager(meta, nil, tool)
		defer func() {
			release()
			mgr.Close()
		}()

		if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDir}); err != nil {
			t.Fatalf("StartScan: %v", err)
		}
		select {
		case <-base.firstEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for StartScan SetConfigMeta")
		}

		// Advance external file version while SetConfigMeta holds persistSem.
		meta.extRev.Add(1)

		readDone := make(chan []ToolSnapshot, 1)
		go func() {
			readDone <- mgr.List()
		}()
		select {
		case snaps := <-readDone:
			if len(snaps) != 1 || snaps[0].Probe != nil {
				t.Fatalf("List() with advanced version = %+v, want Probe=nil", snaps)
			}
		case <-time.After(200 * time.Millisecond):
			t.Fatal("Manager.List blocked on persistSem after fingerprint change")
		}

		// Verify #757 F5: Dismiss still waits for StartScan's SetConfigMeta in order.
		dismissDone := make(chan error, 1)
		dismissDrained := false
		defer func() {
			release()
			if !dismissDrained {
				<-dismissDone
			}
		}()
		go func() {
			_, err := mgr.Dismiss(t.Context(), ToolIDFaststartM4A, true)
			dismissDone <- err
		}()
		synctest.Wait()
		select {
		case err := <-dismissDone:
			dismissDrained = true
			t.Fatalf("Dismiss finished before StartScan SetConfigMeta released (err=%v)", err)
		default:
		}
		release()
		err := <-dismissDone
		dismissDrained = true
		if err != nil {
			t.Fatalf("Dismiss after release: %v", err)
		}
		waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)

		reloaded := NewManager(meta, nil, tool)
		defer reloaded.Close()
		snap, err := reloaded.Get(ToolIDFaststartM4A)
		if err != nil || !snap.Dismissed {
			t.Fatalf("reloaded snap after ordered Dismiss = (%+v, %v), want Dismissed=true", snap, err)
		}
	})
}

type hookableTool struct {
	id         string
	probeFn    func(ctx context.Context, opts Options) (ProbeSummary, error)
	runFn      func(ctx context.Context, opts Options) (RunSummary, error)
	lastPlanIn string
}

func (h *hookableTool) ID() string              { return h.id }
func (h *hookableTool) MinVersion() string      { return "2.7.0" }
func (h *hookableTool) DefaultOptions() Options { return Options{Scope: ScopeDB} }
func (h *hookableTool) Probe(ctx context.Context, opts Options, _ func(RunProgress)) (ProbeSummary, error) {
	return h.probeFn(ctx, opts)
}
func (h *hookableTool) Run(ctx context.Context, opts Options, _ func(RunProgress)) (RunSummary, error) {
	h.lastPlanIn = opts.confirmedPlan
	return h.runFn(ctx, opts)
}

// R1 regression: when an external download lands while a migration run is in
// flight, summary.remaining (computed before the download) must be discarded
// rather than bound to the post-run fingerprint, and confirmedPlan must force
// a fresh scan before the next run.
func TestManagerDiscardsRemainingCacheOnConcurrentExternalWrite(t *testing.T) {
	t.Parallel()
	meta := &versionedBlockingMetaStore{blockingMetaStore: &blockingMetaStore{}}
	inRun := make(chan struct{})
	releaseRun := make(chan struct{})

	tool := &hookableTool{
		id: ToolIDFaststartM4A,
		probeFn: func(_ context.Context, _ Options) (ProbeSummary, error) {
			return ProbeSummary{Scanned: 2, Actionable: 2, PaddingChecked: true, plan: "plan-v1"}, nil
		},
		runFn: func(_ context.Context, opts Options) (RunSummary, error) {
			if opts.confirmedPlan == staleConfirmedPlan {
				return RunSummary{remaining: &ProbeSummary{Scanned: 3, Actionable: 2, PaddingChecked: true, plan: "plan-v2"}},
					errors.New("M4A files changed since the scan; review the updated count before retrying")
			}
			close(inRun)
			<-releaseRun
			// Simulate our own upgrade DB write (upgRev) while an external
			// download concurrently bumped extRev.
			meta.upgRev.Add(1)
			return RunSummary{
				Migrated:  1,
				remaining: &ProbeSummary{Scanned: 2, Actionable: 1, Compliant: 1, PaddingChecked: true, plan: "plan-remaining-stale"},
			}, nil
		},
	}

	mgr := NewManager(meta, nil, tool)
	defer mgr.Close()

	if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	if snap := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A); snap.Probe == nil || snap.Probe.Actionable != 2 {
		t.Fatalf("initial probe = %+v", snap.Probe)
	}

	if _, err := mgr.StartRun(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	<-inRun
	// External download completes mid-migration!
	meta.extRev.Add(1)
	close(releaseRun)

	after := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if after.Probe != nil {
		t.Fatalf("stale remaining cache survived concurrent external write: %+v", after.Probe)
	}
	// Subsequent StartRun without rescan must receive staleConfirmedPlan and refuse.
	if _, err := mgr.StartRun(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	refused := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if refused.State != StateFailed || tool.lastPlanIn != staleConfirmedPlan {
		t.Fatalf("expected staleConfirmedPlan refusal, got state=%q lastPlanIn=%q", refused.State, tool.lastPlanIn)
	}
}

type steppingVersionMetaStore struct {
	*blockingMetaStore
	mu          sync.Mutex
	stepOnRead  bool
	ext         uint64
	upg         uint64
	postRunRead int
}

func (s *steppingVersionMetaStore) FilesVersion() (uint64, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ext, upg := s.ext, s.upg
	if s.stepOnRead {
		s.postRunRead++
		// Advance ext right after returning the first post-run sample: if
		// StartRun sampled twice (once for endExt, once for afterFP), the
		// second sample would wrongly bind remaining to ext+1.
		s.ext++
	}
	return ext, upg
}

// Item 2 (R1 residual): StartRun must sample (ext, upg) ONCE after Run ends so
// an external write arriving immediately afterward cannot be silently bound to
// the stale remaining cache.
func TestStartRunSamplesPostRunVersionOnceAtomically(t *testing.T) {
	t.Parallel()
	meta := &steppingVersionMetaStore{blockingMetaStore: &blockingMetaStore{}}
	tool := &hookableTool{
		id: ToolIDFaststartM4A,
		probeFn: func(_ context.Context, _ Options) (ProbeSummary, error) {
			return ProbeSummary{Scanned: 1, Actionable: 1, PaddingChecked: true, plan: "plan-1"}, nil
		},
		runFn: func(_ context.Context, _ Options) (RunSummary, error) {
			meta.mu.Lock()
			meta.upg++
			meta.stepOnRead = true
			meta.mu.Unlock()
			return RunSummary{
				Migrated:  1,
				remaining: &ProbeSummary{Scanned: 1, Actionable: 0, Compliant: 1, PaddingChecked: true, plan: "plan-done"},
			}, nil
		},
	}
	mgr := NewManager(meta, nil, tool)
	defer mgr.Close()

	if _, err := mgr.StartRun(ToolIDFaststartM4A, Options{Scope: ScopeDB}); err != nil {
		t.Fatal(err)
	}
	done := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	// Because ext stepped right after StartRun's single post-run sample, the
	// next read (done) sees the newer ext and expires the cached remaining probe
	// rather than binding remaining to the post-step ext.
	if done.Probe != nil {
		t.Fatalf("remaining probe wrongly bound to post-step external version: %+v", done.Probe)
	}
}

// Item 3: Switching downloads_dir from an empty directory to a directory
// containing legacy M4A files must immediately expire the cached Scanned: 0
// probe on List()/Get().
func TestManagerProbeExpiresWhenDownloadsDirChanges(t *testing.T) {
	t.Parallel()
	emptyDir := t.TempDir()
	populatedDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(populatedDir, "01. Legacy.m4a"), makeMinimalTailMP4(bytes.Repeat([]byte{0xab}, 512)), 0o600); err != nil {
		t.Fatal(err)
	}

	var curDir atomic.Value
	curDir.Store(emptyDir)
	store := dbtest.OpenWith(t, db.Options{DownloadsDir: emptyDir})
	store.FollowDownloadsDir(func() string { return curDir.Load().(string) })

	tool := &FaststartTool{
		Store:        store,
		DownloadsDir: func() string { return curDir.Load().(string) },
	}
	mgr := NewManager(store, nil, tool)
	defer mgr.Close()

	if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDir}); err != nil {
		t.Fatal(err)
	}
	snap := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if snap.Probe == nil || snap.Probe.Scanned != 0 {
		t.Fatalf("initial empty-dir probe = %+v, want scanned=0", snap.Probe)
	}

	// Switch downloads_dir to populatedDir (without mutating DB files).
	curDir.Store(populatedDir)
	listed := mgr.List()
	if len(listed) != 1 || listed[0].Probe != nil {
		t.Fatalf("List() after downloads_dir switch kept stale probe: %+v", listed)
	}

	// Rescanning picks up the legacy M4A in populatedDir.
	if _, err := mgr.StartScan(ToolIDFaststartM4A, Options{Scope: ScopeDir}); err != nil {
		t.Fatal(err)
	}
	after := waitUntilIdleOrDone(t, mgr, ToolIDFaststartM4A)
	if after.Probe == nil || after.Probe.Scanned != 1 || after.Probe.Actionable != 1 {
		t.Fatalf("rescanned populated-dir probe = %+v, want scanned=1 actionable=1", after.Probe)
	}
}
