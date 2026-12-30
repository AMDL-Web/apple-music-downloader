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
				Pkt0           int   `json:"pkt0"`
				TargetSample   int64 `json:"target_sample"`
				CtxLeft        int   `json:"ctx_left"`
				CtxRight       int   `json:"ctx_right"`
				CtxExcludedRel []int `json:"ctx_excluded_rel"`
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
			excl := make(map[int]struct{}, len(f.CtxExcludedRel)+1)
			excl[0] = struct{}{}
			for _, rel := range f.CtxExcludedRel {
				excl[rel] = struct{}{}
			}
			var hdr [12]byte
			binary.LittleEndian.PutUint32(hdr[0:4], uint32(f.Pkt0))
			binary.LittleEndian.PutUint32(hdr[4:8], uint32(f.CtxLeft))
			binary.LittleEndian.PutUint32(hdr[8:12], uint32(f.CtxRight))
			h := sha256.New()
			h.Write(nonce)
			h.Write(hdr[:])
			var le4 [4]byte
			for rel := -f.CtxLeft; rel <= f.CtxRight; rel++ {
				if _, skip := excl[rel]; skip {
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
	*db.Store
	failed atomic.Bool
}

func (s *failOnceRepairStore) UpdateFileALACDamage(ctx context.Context, file db.DoneFile, dmg *domain.ALACDamage, newSize int64, now time.Time) (bool, error) {
	if s.failed.CompareAndSwap(false, true) {
		return false, errors.New("injected transient DB error")
	}
	return s.Store.UpdateFileALACDamage(ctx, file, dmg, newSize, now)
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
				ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
				Now:        now,
			}); err != nil {
				t.Fatal(err)
			}

			var remoteCalls atomic.Int32
			baseSrv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2609002": {l1, r1}})
			defer baseSrv.Close()
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				remoteCalls.Add(1)
				req, err := http.NewRequestWithContext(r.Context(), r.Method, baseSrv.URL+r.URL.RequestURI(), r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				req.Header = r.Header.Clone()
				resp, err := baseSrv.Client().Do(req)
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
			defer srv.Close()

			cfg := config.Default()
			cfg.Download.DownloadsDir = root
			cfg.Download.ALACRepairRemoteEnabled = true
			cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
			cfg.Download.ALACRepairRemoteMark = markMode

			// Run 1: disk is repaired, but DB sync fails with a transient error.
			tool1 := &ALACRepairTool{
				Store:  &failOnceRepairStore{Store: store},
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
			if got := remoteCalls.Load(); got != 1 {
				t.Fatalf("Run 1 remote calls = %d, want 1", got)
			}
			// Verify disk is clean while DB still holds stale damage (including FrameIndices).
			ch, err := ammp4.ExtractALACTrackChallengeFile(ctx, trackPath, ammp4.ALACDamageProbeOptions{})
			if err != nil || ch.HasDamage() {
				t.Fatalf("disk should be clean after Run 1: ch=%+v err=%v", ch, err)
			}
			fStale, err := store.GetFile(ctx, key)
			if err != nil || !fStale.ALACDamage.HasEscapeDamage() || len(fStale.ALACDamage.FrameIndices) != 1 {
				t.Fatalf("expected stale DB damage with FrameIndices after injected error, got %+v err=%v", fStale.ALACDamage, err)
			}

			// Close the remote server before Run 2: clean retry MUST reconcile
			// locally with zero remote requests even when remote is unreachable.
			srv.Close()
			beforeRun2, err := os.ReadFile(trackPath)
			if err != nil {
				t.Fatal(err)
			}

			// Run 2: retry sees "clean" on disk and MUST reconcile stale DB alac_damage
			// without making a redundant remote request or rewriting the file.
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
			if run2.Migrated != 0 || run2.Skipped != 1 || run2.Failed != 0 {
				t.Fatalf("Run 2 = %+v, want Migrated=0 Skipped=1 Failed=0 (clean retry path)", run2)
			}
			if got := remoteCalls.Load(); got != 1 {
				t.Fatalf("Run 2 made redundant remote request(s): total remote calls = %d, want 1", got)
			}
			afterRun2, err := os.ReadFile(trackPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(beforeRun2, afterRun2) {
				t.Fatal("Run 2 redundantly modified already-repaired file on disk")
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

func buildMono16DamagedALACForUpgradeTest(t *testing.T, path, isrc string, withBrokenTag bool) {
	t.Helper()
	const frameLen = 4096
	pkts := make([][]byte, 3)
	for i := 0; i < 3; i++ {
		l := make([]int32, frameLen)
		for s := 0; s < frameLen; s++ {
			l[s] = int32((((i*frameLen + s) * 19) % 10000) - 5000)
		}
		var tail []byte
		if i == 1 {
			tail = []byte{0x10, 0x40, 0x01, 0x00}
		}
		pkts[i] = buildTestALACEscapePkt(16, 1, l, nil, tail)
	}
	raw := buildTestALACMP4(44100, 16, 1, frameLen, pkts)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	custom := map[string]string{}
	if isrc != "" {
		custom["ISRC"] = isrc
	}
	if withBrokenTag {
		custom["AlacBroken"] = "result=damaged; noEnd=1; frames=3; escapes=3; format=16/44100; bad=#1@0.093:noEnd; by=amdl"
	}
	if len(custom) > 0 {
		if err := ammp4.WriteTags(t.Context(), path, ammp4.TrackTags{
			Title:  filepath.Base(path),
			Custom: custom,
		}, ammp4.TagWriteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestALACRepairToolPreservesDBDamageForUnsupportedMono16Bit(t *testing.T) {
	t.Parallel()
	for _, markMode := range []string{config.ALACRepairRemoteMarkRepaired, config.ALACRepairRemoteMarkClear} {
		t.Run("mark_"+markMode, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
			ctx := t.Context()
			now := time.Now().UTC()

			trackPath := filepath.Join(root, "01. Mono16.m4a")
			buildMono16DamagedALACForUpgradeTest(t, trackPath, "JPTES2609101", true)

			if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-mono", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
				t.Fatal(err)
			}
			if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
				Album:      domain.Album{ID: "alb-mono", Name: "Mono", ArtistName: "Artist"},
				Tracks:     []domain.Track{{SongID: "s1", Name: "Mono16", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
				Storefront: "jp",
				Now:        now,
			}); err != nil {
				t.Fatal(err)
			}
			key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-mono", SongID: "s1", Slot: domain.SlotMain}
			info, _ := os.Stat(trackPath)
			if err := store.MarkFileDone(ctx, key, db.FileOutcome{
				Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
				ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
				Now:        now,
			}); err != nil {
				t.Fatal(err)
			}

			var remoteCalls atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				remoteCalls.Add(1)
				http.Error(w, "should not be called", http.StatusInternalServerError)
			}))
			defer srv.Close()

			cfg := config.Default()
			cfg.Download.DownloadsDir = root
			cfg.Download.ALACRepairRemoteEnabled = true
			cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
			cfg.Download.ALACRepairRemoteMark = markMode

			var notified int
			tool := &ALACRepairTool{
				Store:      store,
				Config:     func() config.Config { return cfg },
				OnRepaired: func(domain.ResourceRef) { notified++ },
				ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
					return alacrepair.NewClient(alacrepair.Config{
						Endpoint:          srv.URL,
						HTTPClient:        srv.Client(),
						SkipURLValidation: true,
					})
				},
			}

			probe, err := tool.Probe(ctx, Options{Scope: ScopeDB}, nil)
			if err != nil {
				t.Fatalf("Probe(mono16): %v", err)
			}
			if probe.DamagedSources != 1 || probe.Unsupported != 1 || probe.Compliant != 0 || probe.Actionable != 0 {
				t.Fatalf("Probe(mono16) = %+v, want DamagedSources=1 Unsupported=1 Compliant=0 Actionable=0", probe)
			}

			run, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
			if err != nil {
				t.Fatalf("Run(mono16): %v", err)
			}
			if run.Migrated != 0 || run.Skipped != 1 || run.Failed != 0 {
				t.Fatalf("Run(mono16) = %+v, want Migrated=0 Skipped=1 Failed=0", run)
			}
			if remoteCalls.Load() != 0 {
				t.Fatalf("unexpected remote calls = %d, want 0", remoteCalls.Load())
			}
			if notified != 0 {
				t.Fatalf("OnRepaired called %d times for unsupported mono 16-bit track", notified)
			}
			fAfter, err := store.GetFile(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if !fAfter.ALACDamage.HasEscapeDamage() || fAfter.ALACDamage.IsRemoteRepaired() || fAfter.ALACDamage.DamagedEscapeFrames != 1 {
				t.Fatalf("mono 16-bit DB ALACDamage was wiped/corrupted under mark=%s: %+v", markMode, fAfter.ALACDamage)
			}
		})
	}
}

func TestALACRepairToolRepairsGenuineUnflaggedAndStealthDamage(t *testing.T) {
	t.Parallel()
	const frameLen = 4096

	// 1. Unflagged untouched bitstream damage (no AlacBroken, no AlacRepaired):
	// native scan finds the corrupt escape frame and repairs it.
	t.Run("unflagged bitstream damage without AlacBroken", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
		ctx := t.Context()
		now := time.Now().UTC()

		trackPath := filepath.Join(root, "01. Unflagged.m4a")
		var truthL, truthR []int32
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
			if i == 1 {
				tail = []byte{0x10, 0x40, 0x01, 0x00}
			}
			pkts[i] = buildTestALACEscapePkt(16, 2, l, r, tail)
		}
		if err := os.WriteFile(trackPath, buildTestALACMP4(44100, 16, 2, frameLen, pkts), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := ammp4.WriteTags(ctx, trackPath, ammp4.TrackTags{
			Title:  "Unflagged",
			Custom: map[string]string{"ISRC": "JPTES2609201"},
		}, ammp4.TagWriteOptions{}); err != nil {
			t.Fatal(err)
		}

		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-unflagged", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-unflagged", Name: "Alb", ArtistName: "Art"},
			Tracks:     []domain.Track{{SongID: "s1", Name: "T", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-unflagged", SongID: "s1", Slot: domain.SlotMain}
		info, _ := os.Stat(trackPath)
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}

		srv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2609201": {truthL, truthR}})
		defer srv.Close()
		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		tool := &ALACRepairTool{
			Store:  store,
			Config: func() config.Config { return cfg },
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
			},
		}
		res, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Migrated != 1 || res.Failed != 0 {
			t.Fatalf("Run(unflagged) = %+v, want Migrated=1 Failed=0", res)
		}
	})

	// 2. Stealth locally-patched/concealed damage (clean terminators, NO AlacBroken,
	// NO AlacRepaired) with PatchedPackets>0 in DB MUST still use DB FrameIndices
	// and repair via remote rather than falsely wiping DB damage as clean.
	t.Run("stealth locally-patched damage without AlacBroken or AlacRepaired", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
		ctx := t.Context()
		now := time.Now().UTC()

		trackPath := filepath.Join(root, "01. Stealth.m4a")
		var truthL, truthR []int32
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
			pktL := append([]int32(nil), l...)
			pktR := append([]int32(nil), r...)
			if i == 1 {
				// Simulate an earlier local END-tag patch/conceal: terminator is
				// clean, high bits match, but low bits of the last sample differ.
				pktL[frameLen-1] ^= 0x3
				pktR[frameLen-1] ^= 0x5
			}
			pkts[i] = buildTestALACEscapePkt(16, 2, pktL, pktR, nil)
		}
		if err := os.WriteFile(trackPath, buildTestALACMP4(44100, 16, 2, frameLen, pkts), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := ammp4.WriteTags(ctx, trackPath, ammp4.TrackTags{
			Title:  "Stealth",
			Custom: map[string]string{"ISRC": "JPTES2609202"},
		}, ammp4.TagWriteOptions{}); err != nil {
			t.Fatal(err)
		}

		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-stealth", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-stealth", Name: "Alb", ArtistName: "Art"},
			Tracks:     []domain.Track{{SongID: "s1", Name: "T", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-stealth", SongID: "s1", Slot: domain.SlotMain}
		info, _ := os.Stat(trackPath)
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
			ALACDamage: &domain.ALACDamage{PatchedPackets: 1, DamagedEscapeFrames: 1, Concealed: true, FrameIndices: []int{2}},
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}

		var remoteCalls atomic.Int32
		baseSrv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2609202": {truthL, truthR}})
		defer baseSrv.Close()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			remoteCalls.Add(1)
			req, _ := http.NewRequestWithContext(r.Context(), r.Method, baseSrv.URL+r.URL.RequestURI(), r.Body)
			req.Header = r.Header.Clone()
			resp, err := baseSrv.Client().Do(req)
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
		defer srv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
		cfg.Download.ALACRepairRemoteMark = config.ALACRepairRemoteMarkRepaired

		tool := &ALACRepairTool{
			Store:  &failOnceRepairStore{Store: store},
			Config: func() config.Config { return cfg },
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
			},
		}
		res1, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil {
			t.Fatalf("Run 1(stealth): %v", err)
		}
		if res1.Migrated != 1 || remoteCalls.Load() != 1 {
			t.Fatalf("Run 1(stealth) = %+v remoteCalls=%d, want Migrated=1 remoteCalls=1", res1, remoteCalls.Load())
		}

		// Now disk carries AlacRepaired while DB still has PatchedPackets=1 + FrameIndices=[2].
		// Close remote and retry: MUST reconcile locally with 0 additional HTTP requests!
		srv.Close()
		tool2 := &ALACRepairTool{
			Store:  store,
			Config: func() config.Config { return cfg },
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
			},
		}
		res2, err := tool2.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil {
			t.Fatalf("Run 2(reconcile after stealth): %v", err)
		}
		if res2.Migrated != 0 || res2.Skipped != 1 || res2.Failed != 0 || remoteCalls.Load() != 1 {
			t.Fatalf("Run 2 = %+v remoteCalls=%d, want Migrated=0 Skipped=1 Failed=0 remoteCalls=1", res2, remoteCalls.Load())
		}
		fAfter, err := store.GetFile(ctx, key)
		if err != nil || !fAfter.ALACDamage.IsRemoteRepaired() {
			t.Fatalf("expected RemoteRepaired=true after offline reconcile, got %+v err=%v", fAfter.ALACDamage, err)
		}
	})
}

