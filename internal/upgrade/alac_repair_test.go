package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/alacrepair"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/media"
	"amdl/internal/testwait"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func buildDamagedALACFileForUpgradeTest(t *testing.T, path, isrc string, damagePkt1 bool) (truthL, truthR []int32) {
	t.Helper()
	const frameLen = 4096
	pkts := make([][]byte, 3)
	for i := 0; i < 3; i++ {
		l := make([]int32, frameLen)
		r := make([]int32, frameLen)
		for s := 0; s < frameLen; s++ {
			idx := i*frameLen + s
			l[s] = int32(((idx * 19) % 10000) - 5000)
			r[s] = int32(((idx * 29) % 10000) - 5000)
		}
		truthL = append(truthL, l...)
		truthR = append(truthR, r...)
		var tail []byte
		if damagePkt1 && i == 1 {
			tail = []byte{0x10, 0x40, 0x01, 0x00}
		}
		pkts[i] = buildTestALACEscapePkt(16, 2, l, r, tail)
	}
	raw := buildTestALACMP4(44100, 16, 2, frameLen, pkts)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write m4a: %v", err)
	}
	custom := map[string]string{}
	if isrc != "" {
		custom["ISRC"] = isrc
	}
	if damagePkt1 {
		custom["AlacBroken"] = "result=damaged; noEnd=1; frames=3; escapes=3; format=16/44100; bad=#1@0.093:noEnd; endTagRepair=on; by=amdl"
	}
	if len(custom) > 0 {
		if err := ammp4.WriteTags(context.Background(), path, ammp4.TrackTags{
			Title:  filepath.Base(path),
			Custom: custom,
		}, ammp4.TagWriteOptions{}); err != nil {
			t.Fatalf("WriteTags: %v", err)
		}
	}
	return truthL, truthR
}

