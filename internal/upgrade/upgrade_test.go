package upgrade

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"amdl/internal/db"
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
