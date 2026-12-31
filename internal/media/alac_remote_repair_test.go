package media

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

	"amdl/internal/alacrepair"
	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/wrapper"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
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
	if !backend1.wantProgressiveFLAC("alac") {
		t.Fatal("wantProgressiveFLAC(alac) must stay true for optimistic progressive FLAC when remote ALAC repair is active")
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

type stageSpyMedia struct {
	realMedia
	stagedExts *[]string
}

func (s stageSpyMedia) stage(em encryptedMedia) (stagedFile, func(), error) {
	st, cleanup, err := s.realMedia.stage(em)
	if err == nil && s.stagedExts != nil {
		*s.stagedExts = append(*s.stagedExts, filepath.Ext(st.path))
	}
	return st, cleanup, err
}

func buildFragmentedALACFromPackets(t *testing.T, frameLen uint32, sampleBits uint8, sampleRate uint32, packets [][]byte) []byte {
	t.Helper()
	initSeg := mp4ff.CreateEmptyInit()
	trak := initSeg.AddEmptyTrack(sampleRate, "audio", "und")
	entry := mp4ff.CreateAudioSampleEntryBox("alac", 2, uint16(sampleBits), uint16(sampleRate), nil)
	cookie := make([]byte, 28)
	binary.BigEndian.PutUint32(cookie[4:8], frameLen)
	cookie[9] = sampleBits
	cookie[10] = 40
	cookie[11] = 10
	cookie[12] = 14
	cookie[13] = 2
	binary.BigEndian.PutUint32(cookie[24:28], sampleRate)
	alacAtom := mp4Box("alac", cookie)
	unknownALAC, err := mp4ff.DecodeBox(0, bytes.NewReader(alacAtom))
	if err != nil {
		t.Fatalf("DecodeBox(alac): %v", err)
	}
	entry.AddChild(unknownALAC)
	trak.Mdia.Minf.Stbl.Stsd.AddChild(entry)

	var buf bytes.Buffer
	if err := initSeg.Encode(&buf); err != nil {
		t.Fatalf("encode init: %v", err)
	}
	frag, err := mp4ff.CreateFragment(1, 1)
	if err != nil {
		t.Fatalf("CreateFragment: %v", err)
	}
	frag.Moof.Traf.Tfdt = mp4ff.CreateTfdt(0)
	for _, pkt := range packets {
		frag.AddFullSample(mp4ff.FullSample{
			Sample: mp4ff.Sample{Flags: 0, Dur: frameLen, Size: uint32(len(pkt))},
			Data:   pkt,
		})
	}
	if err := frag.Encode(&buf); err != nil {
		t.Fatalf("encode fragment: %v", err)
	}
	return buf.Bytes()
}

func readALACRemoteFLACTags(t *testing.T, flacPath string) map[string]string {
	t.Helper()
	f, sz := mustOpenTestFile(t, flacPath)
	defer func() { _ = f.Close() }()
	blocks, _, err := readFLACMetadataBlocks(f, sz)
	if err != nil {
		t.Fatalf("readFLACMetadataBlocks: %v", err)
	}
	out := make(map[string]string)
	for _, b := range blocks {
		if b.typ != flacBlockVorbisComment {
			continue
		}
		raw := make([]byte, b.payloadLen)
		if _, err := f.ReadAt(raw, b.payloadOff); err != nil {
			t.Fatal(err)
		}
		_, tags, err := parseVorbisCommentPayload(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, kv := range tags {
			out[strings.ToUpper(kv.Key)] = kv.Value
		}
	}
	return out
}

func TestOptimisticProgressiveFLACWithRemoteRepair(t *testing.T) {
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
	wantInterleaved := make([]byte, frameLen*3*2*2)
	packInterleavedLE(wantInterleaved, [][]int32{fullL, fullR}, []int{0, 1}, frameLen*3, 2)

	key := []byte("0123456789abcdef")
	iv := []byte("fedcba9876543210")
	dec := newAESCBCSampleDecrypter(key, iv)

	cleanP0 := buildCleanEscapeALACPacket16(frameLen, pcm0)
	cleanP1 := buildCleanEscapeALACPacket16(frameLen, pcm1)
	cleanP2 := buildCleanEscapeALACPacket16(frameLen, pcm2)
	cleanEnc := encryptCBCSALAC(t, buildFragmentedALACFromPackets(t, frameLen, 16, 44100, [][]byte{cleanP0, cleanP1, cleanP2}), key, iv)

	dmgP1 := append([]byte(nil), cleanP1...)
	copy(dmgP1[len(dmgP1)-4:], []byte{0x10, 0x40, 0x01, 0x00})
	damagedEnc := encryptCBCSALAC(t, buildFragmentedALACFromPackets(t, frameLen, 16, 44100, [][]byte{cleanP0, dmgP1, cleanP2}), key, iv)

	song := applemusic.Song{
		ID:               "778899",
		ISRC:             "JPPO02501922",
		Name:             "Optimistic Song",
		ArtistName:       "Artist",
		AlbumName:        "Album",
		DurationInMillis: 1000,
	}

	newServer := func(t *testing.T, mismatch bool) (*httptest.Server, *atomic.Int32) {
		t.Helper()
		var reqCount atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqCount.Add(1)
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
			if mismatch {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"protocol_version": "v2",
					"request_id":       "req-mm",
					"status":           "master_mismatch",
					"reason":           "pcm_master_mismatch",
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
		t.Cleanup(srv.Close)
		return srv, &reqCount
	}

	assertNoLeftoverFlatFiles := func(t *testing.T, dir string) {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "flat-") {
				t.Fatalf("leaked temp staging file %s", e.Name())
			}
		}
	}

	t.Run("clean-track-stays-direct-flac", func(t *testing.T) {
		t.Parallel()
		srv, reqCount := newServer(t, false)
		tmp := t.TempDir()
		rawPath := filepath.Join(tmp, "raw.ckpt")
		if err := os.WriteFile(rawPath, cleanEnc, 0o600); err != nil {
			t.Fatal(err)
		}
		outPath := filepath.Join(tmp, "clean.flac")

		cfg := config.Default()
		cfg.Download.TempDir = tmp
		cfg.Download.DownloadsDir = tmp
		cfg.Download.EmbedCover = false
		cfg.Download.EmbedLyrics = false
		cfg.Download.CheckIntegrity = true
		cfg.Download.LosslessFormat = config.LosslessFormatFLAC
		cfg.Download.ALACEscapeRepair = config.ALACEscapeRepairConceal
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		client, err := alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
		if err != nil {
			t.Fatal(err)
		}
		w := &fakeDownloaderWrapper{
			key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) { return dec, nil },
		}
		d := newTestDownloader(&Downloader{cfg: cfg, mp4: newMP4Processor(cfg), wrapper: w})
		d.alacRepairClient = client
		var stagedExts []string
		backend := stageSpyMedia{realMedia: realMedia{d: d}, stagedExts: &stagedExts}

		item := &domain.JobItem{ID: "i-clean", AdamID: song.ID, Codec: "alac", BitDepth: 16, SampleRate: 44100}
		err = d.downloadEnhancedCodecWithBackend(
			context.Background(), backend, domain.Job{ID: "j1"}, item, song, "alac", nil, outPath,
			selectedDownloadMedia{
				info:   selectedMediaInfo{Keys: []string{"skd://k"}, BitDepth: 16, SampleRate: 44100},
				songID: song.ID,
				encryptedMedia: encryptedMedia{
					codec:   "alac",
					rawPath: rawPath,
					size:    int64(len(cleanEnc)),
				},
			},
			nil, &recordingReporter{}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
		)
		if err != nil {
			t.Fatalf("downloadEnhancedCodecWithBackend(clean): %v", err)
		}
		if len(stagedExts) != 1 || stagedExts[0] != ".flac" {
			t.Fatalf("stagedExts = %v, want single direct [.flac]", stagedExts)
		}
		if got := reqCount.Load(); got != 0 {
			t.Fatalf("remote repair server received %d requests on clean track, want 0", got)
		}
		if item.ALACDamage != nil {
			t.Fatalf("clean track item.ALACDamage = %+v, want nil", item.ALACDamage)
		}
		tags := readALACRemoteFLACTags(t, outPath)
		if tags["ALACBROKEN"] != "" || tags["ALACREPAIRED"] != "" {
			t.Fatalf("clean track wrote unexpected ALAC repair tags: %+v", tags)
		}
		f, err := os.Open(outPath)
		if err != nil {
			t.Fatal(err)
		}
		gotPCM, _, err := flacpcm.DecodeInterleaved(f)
		_ = f.Close()
		if err != nil {
			t.Fatalf("DecodeInterleaved(clean): %v", err)
		}
		if !bytes.Equal(gotPCM, wantInterleaved) {
			t.Fatal("clean optimistic FLAC PCM does not match source PCM")
		}
		assertNoLeftoverFlatFiles(t, tmp)
	})

	t.Run("damaged-escape-disk-fallback-remote-matched", func(t *testing.T) {
		t.Parallel()
		srv, reqCount := newServer(t, false)
		tmp := t.TempDir()
		rawPath := filepath.Join(tmp, "raw.ckpt")
		if err := os.WriteFile(rawPath, damagedEnc, 0o600); err != nil {
			t.Fatal(err)
		}
		outPath := filepath.Join(tmp, "repaired.flac")

		cfg := config.Default()
		cfg.Download.TempDir = tmp
		cfg.Download.DownloadsDir = tmp
		cfg.Download.EmbedCover = false
		cfg.Download.EmbedLyrics = false
		cfg.Download.CheckIntegrity = true
		cfg.Download.LosslessFormat = config.LosslessFormatFLAC
		cfg.Download.ALACEscapeRepair = config.ALACEscapeRepairConceal
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		client, err := alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
		if err != nil {
			t.Fatal(err)
		}
		w := &fakeDownloaderWrapper{
			key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) { return dec, nil },
		}
		d := newTestDownloader(&Downloader{cfg: cfg, mp4: newMP4Processor(cfg), wrapper: w})
		d.alacRepairClient = client
		var stagedExts []string
		backend := stageSpyMedia{realMedia: realMedia{d: d}, stagedExts: &stagedExts}

		item := &domain.JobItem{ID: "i-dmg", AdamID: song.ID, Codec: "alac", BitDepth: 16, SampleRate: 44100}
		err = d.downloadEnhancedCodecWithBackend(
			context.Background(), backend, domain.Job{ID: "j2"}, item, song, "alac", nil, outPath,
			selectedDownloadMedia{
				info:   selectedMediaInfo{Keys: []string{"skd://k"}, BitDepth: 16, SampleRate: 44100},
				songID: song.ID,
				encryptedMedia: encryptedMedia{
					codec:   "alac",
					rawPath: rawPath,
					size:    int64(len(damagedEnc)),
				},
			},
			nil, &recordingReporter{}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
		)
		if err != nil {
			t.Fatalf("downloadEnhancedCodecWithBackend(damaged disk fallback): %v", err)
		}
		if len(stagedExts) != 2 || stagedExts[0] != ".flac" || stagedExts[1] != ".m4a" {
			t.Fatalf("stagedExts = %v, want [.flac .m4a] fallback sequence", stagedExts)
		}
		if got := reqCount.Load(); got != 1 {
			t.Fatalf("remote repair server received %d requests, want 1", got)
		}
		if item.ALACDamage.HasDamage() || !item.ALACDamage.IsRemoteRepaired() {
			t.Fatalf("expected remote_repaired ALACDamage, got %+v", item.ALACDamage)
		}
		tags := readALACRemoteFLACTags(t, outPath)
		if tags["ALACBROKEN"] != "" || tags["ALACREPAIRED"] == "" {
			t.Fatalf("expected ALACREPAIRED without ALACBROKEN, got %+v", tags)
		}
		f, err := os.Open(outPath)
		if err != nil {
			t.Fatal(err)
		}
		gotPCM, _, err := flacpcm.DecodeInterleaved(f)
		_ = f.Close()
		if err != nil {
			t.Fatalf("DecodeInterleaved(repaired): %v", err)
		}
		if !bytes.Equal(gotPCM, wantInterleaved) {
			t.Fatal("remote-repaired fallback FLAC PCM does not match bit-exact original PCM")
		}
		assertNoLeftoverFlatFiles(t, tmp)
	})

	t.Run("damaged-escape-live-decrypt-fallback-conceal", func(t *testing.T) {
		t.Parallel()
		srv, reqCount := newServer(t, true) // master_mismatch -> deferred local conceal
		tmp := t.TempDir()
		rawPath := filepath.Join(tmp, "raw.ckpt")
		if err := os.WriteFile(rawPath, damagedEnc, 0o600); err != nil {
			t.Fatal(err)
		}
		outPath := filepath.Join(tmp, "concealed.flac")

		cfg := config.Default()
		cfg.Download.TempDir = tmp
		cfg.Download.DownloadsDir = tmp
		cfg.Download.EmbedCover = false
		cfg.Download.EmbedLyrics = false
		cfg.Download.CheckIntegrity = true
		cfg.Download.LosslessFormat = config.LosslessFormatFLAC
		cfg.Download.ALACEscapeRepair = config.ALACEscapeRepairConceal
		cfg.Download.ALACRepairRemoteEnabled = true
		cfg.Download.ALACRepairRemoteURL = "https://repair.example.com"

		client, err := alacrepair.NewClient(alacrepair.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), SkipURLValidation: true})
		if err != nil {
			t.Fatal(err)
		}
		w := &fakeDownloaderWrapper{
			key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) { return dec, nil },
		}
		d := newTestDownloader(&Downloader{cfg: cfg, mp4: newMP4Processor(cfg), wrapper: w})
		d.alacRepairClient = client
		var stagedExts []string
		backend := stageSpyMedia{realMedia: realMedia{d: d}, stagedExts: &stagedExts}

		stream := cdnhttp.NewCheckpointStream(rawPath, int64(len(damagedEnc)), int64(len(damagedEnc)))
		stream.MarkEOF()
		live := startLiveDecrypt(context.Background(), d, backend, "alac", song.ID, []string{"skd://k"}, headReserveSpec{}, closedKeyPrefetchCh, func() bool { return true }, stream)
		live.notifyDownloadDone()

		item := &domain.JobItem{ID: "i-live", AdamID: song.ID, Codec: "alac", BitDepth: 16, SampleRate: 44100}
		err = d.downloadEnhancedCodecWithBackend(
			context.Background(), backend, domain.Job{ID: "j3"}, item, song, "alac", nil, outPath,
			selectedDownloadMedia{
				info:   selectedMediaInfo{Keys: []string{"skd://k"}, BitDepth: 16, SampleRate: 44100},
				songID: song.ID,
				encryptedMedia: encryptedMedia{
					codec:   "alac",
					rawPath: rawPath,
					live:    live,
					size:    int64(len(damagedEnc)),
				},
			},
			nil, &recordingReporter{}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
		)
		if err != nil {
			t.Fatalf("downloadEnhancedCodecWithBackend(damaged live fallback): %v", err)
		}
		if len(stagedExts) != 2 || stagedExts[0] != ".flac" || stagedExts[1] != ".m4a" {
			t.Fatalf("stagedExts = %v, want [.flac .m4a] live-to-disk fallback sequence", stagedExts)
		}
		if got := reqCount.Load(); got != 1 {
			t.Fatalf("remote repair server received %d requests, want 1", got)
		}
		if !item.ALACDamage.HasDamage() || !item.ALACDamage.Concealed {
			t.Fatalf("expected deferred conceal fallback recorded, got %+v", item.ALACDamage)
		}
		tags := readALACRemoteFLACTags(t, outPath)
		if !strings.Contains(tags["ALACBROKEN"], "conceal") || tags["ALACREPAIRED"] != "" {
			t.Fatalf("expected ALACBROKEN with conceal and no ALACREPAIRED, got %+v", tags)
		}
		assertNoLeftoverFlatFiles(t, tmp)
	})
}

