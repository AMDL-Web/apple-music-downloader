package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/hooks"
)

// makeAcceptanceALACMP4 builds a valid 1-frame 16-bit/44.1kHz stereo ALAC
// escape-frame M4A in pure Go. When corruptTail is true, the last 4 bytes are
// clobbered (missing TYPE_END + non-zero tail) so ammp4.ScanALACPackets fails.
func makeAcceptanceALACMP4(t *testing.T, corruptTail bool) []byte {
	t.Helper()
	box := func(kind string, body []byte) []byte {
		out := make([]byte, 8+len(body))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], kind)
		copy(out[8:], body)
		return out
	}

	const (
		spf      = 4096
		ch       = 2
		bits     = 16
		rate     = 44100
		rawBytes = spf * ch * (bits / 8) // 16384
		pktSize  = rawBytes + 4          // 16388
	)
	pkt := make([]byte, pktSize)
	// Stereo escape frame header (23 bits):
	// tag=001 (3b), inst=0000 (4b), unused=0 (12b), hasSize=0 (1b), shift=00 (2b), notCompressed=1 (1b)
	// Byte 0: 001_0000_0 = 0x20, Byte 1: 0x00, Byte 2: 0000_000_1 = 0x02? Wait:
	// bit 0..2 = 001 -> byte0 bits 7..5 = 001 (0x20)
	// bit 3..6 = 0000
	// bit 7..18 = 000000000000
	// bit 19 = 0 (hasSize)
	// bit 20..21 = 00 (unused shift)
	// bit 22 = 1 (notCompressed) -> byte2 bit 1 (0x02)!
	pkt[0] = 0x20
	pkt[2] = 0x02
	// Canonical TYPE_END (0b111) starts at bit 23 + 16384*8 = 131095 (byte 16386 bit 0 + byte 16387 bits 7..6):
	if corruptTail {
		// Simulate Apple glibc chunk header clobbering last 4 bytes (no TYPE_END).
		pkt[pktSize-4] = 0x10
		pkt[pktSize-3] = 0x40
		pkt[pktSize-2] = 0x00
		pkt[pktSize-1] = 0x00
	} else {
		pkt[pktSize-2] = 0x01
		pkt[pktSize-1] = 0xC0
	}

	ftyp := box("ftyp", append([]byte("M4A \x00\x00\x00\x00M4A "), []byte("mp42")...))
	mdat := box("mdat", pkt)
	chunkOffset := uint32(len(ftyp) + 8)

	cookie := make([]byte, 28)
	binary.BigEndian.PutUint32(cookie[4:8], spf)
	cookie[9] = bits
	cookie[10] = 40
	cookie[11] = 10
	cookie[12] = 14
	cookie[13] = ch
	binary.BigEndian.PutUint32(cookie[24:28], rate)

	entryHdr := make([]byte, 28)
	binary.BigEndian.PutUint16(entryHdr[6:8], 1)     // data_reference_index
	binary.BigEndian.PutUint16(entryHdr[16:18], ch)  // channelcount
	binary.BigEndian.PutUint16(entryHdr[18:20], 16)  // samplesize
	binary.BigEndian.PutUint32(entryHdr[24:28], rate<<16)
	entry := box("alac", append(entryHdr, box("alac", cookie)...))

	stsd := box("stsd", append([]byte{0, 0, 0, 0, 0, 0, 0, 1}, entry...))
	stszBody := make([]byte, 16)
	binary.BigEndian.PutUint32(stszBody[8:12], 1)
	binary.BigEndian.PutUint32(stszBody[12:16], pktSize)
	stsz := box("stsz", stszBody)
	stscBody := make([]byte, 20)
	binary.BigEndian.PutUint32(stscBody[4:8], 1)
	binary.BigEndian.PutUint32(stscBody[8:12], 1)
	binary.BigEndian.PutUint32(stscBody[12:16], 1)
	binary.BigEndian.PutUint32(stscBody[16:20], 1)
	stsc := box("stsc", stscBody)
	stcoBody := make([]byte, 12)
	binary.BigEndian.PutUint32(stcoBody[4:8], 1)
	binary.BigEndian.PutUint32(stcoBody[8:12], chunkOffset)
	stco := box("stco", stcoBody)

	sttsBody := make([]byte, 16)
	binary.BigEndian.PutUint32(sttsBody[4:8], 1)
	binary.BigEndian.PutUint32(sttsBody[8:12], 1)
	binary.BigEndian.PutUint32(sttsBody[12:16], spf)
	stts := box("stts", sttsBody)

	mdhdBody := make([]byte, 24)
	binary.BigEndian.PutUint32(mdhdBody[12:16], rate)
	binary.BigEndian.PutUint32(mdhdBody[16:20], spf)
	mdhd := box("mdhd", mdhdBody)

	stbl := box("stbl", bytes.Join([][]byte{stsd, stts, stsz, stsc, stco}, nil))
	minf := box("minf", stbl)
	hdlr := box("hdlr", append([]byte{0, 0, 0, 0, 0, 0, 0, 0}, append([]byte("soun"), make([]byte, 12)...)...))
	mdia := box("mdia", bytes.Join([][]byte{mdhd, hdlr, minf}, nil))
	tkhd := box("tkhd", make([]byte, 84))
	trak := box("trak", bytes.Join([][]byte{tkhd, mdia}, nil))
	mvhdBody := make([]byte, 100)
	binary.BigEndian.PutUint32(mvhdBody[12:16], rate)
	binary.BigEndian.PutUint32(mvhdBody[16:20], spf)
	mvhd := box("mvhd", mvhdBody)
	moov := box("moov", bytes.Join([][]byte{mvhd, trak}, nil))
	out := bytes.Join([][]byte{ftyp, mdat, moov}, nil)

	// Self-verify fixture validity against amcore-hiro-go/mp4.
	err := ammp4.VerifyMP4Layout(context.Background(), bytes.NewReader(out), int64(len(out)))
	if corruptTail && err == nil {
		t.Fatal("fixture bug: corrupt ALAC MP4 unexpectedly passed VerifyMP4Layout")
	}
	if !corruptTail && err != nil {
		t.Fatalf("fixture bug: clean ALAC MP4 failed VerifyMP4Layout: %v", err)
	}
	return out
}

