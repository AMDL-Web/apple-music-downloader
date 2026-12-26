package alacrepair

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

type staticRoundTripper struct {
	status int
	body   []byte
}

func (s staticRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_, _ = io.Copy(io.Discard, req.Body)
		_ = req.Body.Close()
	}
	return &http.Response{
		StatusCode:    s.status,
		Status:        http.StatusText(s.status),
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(s.body)),
		ContentLength: int64(len(s.body)),
		Request:       req,
	}, nil
}

func buildDamagedChallengeForFuzz() *ammp4.ALACTrackChallenge {
	const frameLen = 4096
	pkts := make([][]byte, 3)
	for i := range 3 {
		l := make([]int32, frameLen)
		r := make([]int32, frameLen)
		for s := range frameLen {
			idx := i*frameLen + s
			l[s] = int32(((idx * 17) % 12000) - 6000)
			r[s] = int32(((idx * 23) % 12000) - 6000)
		}
		var tail []byte
		if i == 1 {
			tail = []byte{0x10, 0x40, 0x01, 0x00}
		}
		pkts[i] = buildEscapePacketForTest(16, 2, l, r, tail)
	}
	raw := buildMinimalALACForTest(44100, 16, 2, frameLen, pkts)
	ch, err := ammp4.ExtractALACTrackChallenge(context.Background(), bytes.NewReader(raw), int64(len(raw)), ammp4.ALACDamageProbeOptions{})
	if err != nil || ch == nil || !ch.HasDamage() {
		panic("failed to build damaged ALAC challenge seed")
	}
	return ch
}

