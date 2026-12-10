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

func (s *stubFileStore) UpdateFileSize(_ context.Context, key domain.FileKey, size int64, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.updated == nil {
		s.updated = map[domain.FileKey]int64{}
	}
	s.updated[key] = size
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
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := m.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if snap.State != StateScanning && snap.State != StateRunning {
			return snap
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for tool %s", id)
	return ToolSnapshot{}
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