func TestFinalizeTrackOutputFailsOnFatalDeferredLocalALACRepair(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	const frameLen = 4096
	p0 := buildCleanEscapeALACPacket16(frameLen, synthFLACTestPCM(frameLen, 2, 16))
	p1 := buildCleanEscapeALACPacket16(frameLen, synthFLACTestPCM(frameLen, 2, 16))
	copy(p1[len(p1)-4:], []byte{0x10, 0x40, 0x01, 0x00}) // damaged escape tail
	p2 := buildCleanEscapeALACPacket16(frameLen, synthFLACTestPCM(frameLen, 2, 16))

	stagedPath := filepath.Join(tmp, "staged.m4a")
	if err := os.WriteFile(stagedPath, buildMinimalSingleTrackALACMP4(frameLen, 16, 2, 44100, [][]byte{p0, p1, p2}), 0o600); err != nil {
		t.Fatal(err)
	}
	// Make staged read-only so layout verification succeeds while deferred in-place conceal fails to open O_RDWR.
	if err := os.Chmod(stagedPath, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stagedPath, 0o600) })
	outPath := filepath.Join(tmp, "out.m4a")

	cfg := config.Default()
	cfg.Download.TempDir = tmp
	cfg.Download.DownloadsDir = tmp
	cfg.Download.EmbedCover = false
	cfg.Download.EmbedLyrics = false
	cfg.Download.CheckIntegrity = true
	cfg.Download.ALACEscapeRepair = config.ALACEscapeRepairConceal
	cfg.Download.ALACRepairRemoteEnabled = true
	// Invalid URL forces client init error -> deferred local conceal on read-only staged file.
	cfg.Download.ALACRepairRemoteURL = "http://[::1]:namedport"

	d := newTestDownloader(&Downloader{cfg: cfg, mp4: newMP4Processor(cfg)})
	item := &domain.JobItem{ID: "i-fatal", AdamID: "123", Codec: "alac", SampleRate: 44100}
	dmg := &domain.ALACDamage{DamagedEscapeFrames: 1, FrameIndices: []int{2}}

	err := d.finalizeTrackOutput(context.Background(), realMedia{d: d}, trackOutput{
		job:      domain.Job{ID: "j-fatal"},
		item:     item,
		reporter: &recordingReporter{},
		song:     applemusic.Song{ID: "123", Name: "Fatal Conceal"},
		codec:    "alac",
		outPath:  outPath,
		staged: stagedFile{
			path:       stagedPath,
			codec:      "alac",
			sampleRate: 44100,
			inlineCheck: &inlineAudioCheck{
				codec:       "alac",
				verified:    true,
				sampleCount: 3,
				alacDamage:  dmg,
			},
		},
	}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {})
	if !errors.Is(err, errALACLocalRepairFatal) {
		t.Fatalf("finalizeTrackOutput() err = %v, want errALACLocalRepairFatal", err)
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatalf("un-concealed output was unexpectedly published at %s", outPath)
	}
}