func startMockV2RepairServer(t *testing.T, truthByISRC map[string][2][]int32) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ProtocolVersion string `json:"protocol_version"`
			ChallengeNonce  string `json:"challenge_nonce"`
			Track           struct {
				ISRC string `json:"isrc"`
			} `json:"track"`
			Frames []struct {
				Pkt0         int   `json:"pkt0"`
				TargetSample int64 `json:"target_sample"`
				CtxLeft      int   `json:"ctx_left"`
				CtxRight     int   `json:"ctx_right"`
			} `json:"frames"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		truth, ok := truthByISRC[req.Track.ISRC]
		if !ok {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"protocol_version": "v2",
				"request_id":       "req-miss",
				"status":           "not_found",
			})
			return
		}
		nonce, _ := hex.DecodeString(req.ChallengeNonce)
		var patches []map[string]any
		for _, f := range req.Frames {
			var hdr [12]byte
			binary.LittleEndian.PutUint32(hdr[0:4], uint32(f.Pkt0))
			binary.LittleEndian.PutUint32(hdr[4:8], uint32(f.CtxLeft))
			binary.LittleEndian.PutUint32(hdr[8:12], uint32(f.CtxRight))
			h := sha256.New()
			h.Write(nonce)
			h.Write(hdr[:])
			var le4 [4]byte
			for rel := -f.CtxLeft; rel <= f.CtxRight; rel++ {
				if rel == 0 {
					continue
				}
				s := int(f.TargetSample) + rel
				binary.LittleEndian.PutUint32(le4[:], uint32(truth[0][s]))
				h.Write(le4[:])
				binary.LittleEndian.PutUint32(le4[:], uint32(truth[1][s]))
				h.Write(le4[:])
			}
			patches = append(patches, map[string]any{
				"pkt0":          f.Pkt0,
				"target_sample": f.TargetSample,
				"l":             truth[0][f.TargetSample],
				"r":             truth[1][f.TargetSample],
				"proof_sha256":  hex.EncodeToString(h.Sum(nil)),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"protocol_version": "v2",
			"request_id":       "req-ok",
			"status":           "matched",
			"patches":          patches,
		})
	}))
}

func TestALACRepairToolDBAndCustomDirModes(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
	ctx := context.Background()
	now := time.Now().UTC()

	// 1. Seed a DB-tracked damaged ALAC file.
	dbTrackPath := filepath.Join(root, "Artist", "Album", "01. Damaged.m4a")
	l1, r1 := buildDamagedALACFileForUpgradeTest(t, dbTrackPath, "JPPO02501922", true)

	// 2. Seed an external folder (outside DownloadsDir) with one damaged+ISRC track,
	//    one damaged track missing ISRC, and one clean track.
	extDir := t.TempDir()
	extRepPath := filepath.Join(extDir, "01. ExternalDamaged.m4a")
	l2, r2 := buildDamagedALACFileForUpgradeTest(t, extRepPath, "JPTES2600002", true)
	extNoISRCPath := filepath.Join(extDir, "02. MissingISRC.m4a")
	buildDamagedALACFileForUpgradeTest(t, extNoISRCPath, "", true)
	extCleanPath := filepath.Join(extDir, "03. Clean.m4a")
	buildDamagedALACFileForUpgradeTest(t, extCleanPath, "JPTES2600003", false)

	// Record the DB-tracked album + damaged file slot.
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatalf("AddAlbum: %v", err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album:      domain.Album{ID: "alb-1", Name: "Album", ArtistName: "Artist"},
		Tracks:     []domain.Track{{SongID: "song-1", Name: "Damaged", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
		Storefront: "jp",
		Now:        now,
	}); err != nil {
		t.Fatalf("ApplyAlbumRead: %v", err)
	}
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1", SongID: "song-1", Slot: "main"}
	info, _ := os.Stat(dbTrackPath)
	if err := store.MarkFileDone(ctx, key, db.FileOutcome{
		Path: dbTrackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
		ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
		Now:        now,
	}); err != nil {
		t.Fatalf("MarkFileDone: %v", err)
	}

	srv := startMockV2RepairServer(t, map[string][2][]int32{
		"JPPO02501922": {l1, r1},
		"JPTES2600002": {l2, r2},
	})
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = root
	cfg.Download.ALACRepairRemoteEnabled = true
	cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

	var notified []domain.ResourceRef
	tool := &ALACRepairTool{
		Store:  store,
		Config: func() config.Config { return cfg },
		ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
			return alacrepair.NewClient(alacrepair.Config{
				Endpoint:          srv.URL,
				HTTPClient:        srv.Client(),
				SkipURLValidation: true,
			})
		},
		OnRepaired: func(ref domain.ResourceRef) { notified = append(notified, ref) },
	}

	// Mode 1: ScopeDB probe & run.
	probeDB, err := tool.Probe(ctx, Options{Scope: ScopeDB}, nil)
	if err != nil {
		t.Fatalf("Probe(db): %v", err)
	}
	if probeDB.Scanned != 1 || probeDB.Actionable != 1 || probeDB.DamagedSources != 1 {
		t.Fatalf("Probe(db) = %+v, want Scanned=1 Actionable=1 DamagedSources=1", probeDB)
	}
	runDB, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
	if err != nil {
		t.Fatalf("Run(db): %v", err)
	}
	if runDB.Migrated != 1 || runDB.Failed != 0 {
		t.Fatalf("Run(db) = %+v, want Migrated=1 Failed=0", runDB)
	}
	fAfter, err := store.GetFile(ctx, key)
	if err != nil {
		t.Fatalf("GetFile after repair: %v", err)
	}
	if fAfter.ALACDamage.HasDamage() || !fAfter.ALACDamage.IsRemoteRepaired() {
		t.Fatalf("expected DB alac_damage marked remote_repaired (default), got %+v", fAfter.ALACDamage)
	}
	if wantVia := alacrepair.EndpointHost(srv.URL); fAfter.ALACDamage.RepairedVia != wantVia {
		t.Fatalf("expected DB RepairedVia=%q, got %q", wantVia, fAfter.ALACDamage.RepairedVia)
	}
	dbRaw, err := os.ReadFile(dbTrackPath)
	if err != nil {
		t.Fatalf("ReadFile(dbTrackPath): %v", err)
	}
	dbTags, err := ammp4.ReadTags(bytes.NewReader(dbRaw), int64(len(dbRaw)))
	if err != nil {
		t.Fatalf("ReadTags(dbTrackPath): %v", err)
	}
	if dbTags.Custom["AlacBroken"] != "" {
		t.Fatalf("expected AlacBroken cleared on dbTrackPath, got %q", dbTags.Custom["AlacBroken"])
	}
	if wantVia := "via=" + alacrepair.EndpointHost(srv.URL); !strings.Contains(dbTags.Custom["AlacRepaired"], wantVia) {
		t.Fatalf("expected AlacRepaired to contain %q under default mark=repaired, got %q", wantVia, dbTags.Custom["AlacRepaired"])
	}
	if len(notified) != 1 || notified[0] != (domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-1"}) {
		t.Fatalf("expected resource_updated callback for alb-1, got %+v", notified)
	}

	// Mode 2: ScopeDir on custom external directory via Manager (regression for
	// mergeOptions preserving Options.Dir instead of falling back to DownloadsDir)
	// with mark="clear" (no AlacRepaired tag written).
	cfg.Download.ALACRepairRemoteMark = config.ALACRepairRemoteMarkClear
	mgr := NewManager(store, nil, tool)
	defer mgr.Close()
	if _, err := mgr.StartScan(ToolIDALACRepair, Options{Scope: ScopeDir, Dir: extDir}); err != nil {
		t.Fatalf("Manager.StartScan(dir): %v", err)
	}
	waitTool := func(busyState string) ToolSnapshot {
		t.Helper()
		return testwait.Until(t, 10*time.Second, "upgrade tool "+busyState, func() ToolSnapshot {
			snap, err := mgr.Get(ToolIDALACRepair)
			if err != nil {
				t.Fatalf("Manager.Get: %v", err)
			}
			return snap
		}, func(snap ToolSnapshot) bool {
			return snap.State != busyState
		})
	}
	snapScan := waitTool(StateScanning)
	if snapScan.Options.Dir != extDir {
		t.Fatalf("Manager.StartScan dropped Options.Dir: got %q want %q", snapScan.Options.Dir, extDir)
	}
	if snapScan.Probe == nil || snapScan.Probe.Scanned != 3 || snapScan.Probe.Actionable != 1 || snapScan.Probe.Unsupported != 1 || snapScan.Probe.Compliant != 1 {
		t.Fatalf("Manager.StartScan(dir) probe = %+v, want Scanned=3 Actionable=1 Unsupported=1 Compliant=1", snapScan.Probe)
	}
	if _, err := mgr.StartRun(ToolIDALACRepair, Options{Scope: ScopeDir, Dir: extDir}); err != nil {
		t.Fatalf("Manager.StartRun(dir): %v", err)
	}
	snapRun := waitTool(StateRunning)
	if snapRun.State != StateDone || snapRun.LastRun == nil || snapRun.LastRun.Migrated != 1 || snapRun.LastRun.Skipped != 2 || snapRun.LastRun.Failed != 0 {
		t.Fatalf("Manager.Run(dir) = %+v (run=%+v), want Done Migrated=1 Skipped=2 Failed=0", snapRun, snapRun.LastRun)
	}
	chAfter, err := ammp4.ExtractALACTrackChallengeFile(ctx, extRepPath, ammp4.ALACDamageProbeOptions{})
	if err != nil || chAfter.HasDamage() {
		t.Fatalf("external repaired file still damaged: ch=%+v err=%v", chAfter, err)
	}
	extRaw, err := os.ReadFile(extRepPath)
	if err != nil {
		t.Fatalf("ReadFile(extRepPath): %v", err)
	}
	extTags, err := ammp4.ReadTags(bytes.NewReader(extRaw), int64(len(extRaw)))
	if err != nil {
		t.Fatalf("ReadTags(extRepPath): %v", err)
	}
	if extTags.Custom["AlacBroken"] != "" || extTags.Custom["AlacRepaired"] != "" {
		t.Fatalf("expected neither AlacBroken nor AlacRepaired under mark=clear, got %+v", extTags.Custom)
	}
}

func TestALACRepairToolSerializesWithMigrateALACToFLAC(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "01. Race.m4a")
	l1, r1 := buildDamagedALACFileForUpgradeTest(t, trackPath, "JPTES2609001", true)

	reqEntered := make(chan struct{})
	releaseRepair := make(chan struct{})
	truthSrv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2609001": {l1, r1}})
	defer truthSrv.Close()

	blockingSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(reqEntered)
		<-releaseRepair
		req, err := http.NewRequestWithContext(r.Context(), r.Method, truthSrv.URL+r.URL.RequestURI(), r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := truthSrv.Client().Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		var body bytes.Buffer
		_, _ = body.ReadFrom(resp.Body)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body.Bytes())
	}))
	defer blockingSrv.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = dir
	cfg.Download.ALACRepairRemoteEnabled = true
	cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

	tool := &ALACRepairTool{
		Config:      func() config.Config { return cfg },
		Concurrency: 1,
		ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
			return alacrepair.NewClient(alacrepair.Config{
				Endpoint:          blockingSrv.URL,
				HTTPClient:        blockingSrv.Client(),
				SkipURLValidation: true,
			})
		},
	}

	repairDone := make(chan error, 1)
	go func() {
		_, err := tool.Run(t.Context(), Options{Scope: ScopeDir, Dir: dir}, nil)
		repairDone <- err
	}()

	select {
	case <-reqEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for repair HTTP request")
	}

	// Concurrent ALAC->FLAC migration targeting the same .m4a MUST block until
	// ALACRepairTool finishes and releases media.processOutputLocks.
	migrateDone := make(chan struct {
		res media.ALACToFLACMigrateResult
		err error
	}, 1)
	go func() {
		res, err := media.MigrateALACToFLAC(t.Context(), trackPath, media.ALACToFLACMigrateOptions{
			CompressionLevel: 5,
		})
		migrateDone <- struct {
			res media.ALACToFLACMigrateResult
			err error
		}{res, err}
	}()

	select {
	case m := <-migrateDone:
		close(releaseRepair)
		<-repairDone
		t.Fatalf("MigrateALACToFLAC ran concurrently while ALACRepairTool was in flight: res=%+v err=%v", m.res, m.err)
	case <-time.After(60 * time.Millisecond):
	}

	close(releaseRepair)
	if err := <-repairDone; err != nil {
		t.Fatalf("ALACRepairTool.Run: %v", err)
	}
	m := <-migrateDone
	if m.err != nil || !m.res.Migrated {
		t.Fatalf("MigrateALACToFLAC after repair = (%+v, %v), want Migrated=true", m.res, m.err)
	}
	// .flac exists and .m4a was NOT resurrected beside it.
	if _, err := os.Stat(trackPath); !os.IsNotExist(err) {
		t.Fatalf("deleted .m4a resurrected beside .flac (stat err=%v)", err)
	}
	if _, err := os.Stat(strings.TrimSuffix(trackPath, ".m4a") + ".flac"); err != nil {
		t.Fatalf("expected migrated .flac to exist: %v", err)
	}
}

type failOnceRepairStore struct {
	ALACRepairFileStore
	failed atomic.Bool
}

func (s *failOnceRepairStore) UpdateFileALACDamage(ctx context.Context, file db.DoneFile, dmg *domain.ALACDamage, newSize int64, now time.Time) (bool, error) {
	if s.failed.CompareAndSwap(false, true) {
		return false, errors.New("injected transient DB error")
	}
	return s.ALACRepairFileStore.UpdateFileALACDamage(ctx, file, dmg, newSize, now)
}

func (s *failOnceRepairStore) UpdateFileALACDamageByPath(ctx context.Context, absPath string, dmg *domain.ALACDamage, newSize int64, now time.Time) ([]domain.ResourceRef, error) {
	return nil, errors.New("injected transient DB error")
}

func TestALACRepairToolReconcilesStaleDBDamageOnCleanRetry(t *testing.T) {
	t.Parallel()
	for _, markMode := range []string{config.ALACRepairRemoteMarkRepaired, config.ALACRepairRemoteMarkClear} {
		t.Run("mark_"+markMode, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
			ctx := t.Context()
			now := time.Now().UTC()

			trackPath := filepath.Join(root, "01. RetryClean.m4a")
			l1, r1 := buildDamagedALACFileForUpgradeTest(t, trackPath, "JPTES2609002", true)

			if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-clean", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
				t.Fatal(err)
			}
			if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
				Album:      domain.Album{ID: "alb-clean", Name: "Album", ArtistName: "Artist"},
				Tracks:     []domain.Track{{SongID: "s1", Name: "Track", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
				Storefront: "jp",
				Now:        now,
			}); err != nil {
				t.Fatal(err)
			}
			key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-clean", SongID: "s1", Slot: domain.SlotMain}
			info, _ := os.Stat(trackPath)
			if err := store.MarkFileDone(ctx, key, db.FileOutcome{
				Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
				ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1},
				Now:        now,
			}); err != nil {
				t.Fatal(err)
			}

			srv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2609002": {l1, r1}})
			defer srv.Close()

			cfg := config.Default()
			cfg.Download.DownloadsDir = root
			cfg.Download.ALACRepairRemoteEnabled = true
			cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
			cfg.Download.ALACRepairRemoteMark = markMode

			// Run 1: disk is repaired, but DB sync fails with a transient error.
			tool1 := &ALACRepairTool{
				Store:  &failOnceRepairStore{ALACRepairFileStore: store},
				Config: func() config.Config { return cfg },
				ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
					return alacrepair.NewClient(alacrepair.Config{
						Endpoint:          srv.URL,
						HTTPClient:        srv.Client(),
						SkipURLValidation: true,
					})
				},
			}
			if _, err := tool1.Run(ctx, Options{Scope: ScopeDB}, nil); err != nil {
				t.Fatalf("Run 1: %v", err)
			}
			// Verify disk is clean while DB still holds stale damage.
			ch, err := ammp4.ExtractALACTrackChallengeFile(ctx, trackPath, ammp4.ALACDamageProbeOptions{})
			if err != nil || ch.HasDamage() {
				t.Fatalf("disk should be clean after Run 1: ch=%+v err=%v", ch, err)
			}
			fStale, err := store.GetFile(ctx, key)
			if err != nil || !fStale.ALACDamage.HasEscapeDamage() {
				t.Fatalf("expected stale DB damage after injected error, got %+v err=%v", fStale.ALACDamage, err)
			}

			// Run 2: retry sees "clean" on disk and MUST reconcile stale DB alac_damage.
			var notified []domain.ResourceRef
			tool2 := &ALACRepairTool{
				Store:      store,
				Config:     func() config.Config { return cfg },
				OnRepaired: func(ref domain.ResourceRef) { notified = append(notified, ref) },
				ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
					return alacrepair.NewClient(alacrepair.Config{
						Endpoint:          srv.URL,
						HTTPClient:        srv.Client(),
						SkipURLValidation: true,
					})
				},
			}
			run2, err := tool2.Run(ctx, Options{Scope: ScopeDB}, nil)
			if err != nil {
				t.Fatalf("Run 2: %v", err)
			}
			if run2.Migrated != 0 || run2.Skipped != 1 {
				t.Fatalf("Run 2 = %+v, want Migrated=0 Skipped=1 (clean retry path)", run2)
			}
			fAfter, err := store.GetFile(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if fAfter.ALACDamage.HasDamage() || fAfter.ALACDamage.HasEscapeDamage() {
				t.Fatalf("clean retry failed to reconcile stale DB alac_damage: %+v", fAfter.ALACDamage)
			}
			if markMode == config.ALACRepairRemoteMarkRepaired && !fAfter.ALACDamage.IsRemoteRepaired() {
				t.Fatalf("expected RemoteRepaired=true under mark=repaired, got %+v", fAfter.ALACDamage)
			}
			if markMode == config.ALACRepairRemoteMarkClear && fAfter.ALACDamage != nil {
				t.Fatalf("expected nil ALACDamage under mark=clear, got %+v", fAfter.ALACDamage)
			}
			if len(notified) != 1 || notified[0] != (domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-clean"}) {
				t.Fatalf("expected OnRepaired notification on clean reconciliation, got %+v", notified)
			}
		})
	}
}

func buildTestALACEscapePkt(sampleBits, channels int, left, right []int32, corruptTail4 []byte) []byte {
	n := len(left)
	totalBits := 3 + 4 + 12 + 1 + 2 + 1 + n*channels*sampleBits + 3
	out := make([]byte, (totalBits+7)/8)
	pos := 0
	writeBits := func(v uint32, width int) {
		for i := width - 1; i >= 0; i-- {
			if (v>>uint(i))&1 != 0 {
				out[pos>>3] |= 1 << uint(7-(pos&7))
			}
			pos++
		}
	}
	if channels == 2 {
		writeBits(1, 3)
	} else {
		writeBits(0, 3)
	}
	writeBits(0, 4)
	writeBits(0, 12)
	writeBits(0, 1)
	writeBits(0, 2)
	writeBits(1, 1)
	mask := uint32((1 << uint(sampleBits)) - 1)
	for i := 0; i < n; i++ {
		writeBits(uint32(left[i])&mask, sampleBits)
		if channels == 2 {
			writeBits(uint32(right[i])&mask, sampleBits)
		}
	}
	writeBits(7, 3)
	if len(corruptTail4) == 4 && len(out) >= 4 {
		copy(out[len(out)-4:], corruptTail4)
	}
	return out
}

func buildTestALACMP4(sampleRate uint32, sampleBits, channels, frameLen int, packets [][]byte) []byte {
	box := func(typ string, payload []byte) []byte {
		b := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
		copy(b[4:8], typ)
		copy(b[8:], payload)
		return b
	}
	fullBox := func(typ string, ver byte, payload []byte) []byte {
		p := make([]byte, 4+len(payload))
		p[0] = ver
		copy(p[4:], payload)
		return box(typ, p)
	}
	ftyp := box("ftyp", []byte("M4A \x00\x00\x00\x00M4A mp42isom"))
	cookie := make([]byte, 24)
	binary.BigEndian.PutUint32(cookie[0:4], uint32(frameLen))
	cookie[5] = byte(sampleBits)
	cookie[6] = 40
	cookie[7] = 10
	cookie[8] = 14
	cookie[9] = byte(channels)
	binary.BigEndian.PutUint32(cookie[20:24], sampleRate)
	alacCfg := fullBox("alac", 0, cookie)
	entry := make([]byte, 28)
	binary.BigEndian.PutUint16(entry[6:8], 1)
	binary.BigEndian.PutUint16(entry[16:18], uint16(channels))
	binary.BigEndian.PutUint16(entry[18:20], uint16(sampleBits))
	binary.BigEndian.PutUint32(entry[24:28], sampleRate<<16)
	entry = append(entry, alacCfg...)
	stsdPayload := make([]byte, 4)
	binary.BigEndian.PutUint32(stsdPayload, 1)
	stsd := fullBox("stsd", 0, append(stsdPayload, box("alac", entry)...))
	sttsPayload := make([]byte, 12)
	binary.BigEndian.PutUint32(sttsPayload[0:4], 1)
	binary.BigEndian.PutUint32(sttsPayload[4:8], uint32(len(packets)))
	binary.BigEndian.PutUint32(sttsPayload[8:12], uint32(frameLen))
	stts := fullBox("stts", 0, sttsPayload)
	stscPayload := make([]byte, 16)
	binary.BigEndian.PutUint32(stscPayload[0:4], 1)
	binary.BigEndian.PutUint32(stscPayload[4:8], 1)
	binary.BigEndian.PutUint32(stscPayload[8:12], uint32(len(packets)))
	binary.BigEndian.PutUint32(stscPayload[12:16], 1)
	stsc := fullBox("stsc", 0, stscPayload)
	stszPayload := make([]byte, 8+len(packets)*4)
	binary.BigEndian.PutUint32(stszPayload[4:8], uint32(len(packets)))
	var mdatBody []byte
	for i, p := range packets {
		binary.BigEndian.PutUint32(stszPayload[8+i*4:12+i*4], uint32(len(p)))
		mdatBody = append(mdatBody, p...)
	}
	stsz := fullBox("stsz", 0, stszPayload)
	buildMoov := func(mdatDataOffset uint32) []byte {
		stcoPayload := make([]byte, 8)
		binary.BigEndian.PutUint32(stcoPayload[0:4], 1)
		binary.BigEndian.PutUint32(stcoPayload[4:8], mdatDataOffset)
		stco := fullBox("stco", 0, stcoPayload)
		stbl := box("stbl", append(append(append(append(stsd, stts...), stsc...), stsz...), stco...))
		smhd := fullBox("smhd", 0, make([]byte, 4))
		minf := box("minf", append(smhd, stbl...))
		hdlr := fullBox("hdlr", 0, append([]byte{0, 0, 0, 0, 's', 'o', 'u', 'n'}, make([]byte, 13)...))
		mdhd := fullBox("mdhd", 0, make([]byte, 20))
		mdia := box("mdia", append(append(mdhd, hdlr...), minf...))
		trak := box("trak", mdia)
		mvhd := fullBox("mvhd", 0, make([]byte, 96))
		return box("moov", append(mvhd, trak...))
	}
	probeMoov := buildMoov(0)
	mdatDataOff := uint32(len(ftyp) + len(probeMoov) + 8)
	moov := buildMoov(mdatDataOff)
	mdat := box("mdat", mdatBody)
	return append(append(ftyp, moov...), mdat...)
}