type faultInjectingRepairStore struct {
	ALACRepairFileStore
	refuseErr   error
	byPathCalls atomic.Int32
}

func (s *faultInjectingRepairStore) RefuseActiveRun(ctx context.Context, kind domain.ResourceKind, id string) error {
	if s.refuseErr != nil {
		return s.refuseErr
	}
	return s.ALACRepairFileStore.RefuseActiveRun(ctx, kind, id)
}

func (s *faultInjectingRepairStore) UpdateFileALACDamageByPath(ctx context.Context, absPath string, dmg *domain.ALACDamage, newSize int64, now time.Time) ([]domain.ResourceRef, error) {
	s.byPathCalls.Add(1)
	return s.ALACRepairFileStore.UpdateFileALACDamageByPath(ctx, absPath, dmg, newSize, now)
}

func TestALACRepairToolStaleSnapshotDBErrorsAndNoUnversionedFallback(t *testing.T) {
	t.Parallel()

	// 1. Real DB error from RefuseActiveRun MUST abort repair (never continue repairing).
	t.Run("RefuseActiveRun DB error aborts repair", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
		ctx := t.Context()
		now := time.Now().UTC()

		trackPath := filepath.Join(root, "01. DBErr.m4a")
		buildDamagedALACFileForUpgradeTest(t, trackPath, "JPTES2609301", true)

		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-dberr", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-dberr", Name: "Alb", ArtistName: "Art"},
			Tracks:     []domain.Track{{SongID: "s1", Name: "T", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-dberr", SongID: "s1", Slot: domain.SlotMain}
		info, _ := os.Stat(trackPath)
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}

		var remoteCalls atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			remoteCalls.Add(1)
			http.Error(w, "should not be called", http.StatusInternalServerError)
		}))
		defer srv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		faultStore := &faultInjectingRepairStore{
			ALACRepairFileStore: store,
			refuseErr:           errors.New("sqlite disk I/O error"),
		}
		tool := &ALACRepairTool{
			Store:  faultStore,
			Config: func() config.Config { return cfg },
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
			},
		}
		res, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Failed != 1 || res.Migrated != 0 || remoteCalls.Load() != 0 {
			t.Fatalf("Run(RefuseActiveRun DB err) = %+v remoteCalls=%d, want Failed=1 Migrated=0 remoteCalls=0", res, remoteCalls.Load())
		}
	})

	// 2. CompletedAt version conflict detected inside LockOutputPath skips stale
	// candidate cleanly without repairing or calling UpdateFileALACDamageByPath.
	t.Run("CompletedAt version change before lock skips stale candidate", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
		ctx := t.Context()
		t1 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
		t2 := t1.Add(10 * time.Second)

		trackPath := filepath.Join(root, "01. StaleVer.m4a")
		l1, r1 := buildDamagedALACFileForUpgradeTest(t, trackPath, "JPTES2609302", true)

		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-stale", WantedAll: true, Source: domain.SourceManual, Now: t1}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-stale", Name: "Alb", ArtistName: "Art"},
			Tracks:     []domain.Track{{SongID: "s1", Name: "T", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
			Storefront: "jp",
			Now:        t1,
		}); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-stale", SongID: "s1", Slot: domain.SlotMain}
		info, _ := os.Stat(trackPath)
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
			Now:        t1,
		}); err != nil {
			t.Fatal(err)
		}

		// Hold output lock while ALACRepairTool starts and snapshots DoneFiles at t1.
		unlock, err := media.LockOutputPath(ctx, trackPath)
		if err != nil {
			t.Fatal(err)
		}

		doneFilesCalled := make(chan struct{})
		wrappedStore := &hookedDoneFilesStore{
			faultInjectingRepairStore: &faultInjectingRepairStore{ALACRepairFileStore: store},
			onDoneFiles: func() {
				select {
				case <-doneFilesCalled:
				default:
					close(doneFilesCalled)
				}
			},
		}

		var remoteCalls atomic.Int32
		srv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2609302": {l1, r1}})
		defer srv.Close()
		countingSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			remoteCalls.Add(1)
			http.Error(w, "should not be called", http.StatusInternalServerError)
		}))
		defer countingSrv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		tool := &ALACRepairTool{
			Store:       wrappedStore,
			Config:      func() config.Config { return cfg },
			Concurrency: 1,
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{Endpoint: countingSrv.URL, HTTPClient: countingSrv.Client(), SkipURLValidation: true})
			},
		}

		type runRes struct {
			s   RunSummary
			err error
		}
		ch := make(chan runRes, 1)
		go func() {
			s, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
			ch <- runRes{s, err}
		}()

		select {
		case <-doneFilesCalled:
		case <-time.After(5 * time.Second):
			unlock()
			t.Fatal("timed out waiting for DoneFiles snapshot")
		}

		// Replace the slot at the same path with a newer CompletedAt (t2) and a
		// distinct damage record while ALACRepairTool is blocked on LockOutputPath.
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 3, FrameIndices: []int{2, 3, 4}},
			Now:        t2,
		}); err != nil {
			unlock()
			t.Fatal(err)
		}
		unlock()

		got := <-ch
		if got.err != nil {
			t.Fatalf("Run: %v", got.err)
		}
		if got.s.Migrated != 0 || got.s.Skipped != 1 || got.s.Failed != 0 || remoteCalls.Load() != 0 {
			t.Fatalf("Run(stale version) = %+v remoteCalls=%d, want Migrated=0 Skipped=1 Failed=0 remoteCalls=0", got.s, remoteCalls.Load())
		}
		if wrappedStore.byPathCalls.Load() != 0 {
			t.Fatalf("UpdateFileALACDamageByPath called %d times, want 0", wrappedStore.byPathCalls.Load())
		}

		// Also verify syncDBRepaired and reconcileDBClean NEVER fall back to
		// UpdateFileALACDamageByPath when given a DB-sourced stale CompletedAt snapshot.
		staleSnap := db.DoneFile{
			Key:         key,
			Path:        trackPath,
			StoredPath:  filepath.Base(trackPath),
			CompletedAt: t1.Format("2006-01-02T15:04:05.000000000Z07:00"),
			ALACDamage:  &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}},
		}
		tool.syncDBRepaired(ctx, alacRepairCandidate{path: trackPath, dbFile: &staleSnap}, alacrepair.RepairOutcome{
			Status: "matched", RepairedFrames: 1, EndpointHost: "repair.example.com",
		}, false, info)
		tool.reconcileDBClean(ctx, alacRepairCandidate{path: trackPath, dbFile: &staleSnap}, false, "repair.example.com", info.Size())
		if wrappedStore.byPathCalls.Load() != 0 {
			t.Fatalf("syncDBRepaired/reconcileDBClean fell back to UpdateFileALACDamageByPath (%d calls)", wrappedStore.byPathCalls.Load())
		}
		fAfter, err := store.GetFile(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if fAfter.ALACDamage == nil || fAfter.ALACDamage.DamagedEscapeFrames != 3 {
			t.Fatalf("newer slot ALACDamage was overwritten by stale snapshot: %+v", fAfter.ALACDamage)
		}
	})
}