func FuzzWireResponseParsing(f *testing.F) {
	ch := buildDamagedChallengeForFuzz()
	meta := TrackMetadata{ISRC: "JPPO02501922", Title: "Seed"}

	f.Add(200, []byte(`{"protocol_version":"v2","status":"ok"}`))
	f.Add(200, []byte(`{"protocol_version":"v1","status":"ok"}`))
	f.Add(200, []byte(`{"protocol_version":"v2","status":"degraded"}`))
	f.Add(200, []byte(`{"protocol_version":"v2","request_id":"r1","status":"not_found","reason":"missing"}`))
	f.Add(200, []byte(`{"protocol_version":"v2","request_id":"r2","status":"matched","patches":[{"pkt0":1,"target_sample":8191,"l":1,"r":2,"proof_sha256":"0000000000000000000000000000000000000000000000000000000000000000"}]}`))
	f.Add(401, []byte(`{"error":"bad token"}`))
	f.Add(500, []byte(`not json`))
	f.Add(200, bytes.Repeat([]byte("a"), MaxResponseBytes+16))

	f.Fuzz(func(t *testing.T, status int, body []byte) {
		if status < 100 || status > 599 {
			status = 200
		}
		if len(body) > MaxResponseBytes+1024 {
			body = body[:MaxResponseBytes+1024]
		}
		client, err := NewClient(Config{
			Endpoint:          "https://repair.example.com",
			Token:             "tok",
			Timeout:           2 * time.Second,
			HTTPClient:        &http.Client{Transport: staticRoundTripper{status: status, body: body}},
			SkipURLValidation: true,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}

		oversized := len(body) > MaxResponseBytes
		authErr := status == http.StatusUnauthorized || status == http.StatusForbidden

		// 1. Fuzz Probe().
		probeRes, probeErr := client.Probe(context.Background())
		if authErr {
			if !errors.Is(probeErr, ErrUnauthorized) {
				t.Fatalf("Probe(HTTP %d) err = %v, want ErrUnauthorized", status, probeErr)
			}
		} else if oversized {
			if !errors.Is(probeErr, ErrResponseTooLarge) {
				t.Fatalf("Probe(oversized %d bytes) err = %v, want ErrResponseTooLarge", len(body), probeErr)
			}
		} else if probeErr == nil {
			if status < 200 || status >= 300 {
				t.Fatalf("Probe succeeded on HTTP %d", status)
			}
			if probeRes.ProtocolVersion != ProtocolVersion {
				t.Fatalf("Probe succeeded with protocol %q", probeRes.ProtocolVersion)
			}
			if probeRes.Status != "" && probeRes.Status != "ok" {
				t.Fatalf("Probe succeeded with unexpected status %q", probeRes.Status)
			}
		}

		// 2. Fuzz RequestPatches() — zero-trust proof gate invariant:
		// a static/blind response without the random 128-bit nonce MUST NEVER
		// pass local proof verification with Status == "matched".
		outcome, reqErr := client.RequestPatches(context.Background(), ch, meta)
		if authErr {
			if !errors.Is(reqErr, ErrUnauthorized) {
				t.Fatalf("RequestPatches(HTTP %d) err = %v, want ErrUnauthorized", status, reqErr)
			}
		} else if oversized {
			if !errors.Is(reqErr, ErrResponseTooLarge) {
				t.Fatalf("RequestPatches(oversized) err = %v, want ErrResponseTooLarge", reqErr)
			}
		} else if reqErr == nil {
			if status < 200 || status >= 300 {
				t.Fatalf("RequestPatches succeeded on HTTP %d", status)
			}
			if outcome.Status == "matched" {
				t.Fatalf("RequestPatches accepted forged matched patches without knowing random nonce: %+v", outcome)
			}
		}
	})
}

func FuzzEndpointHostISRCAndTagFormatting(f *testing.F) {
	f.Add("https://repair.amdl.dev:443/v2", " jp-po0-25-01922 ", "repair.amdl.dev", 246, uint32(44100), uint32(4096))
	f.Add("https://REPAIR.EXAMPLE.COM:8443/prefix", "USRC17607839", "bad;via=injected\r\n\t ", 0, uint32(0), uint32(0))
	f.Add("https://[2001:db8::1]:8443", "invalid", "[2001:db8::1]:8443", -5, uint32(192000), uint32(4096))
	f.Add("https://evil.com;foo=bar", "JP-PO0-25-0192", "a;b=c", 999999, uint32(48000), uint32(1))

	f.Fuzz(func(t *testing.T, endpoint, rawISRC, via string, pkt0 int, sr, spf uint32) {
		host := EndpointHost(endpoint)
		if host != "" {
			if strings.ContainsAny(host, ";=\r\n \t") {
				t.Fatalf("EndpointHost(%q) = %q contains forbidden delimiter", endpoint, host)
			}
			if host != strings.ToLower(host) {
				t.Fatalf("EndpointHost(%q) = %q is not lowercase", endpoint, host)
			}
		}

		if norm, ok := NormalizeISRC(rawISRC); ok {
			if len(norm) != 12 {
				t.Fatalf("NormalizeISRC(%q) = %q (len %d != 12)", rawISRC, norm, len(norm))
			}
			if norm2, ok2 := NormalizeISRC(norm); !ok2 || norm2 != norm {
				t.Fatalf("NormalizeISRC not idempotent: %q -> (%q, %v)", norm, norm2, ok2)
			}
		}

		ch := &ammp4.ALACTrackChallenge{
			Params: ammp4.ALACParams{SampleRate: sr, MaxSamplesPerFrame: spf},
			Frames: []ammp4.ALACFrameChallenge{{Pkt0: pkt0}},
		}
		tag := FormatAlacRepairedTag(ch, via, time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
		if tag == "" {
			t.Fatal("FormatAlacRepairedTag returned empty for non-empty challenge")
		}
		if strings.ContainsAny(tag, "\r\n") {
			t.Fatalf("FormatAlacRepairedTag contains newline: %q", tag)
		}
		for _, field := range strings.Split(tag, "; ") {
			k, v, ok := strings.Cut(field, "=")
			if !ok || k == "" || v == "" {
				t.Fatalf("malformed AlacRepaired field %q in %q", field, tag)
			}
			if strings.ContainsAny(v, ";=\r\n") {
				t.Fatalf("AlacRepaired field %q value %q contains delimiter", k, v)
			}
		}
	})
}
