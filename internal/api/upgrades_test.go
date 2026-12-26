package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/upgrade"
)

type stubUpgradeTool struct {
	id string
}

func (t stubUpgradeTool) ID() string         { return t.id }
func (t stubUpgradeTool) MinVersion() string { return "2.5.0" }
func (t stubUpgradeTool) DefaultOptions() upgrade.Options {
	return upgrade.Options{Scope: upgrade.ScopeDB, PreserveModTime: upgrade.BoolPtr(true)}
}
func (t stubUpgradeTool) Probe(_ context.Context, opts upgrade.Options, _ func(upgrade.RunProgress)) (upgrade.ProbeSummary, error) {
	return upgrade.ProbeSummary{
		Scanned:        10,
		Actionable:     4,
		Compliant:      6,
		EstimatedBytes: 120 << 20,
		Scope:          opts.EffectiveScope(),
	}, nil
}
func (t stubUpgradeTool) Run(_ context.Context, _ upgrade.Options, _ func(upgrade.RunProgress)) (upgrade.RunSummary, error) {
	return upgrade.RunSummary{Migrated: 4, Skipped: 6, BytesWritten: 121 << 20}, nil
}

func TestUpgradesRoutesContract(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testUpgradesRoutesContract)
}

func testUpgradesRoutesContract(t *testing.T) {

	mgr := upgrade.NewManager(nil, nil, stubUpgradeTool{id: upgrade.ToolIDFaststartM4A})
	defer mgr.Close()
	h := newServer(t, Deps{Upgrades: mgr}).Routes()

	rec := requestJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /system/upgrades status = %d: %s", rec.Code, rec.Body.String())
	}
	var list upgradeListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 1 || list.Tools[0].ID != upgrade.ToolIDFaststartM4A {
		t.Fatalf("unexpected tools: %+v", list.Tools)
	}

	rec = requestJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/"+upgrade.ToolIDFaststartM4A+"/scan", `{"scope":"db"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST scan status = %d: %s", rec.Code, rec.Body.String())
	}

	synctest.Wait()
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after scan status = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 1 {
		t.Fatalf("tools after scan = %+v", list.Tools)
	}
	if list.Tools[0].Probe == nil || list.Tools[0].Probe.Actionable != 4 {
		t.Fatalf("unexpected probe result: %+v", list.Tools[0].Probe)
	}

	rec = requestJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/"+upgrade.ToolIDFaststartM4A+"/dismiss", `{"dismissed":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST dismiss status = %d: %s", rec.Code, rec.Body.String())
	}
	var dismissed upgrade.ToolSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &dismissed); err != nil {
		t.Fatal(err)
	}
	if !dismissed.Dismissed {
		t.Fatalf("expected dismissed=true")
	}

	rec = requestJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/nonexistent/scan", `{}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown tool status = %d, want 404", rec.Code)
	}
}

func makeTailMP4ForUpgradeAPITest(payload []byte) []byte {
	box := func(typ string, body []byte) []byte {
		out := make([]byte, 8+len(body))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], body)
		return out
	}
	ftyp := box("ftyp", []byte("M4A \x00\x00\x00\x00M4A mp42"))
	mdat := box("mdat", payload)
	stco := make([]byte, 12)
	binary.BigEndian.PutUint32(stco[4:8], 1)
	binary.BigEndian.PutUint32(stco[8:12], uint32(len(ftyp)+8))
	moov := box("moov", box("trak", box("mdia", box("minf", box("stbl", box("stco", stco))))))
	var b bytes.Buffer
	b.Write(ftyp)
	b.Write(mdat)
	b.Write(moov)
	return b.Bytes()
}

func TestUpgradeMigrationBroadcastsDownloadsAndLibraryInvalidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	track := filepath.Join(dir, "01. Track.m4a")
	raw := makeTailMP4ForUpgradeAPITest(bytes.Repeat([]byte{0xab}, 512))
	if err := os.WriteFile(track, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.DownloadsDir = dir
	store, err := db.OpenWith(filepath.Join(t.TempDir(), "amdl.db"), db.Options{DownloadsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Now().UTC()
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb1", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain,
	}, db.FileOutcome{Path: track, Codec: "alac", FileSize: int64(len(raw)), Now: now}); err != nil {
		t.Fatal(err)
	}

	tool := &upgrade.FaststartTool{Store: store, DownloadsDir: func() string { return dir }}
	mgr := upgrade.NewManager(store, nil, tool)
	t.Cleanup(mgr.Close)

	s := newServer(t, Deps{Config: config.NewStore(cfg), Store: store, Upgrades: mgr})
	h := s.Routes()

	dlBefore := s.hub.StateRev(domain.StateDownloads)
	libBefore := s.hub.StateRev(domain.StateLibrary)

	rec := requestJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/"+upgrade.ToolIDFaststartM4A+"/run", `{"scope":"db"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST run = %d: %s", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := mgr.Get(upgrade.ToolIDFaststartM4A)
		if err == nil && snap.State == upgrade.StateDone {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if s.hub.StateRev(domain.StateDownloads) <= dlBefore {
		t.Fatalf("StateDownloads rev did not advance after migration (before=%d after=%d)", dlBefore, s.hub.StateRev(domain.StateDownloads))
	}
	if s.hub.StateRev(domain.StateLibrary) <= libBefore {
		t.Fatalf("StateLibrary rev did not advance after migration (before=%d after=%d)", libBefore, s.hub.StateRev(domain.StateLibrary))
	}
}