// TestExecHookJSONLProgressAndVerifiedRepair_Acceptance is the public ATDD
// end-to-end acceptance test for bidirectional jsonl_v1 exec hooks:
//   - streaming in-memory progress exposed via /api/v1/hooks active_runs (never persisted to DB)
//   - verified file_updates (reprobe + alac_damage:"clear") updating both files and run_items
//   - hook_succeeded summary and hook_notice events persisted for the job activity log
//   - HTTP API exec read-only boundary preserved (409 hook_read_only)
func TestExecHookJSONLProgressAndVerifiedRepair_Acceptance(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh helper script")
	}
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	deps := fillDeps(t, Deps{})

	// Prepare clean & damaged ALAC fixtures on disk.
	cleanBytes := makeAcceptanceALACMP4(t, false)
	damagedBytes := makeAcceptanceALACMP4(t, true)
	cleanSrc := filepath.Join(root, "clean_source.m4a")
	track1Path := filepath.Join(root, "01. Track One.m4a")
	track2Path := filepath.Join(root, "02. Track Two.m4a")
	if err := os.WriteFile(cleanSrc, cleanBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(track1Path, damagedBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(track2Path, damagedBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	readyFile := filepath.Join(root, "hook.ready")
	proceedFile := filepath.Join(root, "hook.proceed")
	scriptPath := filepath.Join(root, "repair_hook.sh")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
printf '{"type":"progress","current":1,"total":2,"message":"checking track 1"}\n'
touch %q
i=0
while [ ! -f %q ] && [ "$i" -lt 200 ]; do
  sleep 0.02
  i=$((i+1))
done
cp %q %q
printf '{"type":"result","summary":"1 repaired, 1 skipped","file_updates":[{"item_id":"item_1","reprobe":true,"alac_damage":"clear"}],"notices":[{"level":"info","item_id":"item_2","message":"skipped 24/48: -0.20 dB TPDF diff"}]}\n'
`, readyFile, proceedFile, cleanSrc, track1Path)
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	hooksYAML := fmt.Sprintf(`
enabled: true
entries:
  - name: "alac-repair"
    type: "exec"
    protocol: "jsonl_v1"
    events: ["job_finished"]
    timeout_seconds: 30
    command: %q
`, scriptPath)
	cfg, err := hooks.ParseConfig([]byte(hooksYAML))
	if err != nil {
		t.Fatalf("LoadBytes(jsonl_v1) failed: %v", err)
	}

	d := hooks.NewDispatcher(cfg, deps.Manager.Event, quietLogger)
	ed := hooks.NewEditor(testDBHooksStore{s: deps.Store}, cfg.Entries, d)
	deps.Hooks = ed
	deps.Manager.SetHooks(d)
	h := newServer(t, deps).Routes()

	// Seed an album record with two completed ALAC items marked damaged.
	now := time.Now().UTC().Truncate(time.Second)
	dmg := &domain.ALACDamage{
		PatchedPackets:      1,
		DamagedEscapeFrames: 1,
		FrameIndices:        []int{1},
		SamplesPerFrame:     4096,
	}
	if _, err := deps.Store.AddAlbum(ctx, db.AlbumAdd{
		ID:      "alb_1",
		SongIDs: []string{"song_1", "song_2"},
		Source:  domain.SourceManual,
		Now:     now,
	}); err != nil {
		t.Fatalf("AddAlbum: %v", err)
	}
	job := domain.Job{
		ID:             "job_jsonl_1",
		Input:          "https://music.apple.com/jp/album/1",
		Type:           "album",
		Storefront:     "jp",
		Title:          "Test Album",
		Status:         domain.JobCompleted,
		TotalItems:     2,
		CompletedItems: 2,
		ResourceKind:   domain.ResourceAlbum,
		ResourceID:     "alb_1",
		CreatedAt:      now,
		UpdatedAt:      now,
		FinishedAt:     &now,
	}
	if err := deps.Store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	items := []domain.JobItem{
		{
			ID:         "item_1",
			JobID:      job.ID,
			Index:      1,
			AdamID:     "song_1",
			Title:      "Track One",
			Status:     domain.ItemCompleted,
			Codec:      "alac",
			BitDepth:   16,
			SampleRate: 44100,
			FileSize:   123, // intentionally stale to verify reprobe updates size
			OutputPath: track1Path,
			Slot:       domain.SlotMain,
			OwnerKind:  domain.ResourceAlbum,
			OwnerID:    "alb_1",
			ALACDamage: dmg.Clone(),
		},
		{
			ID:         "item_2",
			JobID:      job.ID,
			Index:      2,
			AdamID:     "song_2",
			Title:      "Track Two",
			Status:     domain.ItemCompleted,
			Codec:      "alac",
			BitDepth:   16,
			SampleRate: 44100,
			FileSize:   int64(len(damagedBytes)),
			OutputPath: track2Path,
			Slot:       domain.SlotMain,
			OwnerKind:  domain.ResourceAlbum,
			OwnerID:    "alb_1",
			ALACDamage: dmg.Clone(),
		},
	}
	if err := deps.Store.CreateItems(ctx, items); err != nil {
		t.Fatalf("CreateItems: %v", err)
	}
	for _, it := range items {
		key := domain.FileKey{OwnerKind: it.OwnerKind, OwnerID: it.OwnerID, SongID: it.AdamID, Slot: it.Slot}
		if err := deps.Store.MarkFileDone(ctx, key, db.FileOutcome{
			Codec:      it.Codec,
			BitDepth:   it.BitDepth,
			SampleRate: it.SampleRate,
			FileSize:   it.FileSize,
			Path:       it.OutputPath,
			ALACDamage: it.ALACDamage,
			Now:        now,
		}); err != nil {
			t.Fatalf("MarkFileDone(%s): %v", it.ID, err)
		}
	}

	// Dispatch job_finished to launch the jsonl_v1 exec hook.
	d.DispatchRun("job_finished", job, items, hooks.RunContext{
		Resource: &hooks.ResourcePayload{Kind: "album", ID: "alb_1", Name: "Test Album"},
	})

	// 1. Wait for hook to emit first progress line and pause.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(readyFile); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Stat(readyFile); err != nil {
		t.Fatal("hook did not reach progress checkpoint")
	}

	// Verify GET /api/v1/hooks reports the live active_runs progress.
	var sawActive bool
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rec := requestJSON(t, h, http.MethodGet, "/api/v1/hooks", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/hooks = %d: %s", rec.Code, rec.Body.String())
		}
		var listing struct {
			ActiveRuns []struct {
				Hook    string `json:"hook"`
				JobID   string `json:"job_id"`
				Current int    `json:"current"`
				Total   int    `json:"total"`
				Message string `json:"message"`
			} `json:"active_runs"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
			t.Fatalf("unmarshal hooks listing: %v", err)
		}
		for _, r := range listing.ActiveRuns {
			if r.Hook == "alac-repair" && r.JobID == job.ID && r.Current == 1 && r.Total == 2 && r.Message == "checking track 1" {
				sawActive = true
				break
			}
		}
		if sawActive {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !sawActive {
		rec := requestJSON(t, h, http.MethodGet, "/api/v1/hooks", "")
		t.Fatalf("GET /api/v1/hooks did not expose live active_runs progress: %s", rec.Body.String())
	}

	// Verify progress lines were NOT persisted into SQLite events.
	evsDuring, err := deps.Store.ListEventsAfterLimit(ctx, job.ID, 0, 200)
	if err != nil {
		t.Fatalf("ListEvents during run: %v", err)
	}
	for _, ev := range evsDuring {
		if strings.Contains(ev.Message, "checking track 1") || string(ev.Type) == "hook_progress" {
			t.Fatalf("transient hook progress unexpectedly persisted to SQLite: %+v", ev)
		}
	}

	// 2. Release hook to repair track 1 and emit final result.
	if err := os.WriteFile(proceedFile, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancelWait := context.WithTimeout(ctx, 5*time.Second)
	defer cancelWait()
	if err := d.Wait(waitCtx); err != nil {
		t.Fatalf("dispatcher Wait: %v", err)
	}

	// 3. Verify active_runs cleared after completion.
	recHooks := requestJSON(t, h, http.MethodGet, "/api/v1/hooks", "")
	var afterListing struct {
		ActiveRuns []any `json:"active_runs"`
	}
	_ = json.Unmarshal(recHooks.Body.Bytes(), &afterListing)
	if len(afterListing.ActiveRuns) != 0 {
		t.Fatalf("active_runs not cleared after hook completion: %s", recHooks.Body.String())
	}

	// 4. Verify hook_succeeded summary and hook_notice persisted in job events.
	evs, err := deps.Store.ListEventsAfterLimit(ctx, job.ID, 0, 200)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var sawSummary, sawNotice bool
	for _, ev := range evs {
		if ev.Type == domain.EventHookSucceeded && strings.Contains(ev.Message, "1 repaired, 1 skipped") {
			sawSummary = true
		}
		if string(ev.Type) == "hook_notice" && ev.ItemID == "item_2" && strings.Contains(ev.Message, "skipped 24/48: -0.20 dB TPDF diff") {
			sawNotice = true
		}
	}
	if !sawSummary {
		t.Fatalf("hook_succeeded summary missing from job events: %+v", evs)
	}
	if !sawNotice {
		t.Fatalf("hook_notice for item_2 missing from job events: %+v", evs)
	}

	// 5. Verify item_1 alac_damage cleared + file_size reprobed in BOTH API/run_items and files table,
	// while item_2 remains damaged.
	recJob := requestJSON(t, h, http.MethodGet, "/api/v1/downloads/"+job.ID, "")
	if recJob.Code != http.StatusOK {
		t.Fatalf("GET /downloads/%s = %d: %s", job.ID, recJob.Code, recJob.Body.String())
	}
	var detail struct {
		Items []struct {
			ID         string             `json:"id"`
			FileSize   int64              `json:"file_size"`
			ALACDamage *domain.ALACDamage `json:"alac_damage"`
		} `json:"items"`
	}
	if err := json.Unmarshal(recJob.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal job detail: %v", err)
	}
	for _, it := range detail.Items {
		switch it.ID {
		case "item_1":
			if it.ALACDamage != nil {
				t.Fatalf("item_1 alac_damage was not cleared: %+v", it.ALACDamage)
			}
			if it.FileSize != int64(len(cleanBytes)) {
				t.Fatalf("item_1 file_size = %d, want reprobed %d", it.FileSize, len(cleanBytes))
			}
		case "item_2":
			if it.ALACDamage == nil {
				t.Fatal("item_2 alac_damage was unexpectedly cleared")
			}
		}
	}
	f1, err := deps.Store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb_1", SongID: "song_1", Slot: domain.SlotMain})
	if err != nil {
		t.Fatalf("GetFile(song_1): %v", err)
	}
	if f1.ALACDamage != nil {
		t.Fatalf("files table alac_damage for song_1 not cleared: %+v", f1.ALACDamage)
	}
	if f1.FileSize != int64(len(cleanBytes)) {
		t.Fatalf("files table file_size = %d, want reprobed %d", f1.FileSize, len(cleanBytes))
	}

	// 6. Verify HTTP API remains strictly read-only for exec hooks (security boundary).
	putExec := requestJSON(t, h, http.MethodPut, "/api/v1/hooks/alac-repair", `{"events":["job_finished"],"url":"https://example.com"}`)
	if putExec.Code != http.StatusConflict {
		t.Fatalf("PUT exec hook via HTTP API status = %d, want 409 hook_read_only (%s)", putExec.Code, putExec.Body.String())
	}
}
