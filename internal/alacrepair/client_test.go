package alacrepair

import (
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
	"testing"
	"time"

	"amdl/internal/buildinfo"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func TestValidateEndpointAllowsLocalhostHTTPAndRejectsMalformedURLs(t *testing.T) {
	t.Parallel()

	good := []string{
		"https://repair.example.com",
		"http://repair.example.com",
		"http://127.0.0.1:8080/v2",
		"http://[::1]:8080/v2",
		"http://localhost:8080",
		"http://10.0.0.1:8080",
		"https://192.168.1.10",
		"http://100.64.0.1:8080",
		"https://198.18.0.5",
		"http://svc.internal:8080",
	}
	for _, u := range good {
		if _, err := NewClient(Config{Endpoint: u}); err != nil {
			t.Errorf("NewClient(%q) failed: %v", u, err)
		}
	}

	bad := []string{
		"file:///etc/passwd",
		"ftp://repair.example.com",
		"https://user:pass@repair.example.com",
		"https://repair.example.com?foo=bar",
		"https://repair.example.com#frag",
		"https://localhost..",
		"https://repair.example.com:",
	}
	for _, u := range bad {
		if _, err := NewClient(Config{Endpoint: u}); err == nil {
			t.Errorf("NewClient(%q) succeeded, want validation error", u)
		}
	}

	// Default native client reaches a local HTTP server directly (without
	// SkipURLValidation or custom HTTPClient) and still blocks redirects.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"protocol_version":"v2","status":"ok"}`))
		case "/redir/v2/health":
			http.Redirect(w, r, "/v2/health", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := NewClient(Config{Endpoint: srv.URL})
	if err != nil {
		t.Fatalf("NewClient(%q): %v", srv.URL, err)
	}
	res, err := c.Probe(t.Context())
	if err != nil || res.ProtocolVersion != "v2" || res.Status != "ok" {
		t.Fatalf("Probe(localhost HTTP) = (%+v, %v), want v2 ok", res, err)
	}

	cRedir, err := NewClient(Config{Endpoint: srv.URL + "/redir"})
	if err != nil {
		t.Fatalf("NewClient(redir): %v", err)
	}
	if _, err := cRedir.Probe(t.Context()); !errors.Is(err, ErrUnsafeRedirect) {
		t.Fatalf("Probe(redirect) err = %v, want ErrUnsafeRedirect", err)
	}
}

func TestProbeHealthAuthAndProtocolMismatch(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/health" {
			http.NotFound(w, r)
			return
		}
		if got, want := r.Header.Get("User-Agent"), buildinfo.UserAgent("amdl-alac-repair/v2"); got != want {
			t.Errorf("Probe User-Agent = %q, want %q", got, want)
		}
		if r.Header.Get("Authorization") != "Bearer good-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"protocol_version":"v2","status":"unauthorized"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"protocol_version":"v2","status":"ok"}`))
	}))
	defer srv.Close()

	// Valid token -> OK.
	c, err := NewClient(Config{
		Endpoint:          srv.URL,
		Token:             "good-token",
		HTTPClient:        srv.Client(),
		SkipURLValidation: true,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	res, err := c.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe(good token): %v", err)
	}
	if res.ProtocolVersion != "v2" || res.Status != "ok" {
		t.Fatalf("Probe result = %+v", res)
	}

	// Wrong token -> ErrUnauthorized.
	cBad, _ := NewClient(Config{
		Endpoint:          srv.URL,
		Token:             "wrong",
		HTTPClient:        srv.Client(),
		SkipURLValidation: true,
	})
	if _, err := cBad.Probe(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Probe(wrong token) err = %v, want ErrUnauthorized", err)
	}

	// v1-only server -> ErrProtocolMismatch.
	v1Srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"protocol_version":"v1","status":"ok"}`))
	}))
	defer v1Srv.Close()
	cV1, _ := NewClient(Config{
		Endpoint:          v1Srv.URL,
		HTTPClient:        v1Srv.Client(),
		SkipURLValidation: true,
	})
	if _, err := cV1.Probe(context.Background()); !errors.Is(err, ErrProtocolMismatch) {
		t.Fatalf("Probe(v1 server) err = %v, want ErrProtocolMismatch", err)
	}
}

func TestRepairFileEndToEndChallengeResponseAndTamperRejection(t *testing.T) {
	t.Parallel()

	// Build a real 3-frame 16-bit stereo ALAC M4A with packet 1 damaged.
	const frameLen = 4096
	truthL := make([][]int32, 3)
	truthR := make([][]int32, 3)
	pkts := make([][]byte, 3)
	for i := 0; i < 3; i++ {
		l := make([]int32, frameLen)
		r := make([]int32, frameLen)
		for s := 0; s < frameLen; s++ {
			idx := i*frameLen + s
			l[s] = int32(((idx * 17) % 12000) - 6000)
			r[s] = int32(((idx * 23) % 12000) - 6000)
		}
		truthL[i] = l
		truthR[i] = r
		var tail []byte
		if i == 1 {
			tail = []byte{0x10, 0x40, 0x01, 0x00}
		}
		pkts[i] = buildEscapePacketForTest(16, 2, l, r, tail)
	}
	raw := buildMinimalALACForTest(44100, 16, 2, frameLen, pkts)
	dir := t.TempDir()
	path := filepath.Join(dir, "damaged.m4a")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write m4a: %v", err)
	}
	if err := ammp4.WriteTags(context.Background(), path, ammp4.TrackTags{
		Title: "Test Track",
		Custom: map[string]string{
			"ISRC":       "JPPO02501922",
			"AlacBroken": "result=damaged; noEnd=1; frames=3; escapes=3; format=16/44100; bad=#1@0.093:noEnd; endTagRepair=on; by=amdl",
		},
	}, ammp4.TagWriteOptions{}); err != nil {
		t.Fatalf("WriteTags: %v", err)
	}

	var fullL, fullR []int32
	for i := 0; i < 3; i++ {
		fullL = append(fullL, truthL[i]...)
		fullR = append(fullR, truthR[i]...)
	}

	tamperProof := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req wireRepairRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.ProtocolVersion != "v2" || len(req.ChallengeNonce) != 32 || req.Track.ISRC != "JPPO02501922" {
			http.Error(w, "bad request", http.StatusBadRequest)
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
		proof := hex.EncodeToString(h.Sum(nil))
		if tamperProof {
			proof = strings.Repeat("0", 64)
		}
		resp := wireRepairResponse{
			ProtocolVersion: "v2",
			RequestID:       "req-test-1",
			Status:          "matched",
			Patches: []wireSamplePatch{{
				Pkt0:         f.Pkt0,
				TargetSample: f.TargetSample,
				L:            truthL[1][frameLen-1],
				R:            truthR[1][frameLen-1],
				ProofSHA256:  proof,
			}},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	client, err := NewClient(Config{
		Endpoint:          srv.URL,
		Timeout:           10 * time.Second,
		HTTPClient:        srv.Client(),
		SkipURLValidation: true,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	// 1. Tampered proof must be rejected without modifying the file.
	tamperProof = true
	beforeBytes, _ := os.ReadFile(path)
	if _, err := client.RepairFile(context.Background(), path, TrackMetadata{}, ammp4.ALACDamageProbeOptions{}, ammp4.ALACExactRepairOptions{ClearAlacBroken: true}); !errors.Is(err, ammp4.ErrALACProofMismatch) {
		t.Fatalf("expected ErrALACProofMismatch on tampered proof, got %v", err)
	}
	afterRejected, _ := os.ReadFile(path)
	if string(beforeBytes) != string(afterRejected) {
		t.Fatal("file was modified despite rejected proof_sha256")
	}

	// 2. Valid proof -> bit-exact repair and AlacBroken cleared.
	tamperProof = false
	outcome, err := client.RepairFile(context.Background(), path, TrackMetadata{}, ammp4.ALACDamageProbeOptions{}, ammp4.ALACExactRepairOptions{
		ClearAlacBroken: true,
		PreserveModTime: true,
	})
	if err != nil {
		t.Fatalf("RepairFile(valid): %v", err)
	}
	if outcome.Status != "matched" || outcome.RepairedFrames != 1 || !outcome.ClearedBroken {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}

	// 3. Re-running on repaired file returns "clean" with zero network calls.
	outcome2, err := client.RepairFile(context.Background(), path, TrackMetadata{}, ammp4.ALACDamageProbeOptions{}, ammp4.ALACExactRepairOptions{ClearAlacBroken: true})
	if err != nil || outcome2.Status != "clean" {
		t.Fatalf("re-run outcome = (%+v, %v), want clean", outcome2, err)
	}
}

func TestNormalizeISRC(t *testing.T) {
	t.Parallel()
	if got, ok := NormalizeISRC(" jp-po0-25-01922 "); !ok || got != "JPPO02501922" {
		t.Fatalf("NormalizeISRC valid = (%q, %v)", got, ok)
	}
	if _, ok := NormalizeISRC("INVALID"); ok {
		t.Fatal("NormalizeISRC accepted invalid ISRC")
	}
}

func TestEndpointHostAndFormatAlacRepairedTag(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want string
	}{
		{"https://repair.amdl.dev", "repair.amdl.dev"},
		{"https://REPAIR.AMDL.DEV:443/v2", "repair.amdl.dev"},
		{"https://repair.example.com:8443/prefix", "repair.example.com:8443"},
		{"http://example.com:80", "example.com"},
		{"not-a-url", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := EndpointHost(tc.raw); got != tc.want {
			t.Errorf("EndpointHost(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	ch := &ammp4.ALACTrackChallenge{
		Params: ammp4.ALACParams{SampleRate: 44100, MaxSamplesPerFrame: 4096},
		Frames: []ammp4.ALACFrameChallenge{{Pkt0: 246}},
	}
	ts := time.Date(2026, 12, 25, 21, 20, 36, 0, time.UTC)
	got := FormatAlacRepairedTag(ch, "repair.amdl.dev", ts)
	want := "result=repaired; repaired=1; frames=#246@22.848; verified=proof_sha256; via=repair.amdl.dev; at=2026-12-25T21:20:36Z; by=amdl"
	if got != want {
		t.Fatalf("FormatAlacRepairedTag(with via) =\n  %q\nwant:\n  %q", got, want)
	}
	if parsed, ok := ammp4.ParseALACRepairedTag(got); !ok || parsed.Via != "repair.amdl.dev" || parsed.Repaired != 1 || len(parsed.Frames0) != 1 || parsed.Frames0[0] != 246 {
		t.Fatalf("ammp4.ParseALACRepairedTag(%q) = (%+v, %v)", got, parsed, ok)
	}
	gotNoVia := FormatAlacRepairedTag(ch, "", ts)
	wantNoVia := "result=repaired; repaired=1; frames=#246@22.848; verified=proof_sha256; at=2026-12-25T21:20:36Z; by=amdl"
	if gotNoVia != wantNoVia {
		t.Fatalf("FormatAlacRepairedTag(no via) =\n  %q\nwant:\n  %q", gotNoVia, wantNoVia)
	}
}

func TestRepairFileUnsupportedAndPartialDamageNeverClean(t *testing.T) {
	t.Parallel()
	const frameLen = 4096

	// 1. Mono 16-bit damaged ALAC has 23 clobbered bits spanning 2 samples, so
	// ExtractALACTrackChallenge reports UnsupportedFrames=[1] and HasDamage()==false.
	// RepairFile MUST report Status="unsupported" (NEVER "clean") with 0 HTTP calls.
	t.Run("mono 16-bit unsupported frames never clean", func(t *testing.T) {
		t.Parallel()
		pkts := make([][]byte, 3)
		for i := 0; i < 3; i++ {
			l := make([]int32, frameLen)
			for s := 0; s < frameLen; s++ {
				l[s] = int32((((i*frameLen + s) * 17) % 12000) - 6000)
			}
			var tail []byte
			if i == 1 {
				tail = []byte{0x10, 0x40, 0x01, 0x00}
			}
			pkts[i] = buildEscapePacketForTest(16, 1, l, nil, tail)
		}
		path := filepath.Join(t.TempDir(), "mono16-damaged.m4a")
		if err := os.WriteFile(path, buildMinimalALACForTest(44100, 16, 1, frameLen, pkts), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := ammp4.WriteTags(t.Context(), path, ammp4.TrackTags{
			Title: "Mono Damaged",
			Custom: map[string]string{
				"ISRC":       "JPPO02501999",
				"AlacBroken": "result=damaged; noEnd=1; frames=3; escapes=3; format=16/44100; bad=#1@0.093:noEnd; by=amdl",
			},
		}, ammp4.TagWriteOptions{}); err != nil {
			t.Fatal(err)
		}

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected HTTP request %s %s for unsupported mono 16-bit file", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		}))
		defer srv.Close()

		client, err := NewClient(Config{
			Endpoint:          srv.URL,
			HTTPClient:        srv.Client(),
			SkipURLValidation: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := client.RepairFile(t.Context(), path, TrackMetadata{}, ammp4.ALACDamageProbeOptions{}, ammp4.ALACExactRepairOptions{ClearAlacBroken: true})
		if err != nil {
			t.Fatalf("RepairFile(mono 16-bit): %v", err)
		}
		if out.Status != "unsupported" || out.UnsupportedFrames != 1 {
			t.Fatalf("RepairFile(mono 16-bit) = %+v, want Status=unsupported UnsupportedFrames=1", out)
		}
	})

	// 2. Remaining/unverified AlacBroken tag (e.g. out-of-range bad index) with
	// 0 repairable frames MUST report Status="unsupported", never "clean".
	t.Run("remaining unverified AlacBroken tag never clean", func(t *testing.T) {
		t.Parallel()
		pkts := make([][]byte, 3)
		for i := 0; i < 3; i++ {
			l := make([]int32, frameLen)
			r := make([]int32, frameLen)
			pkts[i] = buildEscapePacketForTest(16, 2, l, r, nil)
		}
		path := filepath.Join(t.TempDir(), "unverified-tag.m4a")
		if err := os.WriteFile(path, buildMinimalALACForTest(44100, 16, 2, frameLen, pkts), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := ammp4.WriteTags(t.Context(), path, ammp4.TrackTags{
			Title: "Unverified Tag",
			Custom: map[string]string{
				"ISRC":       "JPPO02501998",
				"AlacBroken": "result=damaged; noEnd=1; frames=3; bad=#999@99.000:noEnd; by=amdl",
			},
		}, ammp4.TagWriteOptions{}); err != nil {
			t.Fatal(err)
		}
		client, err := NewClient(Config{Endpoint: "https://repair.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		out, err := client.RepairFile(t.Context(), path, TrackMetadata{}, ammp4.ALACDamageProbeOptions{}, ammp4.ALACExactRepairOptions{ClearAlacBroken: true})
		if err != nil {
			t.Fatalf("RepairFile(unverified tag): %v", err)
		}
		if out.Status != "unsupported" {
			t.Fatalf("RepairFile(unverified tag) = %+v, want Status=unsupported", out)
		}
	})

	// 3. Partial repair (repairable frame + truncated AlacBroken tag) leaves
	// AlacBroken intact and returns Partial=true + Status="unsupported".
	t.Run("partial repair with truncated AlacBroken never reports matched", func(t *testing.T) {
		t.Parallel()
		var fullL, fullR []int32
		pkts := make([][]byte, 3)
		for i := 0; i < 3; i++ {
			l := make([]int32, frameLen)
			r := make([]int32, frameLen)
			for s := 0; s < frameLen; s++ {
				idx := i*frameLen + s
				l[s] = int32(((idx * 17) % 12000) - 6000)
				r[s] = int32(((idx * 23) % 12000) - 6000)
			}
			fullL = append(fullL, l...)
			fullR = append(fullR, r...)
			var tail []byte
			if i == 1 {
				tail = []byte{0x10, 0x40, 0x01, 0x00}
			}
			pkts[i] = buildEscapePacketForTest(16, 2, l, r, tail)
		}
		path := filepath.Join(t.TempDir(), "partial.m4a")
		if err := os.WriteFile(path, buildMinimalALACForTest(44100, 16, 2, frameLen, pkts), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := ammp4.WriteTags(t.Context(), path, ammp4.TrackTags{
			Title: "Partial Track",
			Custom: map[string]string{
				"ISRC":       "JPPO02501997",
				"AlacBroken": "result=damaged; noEnd=55; frames=3; bad=#1@0.093:noEnd,…; by=amdl",
			},
		}, ammp4.TagWriteOptions{}); err != nil {
			t.Fatal(err)
		}

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req wireRepairRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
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
			_ = json.NewEncoder(w).Encode(wireRepairResponse{
				ProtocolVersion: "v2",
				RequestID:       "req-partial",
				Status:          "matched",
				Patches: []wireSamplePatch{{
					Pkt0:         f.Pkt0,
					TargetSample: f.TargetSample,
					L:            fullL[f.TargetSample],
					R:            fullR[f.TargetSample],
					ProofSHA256:  hex.EncodeToString(h.Sum(nil)),
				}},
			})
		}))
		defer srv.Close()

		client, err := NewClient(Config{
			Endpoint:          srv.URL,
			HTTPClient:        srv.Client(),
			SkipURLValidation: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := client.RepairFile(t.Context(), path, TrackMetadata{}, ammp4.ALACDamageProbeOptions{}, ammp4.ALACExactRepairOptions{
			ClearAlacBroken:    true,
			SetAlacRepairedTag: "auto",
		})
		if err != nil {
			t.Fatalf("RepairFile(partial): %v", err)
		}
		if out.Status != "unsupported" || !out.Partial || out.ClearedBroken || out.WroteRepaired {
			t.Fatalf("RepairFile(partial) = %+v, want Status=unsupported Partial=true ClearedBroken=false WroteRepaired=false", out)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		tags, err := ammp4.ReadTags(f, info.Size())
		_ = f.Close()
		if err != nil {
			t.Fatalf("ReadTags(partial): %v", err)
		}
		if tags.Custom["AlacBroken"] == "" {
			t.Fatal("partial repair cleared AlacBroken on disk")
		}
		if tags.Custom["AlacRepaired"] != "" {
			t.Fatalf("partial repair stamped AlacRepaired on disk: %q", tags.Custom["AlacRepaired"])
		}
	})
}

// Minimal local test builders for uncompressed ALAC escape frames & MP4 container.
func buildEscapePacketForTest(sampleBits, channels int, left, right []int32, corruptTail4 []byte) []byte {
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
		writeBits(1, 3) // ID_CPE
	} else {
		writeBits(0, 3) // ID_SCE
	}
	writeBits(0, 4)  // tag
	writeBits(0, 12) // unused
	writeBits(0, 1)  // hasSize=0
	writeBits(0, 2)  // unused
	writeBits(1, 1)  // notCompressed=1 (escape)
	mask := uint32((1 << uint(sampleBits)) - 1)
	for i := 0; i < n; i++ {
		writeBits(uint32(left[i])&mask, sampleBits)
		if channels == 2 {
			writeBits(uint32(right[i])&mask, sampleBits)
		}
	}
	writeBits(7, 3) // TYPE_END
	if len(corruptTail4) == 4 && len(out) >= 4 {
		copy(out[len(out)-4:], corruptTail4)
	}
	return out
}

func buildMinimalALACForTest(sampleRate uint32, sampleBits, channels, frameLen int, packets [][]byte) []byte {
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