type hookedDoneFilesStore struct {
	*faultInjectingRepairStore
	onDoneFiles func()
}

func (s *hookedDoneFilesStore) DoneFiles(ctx context.Context, kind domain.ResourceKind, id string) ([]db.DoneFile, error) {
	out, err := s.faultInjectingRepairStore.DoneFiles(ctx, kind, id)
	if s.onDoneFiles != nil {
		s.onDoneFiles()
	}
	return out, err
}

func buildStealthLocallyPatchedALACForUpgradeTest(t *testing.T, path, isrc string, numPkts int, damagedPkt0s []int, alacBrokenTag string) (truthL, truthR []int32) {
	t.Helper()
	const frameLen = 4096
	damaged := make(map[int]struct{}, len(damagedPkt0s))
	for _, p := range damagedPkt0s {
		damaged[p] = struct{}{}
	}
	pkts := make([][]byte, numPkts)
	for i := 0; i < numPkts; i++ {
		l := make([]int32, frameLen)
		r := make([]int32, frameLen)
		for s := 0; s < frameLen; s++ {
			idx := i*frameLen + s
			l[s] = int32(((idx * 19) % 10000) - 5000)
			r[s] = int32(((idx * 29) % 10000) - 5000)
		}
		truthL = append(truthL, l...)
		truthR = append(truthR, r...)
		pktL := append([]int32(nil), l...)
		pktR := append([]int32(nil), r...)
		if _, ok := damaged[i]; ok {
			// Simulate earlier local END-tag patch/conceal: clean terminator,
			// intact MSBs, corrupted LSBs on the final sample of the escape packet.
			pktL[frameLen-1] ^= 0x3
			pktR[frameLen-1] ^= 0x5
		}
		pkts[i] = buildTestALACEscapePkt(16, 2, pktL, pktR, nil)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buildTestALACMP4(44100, 16, 2, frameLen, pkts), 0o644); err != nil {
		t.Fatal(err)
	}
	custom := map[string]string{}
	if isrc != "" {
		custom["ISRC"] = isrc
	}
	if alacBrokenTag != "" {
		custom["AlacBroken"] = alacBrokenTag
	}
	if len(custom) > 0 {
		if err := ammp4.WriteTags(t.Context(), path, ammp4.TrackTags{
			Title:  filepath.Base(path),
			Custom: custom,
		}, ammp4.TagWriteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return truthL, truthR
}

func TestALACRepairToolPartialRepair51Frames50DBHintsNeverStampsRepaired(t *testing.T) {
	t.Parallel()
	// 51 locally-patched damaged frames spaced across 103 packets (odd pkt0s
	// 1,3,...,101 so no unhinted 51st frame sits inside frame 50's ±4096 proof
	// window), while DB stores only the capped first 50 FrameIndices.
	damagedPkts := make([]int, 51)
	dbFrameIndices := make([]int, 50)
	for i := range damagedPkts {
		pkt0 := 2*i + 1
		damagedPkts[i] = pkt0
		if i < len(dbFrameIndices) {
			dbFrameIndices[i] = pkt0 + 1 // 1-based in domain.ALACDamage
		}
	}

	for _, tc := range []struct {
		name     string
		markMode string
		withTag  bool
	}{
		{"mark_repaired_stealth", config.ALACRepairRemoteMarkRepaired, false},
		{"mark_repaired_with_AlacBroken", config.ALACRepairRemoteMarkRepaired, true},
		{"mark_clear_stealth", config.ALACRepairRemoteMarkClear, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
			ctx := t.Context()
			now := time.Now().UTC()

			trackPath := filepath.Join(root, "01. Partial51.m4a")
			brokenTag := ""
			if tc.withTag {
				brokenTag = "result=damaged; noEnd=51; frames=103; bad=#1@0.093:noEnd; by=amdl"
			}
			truthL, truthR := buildStealthLocallyPatchedALACForUpgradeTest(t, trackPath, "JPTES2609511", 103, damagedPkts, brokenTag)

			if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-p51", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
				t.Fatal(err)
			}
			if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
				Album:      domain.Album{ID: "alb-p51", Name: "Partial51", ArtistName: "Artist"},
				Tracks:     []domain.Track{{SongID: "s1", Name: "T", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
				Storefront: "jp",
				Now:        now,
			}); err != nil {
				t.Fatal(err)
			}
			key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-p51", SongID: "s1", Slot: domain.SlotMain}
			info, _ := os.Stat(trackPath)
			if err := store.MarkFileDone(ctx, key, db.FileOutcome{
				Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
				ALACDamage: &domain.ALACDamage{
					PatchedPackets:      51,
					DamagedEscapeFrames: 51,
					Concealed:           true,
					FrameIndices:        append([]int(nil), dbFrameIndices...),
				},
				Now: now,
			}); err != nil {
				t.Fatal(err)
			}

			var remoteCalls atomic.Int32
			var lastReqFrames atomic.Int32
			baseSrv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2609511": {truthL, truthR}})
			defer baseSrv.Close()
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				remoteCalls.Add(1)
				var raw bytes.Buffer
				_, _ = raw.ReadFrom(r.Body)
				var peek struct {
					Frames []json.RawMessage `json:"frames"`
				}
				_ = json.Unmarshal(raw.Bytes(), &peek)
				lastReqFrames.Store(int32(len(peek.Frames)))

				req, _ := http.NewRequestWithContext(r.Context(), r.Method, baseSrv.URL+r.URL.RequestURI(), bytes.NewReader(raw.Bytes()))
				req.Header = r.Header.Clone()
				resp, err := baseSrv.Client().Do(req)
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
			defer srv.Close()

			cfg := config.Default()
			cfg.Download.DownloadsDir = root
			cfg.Download.ALACRepairRemoteEnabled = true
			cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
			cfg.Download.ALACRepairRemoteMark = tc.markMode

			tool := &ALACRepairTool{
				Store:  store,
				Config: func() config.Config { return cfg },
				ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
					return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
				},
			}

			// Run 1: requests only the 50 DB-hinted frames out of 51 damaged frames ->
			// MUST treat as partial, NEVER stamp AlacRepaired, NEVER clear AlacBroken,
			// NEVER persist a mark=clear receipt, and preserve DB damage.
			res1, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
			if err != nil {
				t.Fatalf("Run 1: %v", err)
			}
			if res1.Migrated != 0 || res1.Skipped != 1 || res1.Failed != 0 {
				t.Fatalf("Run 1 = %+v, want Migrated=0 Skipped=1 Failed=0", res1)
			}
			if remoteCalls.Load() != 1 || lastReqFrames.Load() != 50 {
				t.Fatalf("Run 1 remoteCalls=%d reqFrames=%d, want 1 and 50", remoteCalls.Load(), lastReqFrames.Load())
			}
			rawDisk, err := os.ReadFile(trackPath)
			if err != nil {
				t.Fatal(err)
			}
			tags, err := ammp4.ReadTags(bytes.NewReader(rawDisk), int64(len(rawDisk)))
			if err != nil {
				t.Fatal(err)
			}
			if tags.Custom["AlacRepaired"] != "" {
				t.Fatalf("partial repair stamped AlacRepaired on disk: %q", tags.Custom["AlacRepaired"])
			}
			if tc.withTag && tags.Custom["AlacBroken"] == "" {
				t.Fatal("partial repair cleared AlacBroken on disk")
			}
			if recRaw, ok, err := store.GetConfigMeta(ctx, alacRepairReceiptKey(trackPath)); err != nil || (ok && recRaw != "") {
				t.Fatalf("partial repair persisted mark=clear receipt: ok=%v raw=%q err=%v", ok, recRaw, err)
			}
			fAfter1, err := store.GetFile(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if !fAfter1.ALACDamage.HasEscapeDamage() || fAfter1.ALACDamage.IsRemoteRepaired() || fAfter1.ALACDamage.DamagedEscapeFrames != 51 {
				t.Fatalf("Run 1 corrupted DB ALACDamage: %+v", fAfter1.ALACDamage)
			}

			// Run 2 (offline, remote closed): MUST NOT mark DB RemoteRepaired: true
			// or clear DB damage!
			srv.Close()
			res2, err := tool.Run(ctx, Options{Scope: ScopeDB}, nil)
			if err != nil {
				t.Fatalf("Run 2: %v", err)
			}
			if res2.Migrated != 0 || res2.Skipped != 0 || res2.Failed != 1 {
				t.Fatalf("Run 2 (offline after partial) = %+v, want Migrated=0 Skipped=0 Failed=1", res2)
			}
			fAfter2, err := store.GetFile(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if !fAfter2.ALACDamage.HasEscapeDamage() || fAfter2.ALACDamage.IsRemoteRepaired() || fAfter2.ALACDamage.DamagedEscapeFrames != 51 {
				t.Fatalf("Run 2 offline wrongly cleared or marked RemoteRepaired on partial track: %+v", fAfter2.ALACDamage)
			}
		})
	}
}

func TestALACRepairToolStealthMarkClearOfflineReconciliationAndNegativeCases(t *testing.T) {
	t.Parallel()

	t.Run("mark=clear stealth repair with DB sync failure reconciles offline via receipt and deletes receipt", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
		ctx := t.Context()
		now := time.Now().UTC()

		trackPath := filepath.Join(root, "01. StealthClear.m4a")
		truthL, truthR := buildStealthLocallyPatchedALACForUpgradeTest(t, trackPath, "JPTES2609601", 3, []int{1}, "")

		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-sc", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-sc", Name: "Alb", ArtistName: "Art"},
			Tracks:     []domain.Track{{SongID: "s1", Name: "T", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-sc", SongID: "s1", Slot: domain.SlotMain}
		info, _ := os.Stat(trackPath)
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
			ALACDamage: &domain.ALACDamage{PatchedPackets: 1, DamagedEscapeFrames: 1, Concealed: true, FrameIndices: []int{2}},
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}

		var remoteCalls atomic.Int32
		baseSrv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2609601": {truthL, truthR}})
		defer baseSrv.Close()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			remoteCalls.Add(1)
			req, _ := http.NewRequestWithContext(r.Context(), r.Method, baseSrv.URL+r.URL.RequestURI(), r.Body)
			req.Header = r.Header.Clone()
			resp, err := baseSrv.Client().Do(req)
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
		defer srv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
		cfg.Download.ALACRepairRemoteMark = config.ALACRepairRemoteMarkClear

		// Run 1: disk is repaired under mark=clear (no AlacRepaired tag written),
		// UpdateFileALACDamage fails -> receipt persists in config_meta.
		tool1 := &ALACRepairTool{
			Store:  &failOnceRepairStore{Store: store},
			Config: func() config.Config { return cfg },
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
			},
		}
		res1, err := tool1.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil {
			t.Fatalf("Run 1: %v", err)
		}
		if res1.Migrated != 1 || res1.Failed != 0 || remoteCalls.Load() != 1 {
			t.Fatalf("Run 1 = %+v remoteCalls=%d, want Migrated=1 Failed=0 remoteCalls=1", res1, remoteCalls.Load())
		}
		rawDisk, err := os.ReadFile(trackPath)
		if err != nil {
			t.Fatal(err)
		}
		tags, err := ammp4.ReadTags(bytes.NewReader(rawDisk), int64(len(rawDisk)))
		if err != nil {
			t.Fatal(err)
		}
		if tags.Custom["AlacRepaired"] != "" {
			t.Fatalf("mark=clear unexpectedly wrote AlacRepaired tag: %q", tags.Custom["AlacRepaired"])
		}
		if recRaw, ok, err := store.GetConfigMeta(ctx, alacRepairReceiptKey(trackPath)); err != nil || !ok || recRaw == "" {
			t.Fatalf("expected persisted mark=clear receipt after DB sync failure, got ok=%v raw=%q err=%v", ok, recRaw, err)
		}

		// Close remote before Run 2: MUST reconcile offline with 0 HTTP calls,
		// clear DB ALACDamage to nil, and delete the consumed receipt!
		srv.Close()
		var notified []domain.ResourceRef
		tool2 := &ALACRepairTool{
			Store:      store,
			Config:     func() config.Config { return cfg },
			OnRepaired: func(ref domain.ResourceRef) { notified = append(notified, ref) },
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
			},
		}
		res2, err := tool2.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil {
			t.Fatalf("Run 2: %v", err)
		}
		if res2.Migrated != 0 || res2.Skipped != 1 || res2.Failed != 0 {
			t.Fatalf("Run 2 = %+v, want Migrated=0 Skipped=1 Failed=0", res2)
		}
		if remoteCalls.Load() != 1 {
			t.Fatalf("Run 2 made redundant HTTP calls: total remoteCalls=%d, want 1", remoteCalls.Load())
		}
		fAfter, err := store.GetFile(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if fAfter.ALACDamage != nil {
			t.Fatalf("expected DB ALACDamage == nil after offline mark=clear reconcile, got %+v", fAfter.ALACDamage)
		}
		if len(notified) != 1 || notified[0] != (domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-sc"}) {
			t.Fatalf("expected OnRepaired notification on offline reconcile, got %+v", notified)
		}
		if recRaw, ok, err := store.GetConfigMeta(ctx, alacRepairReceiptKey(trackPath)); err != nil || ok {
			t.Fatalf("consumed receipt was not deleted from config_meta: ok=%v raw=%q err=%v", ok, recRaw, err)
		}
	})

	t.Run("negative: unrepaired stealth damage without receipt or with forged receipt still hits remote", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		store := dbtest.OpenWith(t, db.Options{DownloadsDir: root})
		ctx := t.Context()
		now := time.Now().UTC()

		trackPath := filepath.Join(root, "01. UnrepairedStealth.m4a")
		truthL, truthR := buildStealthLocallyPatchedALACForUpgradeTest(t, trackPath, "JPTES2609602", 3, []int{1}, "")

		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-sc-neg", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-sc-neg", Name: "Alb", ArtistName: "Art"},
			Tracks:     []domain.Track{{SongID: "s1", Name: "T", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available}},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-sc-neg", SongID: "s1", Slot: domain.SlotMain}
		info, _ := os.Stat(trackPath)
		if err := store.MarkFileDone(ctx, key, db.FileOutcome{
			Path: trackPath, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: info.Size(),
			ALACDamage: &domain.ALACDamage{PatchedPackets: 1, DamagedEscapeFrames: 1, Concealed: true, FrameIndices: []int{2}},
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}

		// First plant a forged receipt with matching size + mod_time_ns but wrong
		// samples_sha256: MUST NOT reconcile clean offline!
		forged, _ := json.Marshal(alacRepairReceipt{
			Size:          info.Size(),
			ModTimeNS:     info.ModTime().UnixNano(),
			SamplesSHA256: strings.Repeat("a", 64),
		})
		if err := store.SetConfigMeta(ctx, alacRepairReceiptKey(trackPath), string(forged)); err != nil {
			t.Fatal(err)
		}

		var remoteCalls atomic.Int32
		baseSrv := startMockV2RepairServer(t, map[string][2][]int32{"JPTES2609602": {truthL, truthR}})
		defer baseSrv.Close()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			remoteCalls.Add(1)
			req, _ := http.NewRequestWithContext(r.Context(), r.Method, baseSrv.URL+r.URL.RequestURI(), r.Body)
			req.Header = r.Header.Clone()
			resp, err := baseSrv.Client().Do(req)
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
		defer srv.Close()

		cfg := config.Default()
		cfg.Download.DownloadsDir = root
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"
		cfg.Download.ALACRepairRemoteMark = config.ALACRepairRemoteMarkClear

		// With closed remote and no valid receipt, MUST attempt remote and fail
		// (preserving DB stealth damage).
		closedSrv := httptest.NewTLSServer(http.NotFoundHandler())
		closedURL, closedClient := closedSrv.URL, closedSrv.Client()
		closedSrv.Close()
		offlineTool := &ALACRepairTool{
			Store:  store,
			Config: func() config.Config { return cfg },
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{Endpoint: closedURL, HTTPClient: closedClient, SkipURLValidation: true})
			},
		}
		resOff, err := offlineTool.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil {
			t.Fatalf("offline Run: %v", err)
		}
		if resOff.Failed != 1 || resOff.Skipped != 0 || resOff.Migrated != 0 {
			t.Fatalf("offline Run(unrepaired stealth + forged receipt) = %+v, want Failed=1 Skipped=0 Migrated=0", resOff)
		}
		fStillDamaged, err := store.GetFile(ctx, key)
		if err != nil || !fStillDamaged.ALACDamage.HasEscapeDamage() {
			t.Fatalf("unrepaired stealth DB damage was cleared without matching receipt: %+v err=%v", fStillDamaged.ALACDamage, err)
		}

		// Remove forged receipt and run against live remote: MUST hit remote,
		// repair cleanly, clear DB ALACDamage == nil, and leave zero receipt bloat.
		if err := store.DeleteConfigMeta(ctx, alacRepairReceiptKey(trackPath)); err != nil {
			t.Fatal(err)
		}
		liveTool := &ALACRepairTool{
			Store:  store,
			Config: func() config.Config { return cfg },
			ClientFactory: func(_ config.DownloadConfig) (*alacrepair.Client, error) {
				return alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
			},
		}
		resLive, err := liveTool.Run(ctx, Options{Scope: ScopeDB}, nil)
		if err != nil {
			t.Fatalf("live Run: %v", err)
		}
		if resLive.Migrated != 1 || resLive.Failed != 0 || remoteCalls.Load() != 1 {
			t.Fatalf("live Run(unrepaired stealth without receipt) = %+v remoteCalls=%d, want Migrated=1 Failed=0 remoteCalls=1", resLive, remoteCalls.Load())
		}
		fClean, err := store.GetFile(ctx, key)
		if err != nil || fClean.ALACDamage != nil {
			t.Fatalf("expected DB ALACDamage == nil after live mark=clear repair, got %+v err=%v", fClean.ALACDamage, err)
		}
		if recRaw, ok, err := store.GetConfigMeta(ctx, alacRepairReceiptKey(trackPath)); err != nil || ok {
			t.Fatalf("receipt remained in config_meta after successful DB sync: ok=%v raw=%q err=%v", ok, recRaw, err)
		}
	})
}

