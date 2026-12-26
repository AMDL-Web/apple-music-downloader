package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"amdl/internal/alacrepair"
	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"strings"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func TestFinalizeTrackOutputRemoteExactRepairAndFLACAndConcealFallback(t *testing.T) {
	t.Parallel()

	const frameLen = 4096
	pcm0 := synthFLACTestPCM(frameLen, 2, 16)
	pcm1 := synthFLACTestPCM(frameLen, 2, 16)
	pcm2 := synthFLACTestPCM(frameLen, 2, 16)
	fullL := make([]int32, 0, frameLen*3)
	fullR := make([]int32, 0, frameLen*3)
	for _, p := range [][][]int32{pcm0, pcm1, pcm2} {
		fullL = append(fullL, p[0]...)
		fullR = append(fullR, p[1]...)
	}

	buildDamagedBytes := func() []byte {
		p0 := buildCleanEscapeALACPacket16(frameLen, pcm0)
		p1 := buildCleanEscapeALACPacket16(frameLen, pcm1)
		copy(p1[len(p1)-4:], []byte{0x10, 0x40, 0x01, 0x00})
		p2 := buildCleanEscapeALACPacket16(frameLen, pcm2)
		return buildMinimalSingleTrackALACMP4(frameLen, 16, 2, 44100, [][]byte{p0, p1, p2})
	}

	var mode string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChallengeNonce string `json:"challenge_nonce"`
			Frames         []struct {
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
		if mode == "mismatch" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"protocol_version": "v2",
				"request_id":       "req-mm",
				"status":           "master_mismatch",
				"reason":           "pcm_master_mismatch",
			})
			return
		}
		if mode == "http503" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"protocol_version": "v2",
				"request_id":       "req-503",
				"status":           "error",
				"reason":           "upstream_unavailable",
				"error":            "reference service temporarily unavailable",
			})
			return
		}
		nonce, _ := hex.DecodeString(req.ChallengeNonce)
		f := req.Frames[0]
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
			binary.LittleEndian.PutUint32(le4[:], uint32(fullL[s]))
			h.Write(le4[:])
			binary.LittleEndian.PutUint32(le4[:], uint32(fullR[s]))
			h.Write(le4[:])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"protocol_version": "v2",
			"request_id":       "req-ok",
			"status":           "matched",
			"patches": []map[string]any{{
				"pkt0":          f.Pkt0,
				"target_sample": f.TargetSample,
				"l":             fullL[f.TargetSample],
				"r":             fullR[f.TargetSample],
				"proof_sha256":  hex.EncodeToString(h.Sum(nil)),
			}},
		})
	}))
	defer srv.Close()

	song := applemusic.Song{
		ID:         "12345",
		ISRC:       "JPPO02501922",
		Name:       "Fragile Violet",
		ArtistName: "Artist",
		AlbumName:  "Album",
	}

	// Case 1: Remote matched + lossless_format=flac -> clears ALACDamage, omits
	// ALACBROKEN, and exits progressive FLAC shortcut.
	mode = "match"
	dir1 := t.TempDir()
	cfg1 := config.Default()
	cfg1.Download.DownloadsDir = dir1
	cfg1.Download.TempDir = dir1
	cfg1.Download.EmbedCover = false
	cfg1.Download.EmbedLyrics = false
	cfg1.Download.CheckIntegrity = true
	cfg1.Download.LosslessFormat = config.LosslessFormatFLAC
	cfg1.Download.ALACEscapeRepair = config.ALACEscapeRepairEndOnly
	cfg1.Download.ALACRepairRemoteEnabled = true
	cfg1.Download.ALACRepairRemoteURL = "https://repair.example.com"

	client1, err := alacrepair.NewClient(alacrepair.Config{
		Endpoint:          srv.URL,
		HTTPClient:        srv.Client(),
		SkipURLValidation: true,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	d1 := &Downloader{cfg: cfg1, mp4: newMP4Processor(cfg1), alacRepairClient: client1}
	backend1 := realMedia{d: d1}
	if backend1.wantProgressiveFLAC("alac") {
		t.Fatal("wantProgressiveFLAC(alac) must be false when remote ALAC repair is active")
	}

	staged1 := filepath.Join(dir1, "staged.m4a")
	if err := os.WriteFile(staged1, buildDamagedBytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	outFLAC := filepath.Join(dir1, "out.flac")
	item1 := &domain.JobItem{ID: "i1", AdamID: song.ID, BitDepth: 16, SampleRate: 44100}
	err = d1.finalizeTrackOutput(context.Background(), backend1, trackOutput{
		job:      domain.Job{ID: "j1"},
		item:     item1,
		reporter: &recordingReporter{},
		song:     song,
		codec:    "alac",
		quality:  "16-bit/44.1 kHz",
		staged: stagedFile{
			path:       staged1,
			codec:      "alac",
			bitDepth:   16,
			sampleRate: 44100,
			inlineCheck: &inlineAudioCheck{
				codec:       "alac",
				verified:    true,
				sampleCount: 3,
				alacDamage: &domain.ALACDamage{
					DamagedEscapeFrames: 1,
					FrameIndices:        []int{2},
					TotalFrames:         3,
					EscapeFrames:        3,
					SamplesPerFrame:     frameLen,
				},
			},
		},
		outPath:         outFLAC,
		allowALACRepair: true,
		labels:          enhancedOutputLabels,
	}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {})
	if err != nil {
		t.Fatalf("finalizeTrackOutput(match->FLAC): %v", err)
	}
	if item1.ALACDamage.HasDamage() || !item1.ALACDamage.IsRemoteRepaired() {
		t.Fatalf("expected ALACDamage marked remote_repaired (default), got %+v", item1.ALACDamage)
	}
	if wantVia := client1.EndpointHost(); item1.ALACDamage.RepairedVia != wantVia {
		t.Fatalf("expected RepairedVia=%q, got %q", wantVia, item1.ALACDamage.RepairedVia)
	}
	fFLAC, szFLAC := mustOpenTestFile(t, outFLAC)
	defer func() { _ = fFLAC.Close() }()
	blocks, _, err := readFLACMetadataBlocks(fFLAC, szFLAC)
	if err != nil {
		t.Fatalf("readFLACMetadataBlocks: %v", err)
	}
	var alacRepairedVal string
	for _, b := range blocks {
		if b.typ != flacBlockVorbisComment {
			continue
		}
		raw := make([]byte, b.payloadLen)
		if _, err := fFLAC.ReadAt(raw, b.payloadOff); err != nil {
			t.Fatal(err)
		}
		_, tags, err := parseVorbisCommentPayload(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, kv := range tags {
			if strings.EqualFold(kv.Key, "ALACBROKEN") {
				t.Fatalf("repaired FLAC unexpectedly wrote %s=%q", kv.Key, kv.Value)
			}
			if strings.EqualFold(kv.Key, "ALACREPAIRED") && kv.Value != "" {
				alacRepairedVal = kv.Value
			}
		}
	}
	if alacRepairedVal == "" {
		t.Fatal("expected ALACREPAIRED Vorbis comment under default mark=repaired")
	}
	if wantVia := "via=" + client1.EndpointHost(); !strings.Contains(alacRepairedVal, wantVia) {
		t.Fatalf("expected ALACREPAIRED %q to include %q", alacRepairedVal, wantVia)
	}

	// Case 1b: Remote matched + mark=clear + lossless_format=alac -> clears
	// ALACDamage completely and writes neither AlacBroken nor AlacRepaired.
	dir1b := t.TempDir()
	cfg1b := config.Default()
	cfg1b.Download.DownloadsDir = dir1b
	cfg1b.Download.TempDir = dir1b
	cfg1b.Download.EmbedCover = false
	cfg1b.Download.EmbedLyrics = false
	cfg1b.Download.CheckIntegrity = true
	cfg1b.Download.LosslessFormat = config.LosslessFormatALAC
	cfg1b.Download.ALACEscapeRepair = config.ALACEscapeRepairConceal
	cfg1b.Download.ALACRepairRemoteEnabled = true
	cfg1b.Download.ALACRepairRemoteURL = "https://repair.example.com"
	cfg1b.Download.ALACRepairRemoteMark = config.ALACRepairRemoteMarkClear

	d1b := &Downloader{cfg: cfg1b, mp4: newMP4Processor(cfg1b), alacRepairClient: client1}
	backend1b := realMedia{d: d1b}
	staged1b := filepath.Join(dir1b, "staged1b.m4a")
	if err := os.WriteFile(staged1b, buildDamagedBytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	outClearM4A := filepath.Join(dir1b, "out-clear.m4a")
	item1b := &domain.JobItem{ID: "i1b", AdamID: song.ID, BitDepth: 16, SampleRate: 44100}
	err = d1b.finalizeTrackOutput(context.Background(), backend1b, trackOutput{
		job:      domain.Job{ID: "j1b"},
		item:     item1b,
		reporter: &recordingReporter{},
		song:     song,
		codec:    "alac",
		quality:  "16-bit/44.1 kHz",
		staged: stagedFile{
			path:       staged1b,
			codec:      "alac",
			bitDepth:   16,
			sampleRate: 44100,
			inlineCheck: &inlineAudioCheck{
				codec:       "alac",
				verified:    true,
				sampleCount: 3,
				alacDamage: &domain.ALACDamage{
					DamagedEscapeFrames: 1,
					FrameIndices:        []int{2},
					TotalFrames:         3,
					EscapeFrames:        3,
					SamplesPerFrame:     frameLen,
				},
			},
		},
		outPath:         outClearM4A,
		allowALACRepair: true,
		labels:          enhancedOutputLabels,
	}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {})
	if err != nil {
		t.Fatalf("finalizeTrackOutput(match->clear M4A): %v", err)
	}
	if item1b.ALACDamage != nil {
		t.Fatalf("expected nil ALACDamage under mark=clear, got %+v", item1b.ALACDamage)
	}
	clearRaw, err := os.ReadFile(outClearM4A)
	if err != nil {
		t.Fatalf("ReadFile(out-clear.m4a): %v", err)
	}
	clearTags, err := ammp4.ReadTags(bytes.NewReader(clearRaw), int64(len(clearRaw)))
	if err != nil {
		t.Fatalf("ReadTags(out-clear.m4a): %v", err)
	}
	if clearTags.Custom["AlacBroken"] != "" || clearTags.Custom["AlacRepaired"] != "" {
		t.Fatalf("expected neither AlacBroken nor AlacRepaired under mark=clear, got %+v", clearTags.Custom)
	}

	// Case 2: Remote master_mismatch + local fallback conceal -> falls back
	// cleanly to deferred VAR concealment without failing the download.
	mode = "mismatch"
	dir2 := t.TempDir()
	cfg2 := config.Default()
	cfg2.Download.DownloadsDir = dir2
	cfg2.Download.TempDir = dir2
	cfg2.Download.EmbedCover = false
	cfg2.Download.EmbedLyrics = false
	cfg2.Download.CheckIntegrity = true
	cfg2.Download.LosslessFormat = config.LosslessFormatALAC
	cfg2.Download.ALACEscapeRepair = config.ALACEscapeRepairConceal
	cfg2.Download.ALACRepairRemoteEnabled = true
	cfg2.Download.ALACRepairRemoteURL = "https://repair.example.com"

	d2 := &Downloader{cfg: cfg2, mp4: newMP4Processor(cfg2), alacRepairClient: client1}
	backend2 := realMedia{d: d2}
	staged2 := filepath.Join(dir2, "staged2.m4a")
	if err := os.WriteFile(staged2, buildDamagedBytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	outM4A := filepath.Join(dir2, "out.m4a")
	item2 := &domain.JobItem{ID: "i2", AdamID: song.ID, BitDepth: 16, SampleRate: 44100}
	rep2 := &recordingReporter{}
	var seenRepairingStage bool
	err = d2.finalizeTrackOutput(context.Background(), backend2, trackOutput{
		job:      domain.Job{ID: "j2"},
		item:     item2,
		reporter: rep2,
		song:     song,
		codec:    "alac",
		quality:  "16-bit/44.1 kHz",
		staged: stagedFile{
			path:       staged2,
			codec:      "alac",
			bitDepth:   16,
			sampleRate: 44100,
			inlineCheck: &inlineAudioCheck{
				codec:       "alac",
				verified:    true,
				sampleCount: 3,
				alacDamage: &domain.ALACDamage{
					DamagedEscapeFrames: 1,
					FrameIndices:        []int{2},
					TotalFrames:         3,
					EscapeFrames:        3,
					SamplesPerFrame:     frameLen,
				},
			},
		},
		outPath:         outM4A,
		allowALACRepair: true,
		labels:          enhancedOutputLabels,
	}, func(st domain.ItemStatus, msg string, _ func(*domain.ItemProgress)) {
		if st == domain.ItemSaving && msg == "repairing ALAC" {
			seenRepairingStage = true
		}
	})
	if err != nil {
		t.Fatalf("finalizeTrackOutput(mismatch->conceal fallback): %v", err)
	}
	if !seenRepairingStage {
		t.Fatal("expected ItemSaving 'repairing ALAC' stage before remote ALAC request")
	}
	if !item2.ALACDamage.HasDamage() || !item2.ALACDamage.Concealed {
		t.Fatalf("expected deferred conceal fallback recorded, got %+v", item2.ALACDamage)
	}
	var stages2 []string
	for _, ev := range eventsOfType(rep2, domain.EventALACRepaired) {
		var p struct {
			RemoteStage string `json:"remote_stage"`
		}
		_ = json.Unmarshal(ev.Payload, &p)
		stages2 = append(stages2, p.RemoteStage)
	}
	if len(stages2) != 3 || stages2[0] != "attempting" || stages2[1] != "no_match" || stages2[2] != "" {
		t.Fatalf("mismatch EventALACRepaired stages = %v, want [attempting no_match '']", stages2)
	}

	// Case 3: Remote HTTP 503 failure emits attempting -> failed (with error)
	// before local fallback damage record.
	mode = "http503"
	dir3 := t.TempDir()
	staged3 := filepath.Join(dir3, "staged3.m4a")
	if err := os.WriteFile(staged3, buildDamagedBytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	outM4A3 := filepath.Join(dir3, "out3.m4a")
	item3 := &domain.JobItem{ID: "i3", AdamID: song.ID, BitDepth: 16, SampleRate: 44100}
	rep3 := &recordingReporter{}
	err = d2.finalizeTrackOutput(context.Background(), backend2, trackOutput{
		job:      domain.Job{ID: "j3"},
		item:     item3,
		reporter: rep3,
		song:     song,
		codec:    "alac",
		quality:  "16-bit/44.1 kHz",
		staged: stagedFile{
			path:       staged3,
			codec:      "alac",
			bitDepth:   16,
			sampleRate: 44100,
			inlineCheck: &inlineAudioCheck{
				codec:       "alac",
				verified:    true,
				sampleCount: 3,
				alacDamage: &domain.ALACDamage{
					DamagedEscapeFrames: 1,
					FrameIndices:        []int{2},
					TotalFrames:         3,
					EscapeFrames:        3,
					SamplesPerFrame:     frameLen,
				},
			},
		},
		outPath:         outM4A3,
		allowALACRepair: true,
		labels:          enhancedOutputLabels,
	}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {})
	if err != nil {
		t.Fatalf("finalizeTrackOutput(http503->fallback): %v", err)
	}
	var sawAttempt3, sawFailed503 bool
	for _, ev := range eventsOfType(rep3, domain.EventALACRepaired) {
		var p struct {
			RemoteStage string `json:"remote_stage"`
			Error       string `json:"error"`
		}
		_ = json.Unmarshal(ev.Payload, &p)
		if p.RemoteStage == "attempting" {
			sawAttempt3 = true
		}
		if p.RemoteStage == "failed" && strings.Contains(p.Error, "503") {
			sawFailed503 = true
		}
	}
	if !sawAttempt3 || !sawFailed503 {
		t.Fatalf("http503 events missing attempting=%v or failed(503)=%v", sawAttempt3, sawFailed503)
	}
}