func TestFinalizeTrackOutputFailsOnPartialDeferredLocalALACConceal(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	const fullLen = 4096
	const shortLen = 1000
	p0 := buildCleanEscapeALACPacket16(fullLen, synthFLACTestPCM(fullLen, 2, 16))
	p1 := buildCleanEscapeALACPacket16(fullLen, synthFLACTestPCM(fullLen, 2, 16))
	copy(p1[len(p1)-4:], []byte{0x10, 0x40, 0x01, 0x00}) // concealable damaged escape
	p2 := buildCleanEscapeALACPacket16(fullLen, synthFLACTestPCM(fullLen, 2, 16))
	p3 := buildCleanEscapeALACPacket16(shortLen, synthFLACTestPCM(shortLen, 2, 16))
	copy(p3[len(p3)-4:], []byte{0x10, 0x40, 0x01, 0x00}) // non-concealable short tail damaged escape

	stagedPath := filepath.Join(tmp, "partial-staged.m4a")
	if err := os.WriteFile(stagedPath, buildMinimalSingleTrackALACMP4(fullLen, 16, 2, 44100, [][]byte{p0, p1, p2, p3}), 0o600); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(tmp, "partial-out.m4a")

	cfg := config.Default()
	cfg.Download.TempDir = tmp
	cfg.Download.DownloadsDir = tmp
	cfg.Download.EmbedCover = false
	cfg.Download.EmbedLyrics = false
	cfg.Download.CheckIntegrity = true
	cfg.Download.ALACEscapeRepair = config.ALACEscapeRepairConceal
	cfg.Download.ALACRepairRemoteEnabled = true
	cfg.Download.ALACRepairRemoteURL = "http://[::1]:namedport"

	d := newTestDownloader(&Downloader{cfg: cfg, mp4: newMP4Processor(cfg)})
	item := &domain.JobItem{ID: "i-partial", AdamID: "124", Codec: "alac", SampleRate: 44100}
	dmg := &domain.ALACDamage{DamagedEscapeFrames: 2, FrameIndices: []int{2, 4}}

	err := d.finalizeTrackOutput(context.Background(), realMedia{d: d}, trackOutput{
		job:      domain.Job{ID: "j-partial"},
		item:     item,
		reporter: &recordingReporter{},
		song:     applemusic.Song{ID: "124", Name: "Partial Conceal"},
		codec:    "alac",
		outPath:  outPath,
		staged: stagedFile{
			path:       stagedPath,
			codec:      "alac",
			sampleRate: 44100,
			inlineCheck: &inlineAudioCheck{
				codec:       "alac",
				verified:    true,
				sampleCount: 4,
				alacDamage:  dmg,
			},
		},
	}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {})
	if !errors.Is(err, errALACLocalRepairFatal) {
		t.Fatalf("finalizeTrackOutput(partial conceal) err = %v, want errALACLocalRepairFatal", err)
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatalf("partially concealed output was unexpectedly published at %s", outPath)
	}
}