func TestParseDiskAlacRepairedViaDelegatesToSDK(t *testing.T) {
	t.Parallel()
	if found, via := parseDiskAlacRepairedVia(ammp4.TrackTags{
		Custom: map[string]string{
			"AlacRepaired": "result=repaired; repaired=1; frames=#246@22.848; verified=proof_sha256; via=repair.amdl.dev; by=amdl",
		},
	}); !found || via != "repair.amdl.dev" {
		t.Fatalf("canonical Custom = (%v, %q), want (true, repair.amdl.dev)", found, via)
	}
	if found, via := parseDiskAlacRepairedVia(ammp4.TrackTags{
		Custom: map[string]string{
			"ALACREPAIRED": "result=repaired; repaired=2; frames=#1@0.093,#2@0.186; verified=proof_sha256; VIA=repair.example.com",
		},
	}); !found || via != "repair.example.com" {
		t.Fatalf("case-insensitive Custom = (%v, %q), want (true, repair.example.com)", found, via)
	}
	if found, via := parseDiskAlacRepairedVia(ammp4.TrackTags{
		MultiCustom: map[string][]string{
			"AlacRepaired": {"not-a-tag", "result=repaired; repaired=1; verified=proof_sha256"},
		},
	}); !found || via != "" {
		t.Fatalf("MultiCustom without via = (%v, %q), want (true, \"\")", found, via)
	}
	if found, via := parseDiskAlacRepairedVia(ammp4.TrackTags{
		Custom: map[string]string{
			"AlacRepaired": "result=damaged; noEnd=1; bad=#1@0.093:noEnd",
		},
	}); found || via != "" {
		t.Fatalf("damaged value in AlacRepaired = (%v, %q), want (false, \"\")", found, via)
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