type panicDecryptBackend struct {
	realMedia
}

func (panicDecryptBackend) decrypt(context.Context, decryptRequest, decryptHooks) error {
	panic("injected decrypt panic")
}

func TestDownloadEnhancedCodecCleansStagedOnDecryptPanic(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	rawPath := filepath.Join(tmp, "raw.ckpt")
	if err := os.WriteFile(rawPath, []byte("dummy"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Download.TempDir = tmp
	cfg.Download.DownloadsDir = tmp
	d := newTestDownloader(&Downloader{cfg: cfg, mp4: newMP4Processor(cfg)})
	backend := panicDecryptBackend{realMedia: realMedia{d: d}}
	item := &domain.JobItem{ID: "i-panic", AdamID: "125", Codec: "alac"}

	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		_ = d.downloadEnhancedCodecWithBackend(
			context.Background(), backend, domain.Job{ID: "j-panic"}, item,
			applemusic.Song{ID: "125", Name: "Panic"}, "alac", nil, filepath.Join(tmp, "out.m4a"),
			selectedDownloadMedia{
				info:   selectedMediaInfo{Keys: nil, BitDepth: 16, SampleRate: 44100},
				songID: "125",
				encryptedMedia: encryptedMedia{
					codec:   "alac",
					rawPath: rawPath,
					size:    5,
				},
			},
			nil, &recordingReporter{}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
		)
	}()
	if !panicked {
		t.Fatal("expected injected panic")
	}
	leftovers, err := filepath.Glob(filepath.Join(tmp, "flat-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("leftover staged flat files after decrypt panic: %v", leftovers)
	}
}
