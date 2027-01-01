package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestEdgeRulesStripEnhancedHLSAndRefusePartialDispatch(t *testing.T) {
	t.Parallel()
	p, err := newProxyWithOptions(proxyOptions{
		Dir:    t.TempDir(),
		Mode:   modeReplay,
		Strict: true,
		FakeAM: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	albumJSON := []byte(`{
		"data": [{
			"id": "5001",
			"type": "albums",
			"attributes": {"name": "Edge Album"},
			"relationships": {
				"tracks": {
					"data": [
						{"id": "6001", "type": "songs", "attributes": {"name": "Track 3076", "playParams": {"id": "6001"}, "extendedAssetUrls": {"enhancedHls": "https://aod.itunes.apple.com/s1.m3u8"}}},
						{"id": "6002", "type": "songs", "attributes": {"name": "Track Unavail", "playParams": {"id": "6002"}, "extendedAssetUrls": {"enhancedHls": "https://aod.itunes.apple.com/s2.m3u8"}}}
					]
				}
			}
		}]
	}`)
	p.corpus.saveAlbumFile("jp", "5001", "catalog.json", albumJSON)
	p.corpus.setEdgeRules(edgeRules{
		Refuse3076:         map[string][]string{"jp": {"6001"}},
		PartialUnavailable: map[string][]string{"5001": {"6002"}},
	})

	call := func(method, rawURL, body string, hdr map[string]string) *httptest.ResponseRecorder {
		req, _ := http.NewRequest(method, rawURL, strings.NewReader(body))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		p.handle(rec, req)
		return rec
	}

	// Album catalog for jp must strip extendedAssetUrls from 6001 (keeping playParams)
	// and strip BOTH playParams and extendedAssetUrls from 6002.
	alb := call(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/albums/5001", "", nil)
	if alb.Code != 200 {
		t.Fatalf("album status = %d", alb.Code)
	}
	if strings.Contains(alb.Body.String(), "s1.m3u8") || strings.Contains(alb.Body.String(), "s2.m3u8") {
		t.Fatalf("expected both enhancedHls stripped on edge album: %s", alb.Body.String())
	}
	if !strings.Contains(alb.Body.String(), `"id":"6001"`) || !strings.Contains(alb.Body.String(), `"playParams":{"id":"6001"}`) {
		t.Fatalf("expected 6001 playParams retained so amdl calls dispatch: %s", alb.Body.String())
	}

	// Dispatch on jp for 6001 must return 3076 and increment refuse_3076;
	// peer storefront (us) must succeed via synthesized dispatch.
	dJP := call(http.MethodPost, "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/subPlaybackDispatch",
		`<plist><dict><key>salableAdamId</key><string>6001</string></dict></plist>`,
		map[string]string{"X-Apple-Store-Front": "143462-1,31"})
	if !strings.Contains(dJP.Body.String(), "<string>3076</string>") {
		t.Fatalf("expected jp 3076 refusal for 6001, got: %s", dJP.Body.String())
	}
	dUS := call(http.MethodPost, "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/subPlaybackDispatch",
		`<plist><dict><key>salableAdamId</key><string>6001</string></dict></plist>`,
		map[string]string{"X-Apple-Store-Front": "143441-1,31"})
	if !strings.Contains(dUS.Body.String(), "s1.m3u8") {
		t.Fatalf("expected us peer fallback to succeed for 6001, got: %s", dUS.Body.String())
	}

	// Dispatch for partial_unavailable track 6002 must ALWAYS be refused (never synthesized).
	dUnavail := call(http.MethodPost, "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/subPlaybackDispatch",
		`<plist><dict><key>salableAdamId</key><string>6002</string></dict></plist>`,
		map[string]string{"X-Apple-Store-Front": "143441-1,31"})
	if !strings.Contains(dUnavail.Body.String(), "<string>3076</string>") || strings.Contains(dUnavail.Body.String(), "s2.m3u8") {
		t.Fatalf("partial_unavailable track 6002 must never synthesize dispatch: %s", dUnavail.Body.String())
	}
	if p.net.faultSnapshot()["refuse_3076"] != 1 || p.net.faultSnapshot()["partial_unavailable_dispatch"] != 1 {
		t.Fatalf("unexpected edge fault counts: %+v", p.net.faultSnapshot())
	}
}

func TestVirtualPlaylistDistinctIDs(t *testing.T) {
	t.Parallel()
	p, err := newProxyWithOptions(proxyOptions{
		Dir:    t.TempDir(),
		Mode:   modeReplay,
		Strict: true,
		FakeAM: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	albumJSON := []byte(`{
		"data": [{
			"id": "7001",
			"type": "albums",
			"attributes": {"name": "Source"},
			"relationships": {
				"tracks": {
					"data": [
						{"id": "8001", "type": "songs", "attributes": {"name": "Song A", "playParams": {"id": "8001"}, "extendedAssetUrls": {"enhancedHls": "https://aod.itunes.apple.com/a.m3u8"}}},
						{"id": "8002", "type": "songs", "attributes": {"name": "Song B", "playParams": {"id": "8002"}, "extendedAssetUrls": {"enhancedHls": "https://aod.itunes.apple.com/b.m3u8"}}}
					]
				}
			}
		}]
	}`)
	p.corpus.saveAlbumFile("jp", "7001", "catalog.json", albumJSON)
	p.corpus.saveTrackFile("8001", "syllable-lyrics.json", []byte(`{"data":[{"id":"8001","attributes":{"ttml":"<tt>A</tt>"}}]}`))

	rec := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/playlists/pl.virtual-distinct-12", nil)
	p.handle(rec, req)
	if rec.Code != 200 {
		t.Fatalf("distinct playlist status = %d", rec.Code)
	}
	var doc struct {
		Data []struct {
			Relationships struct {
				Tracks struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				} `json:"tracks"`
			} `json:"relationships"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	tracks := doc.Data[0].Relationships.Tracks.Data
	if len(tracks) != 12 {
		t.Fatalf("len(tracks) = %d, want 12", len(tracks))
	}
	seen := map[string]bool{}
	for _, tr := range tracks {
		if seen[tr.ID] {
			t.Fatalf("duplicate synthetic song ID %q", tr.ID)
		}
		seen[tr.ID] = true
	}

	// Synthetic ID 9000000001 maps back to 8001 across /songs/{id}, lyrics, and dispatch.
	sRec := httptest.NewRecorder()
	sReq, _ := http.NewRequest(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/songs/9000000001", nil)
	p.handle(sRec, sReq)
	if sRec.Code != 200 || !strings.Contains(sRec.Body.String(), `"id":"9000000001"`) || !strings.Contains(sRec.Body.String(), "a.m3u8") {
		t.Fatalf("synthetic song lookup failed: %d %s", sRec.Code, sRec.Body.String())
	}
	lRec := httptest.NewRecorder()
	lReq, _ := http.NewRequest(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/songs/9000000001/syllable-lyrics", nil)
	p.handle(lRec, lReq)
	if lRec.Code != 200 || !strings.Contains(lRec.Body.String(), "<tt>A</tt>") {
		t.Fatalf("synthetic lyrics lookup failed: %d %s", lRec.Code, lRec.Body.String())
	}
	dRec := httptest.NewRecorder()
	dReq, _ := http.NewRequest(http.MethodPost, "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/subPlaybackDispatch",
		strings.NewReader(`<plist><dict><key>salableAdamId</key><string>9000000001</string></dict></plist>`))
	p.handle(dRec, dReq)
	if dRec.Code != 200 || !strings.Contains(dRec.Body.String(), "a.m3u8") {
		t.Fatalf("synthetic dispatch failed: %d %s", dRec.Code, dRec.Body.String())
	}
}

func TestStallHedgedSupersededProof(t *testing.T) {
	t.Parallel()
	p, err := newProxyWithOptions(proxyOptions{
		Dir:    t.TempDir(),
		Mode:   modeReplay,
		Strict: true,
		FakeAM: true,
		NetProfile: netProfile{
			Stall: &stallConfig{
				HostPattern:     "aod.*",
				EveryN:          1,
				AfterBytes:      1024,
				DurationMS:      5000,
				OnlyRangeChunks: true,
				MaxInjections:   1,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reqSeed, _ := http.NewRequest(http.MethodGet, "https://aod.itunes.apple.com/hedgetest.mp4", nil)
	bodyPath, metaPath := p.paths(cacheKey(reqSeed))
	if err := writeFileAtomic(bodyPath, bytes.Repeat([]byte("H"), 128<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	metaRaw, _ := json.Marshal(entry{Key: cacheKey(reqSeed), Status: http.StatusOK, Header: http.Header{"Content-Type": []string{"video/mp4"}}})
	if err := writeFileAtomic(metaPath, metaRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{}, 1)
	p.net.onStallEntered = func() {
		select {
		case entered <- struct{}{}:
		default:
		}
	}

	// Start request #1 which will enter the 0 B/s stall after 1024 bytes.
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r1, _ := http.NewRequestWithContext(ctx1, http.MethodGet, "https://aod.itunes.apple.com/hedgetest.mp4", nil)
		r1.Header.Set("Range", "bytes=0-65535")
		p.handle(httptest.NewRecorder(), r1)
	}()

	<-entered

	// Fire an overlapping Range hedge request #2 (MaxInjections=1 so #2 completes fast).
	r2, _ := http.NewRequest(http.MethodGet, "https://aod.itunes.apple.com/hedgetest.mp4", nil)
	r2.Header.Set("Range", "bytes=1024-65535")
	rec2 := httptest.NewRecorder()
	p.handle(rec2, r2)
	if rec2.Code != http.StatusPartialContent {
		t.Fatalf("hedge request #2 status = %d, want 206", rec2.Code)
	}

	// Client cancels superseded request #1 after hedge wins.
	cancel1()
	wg.Wait()

	faults := p.net.faultSnapshot()
	if faults["stall_entered"] != 1 || faults["stall_aborted"] != 1 || faults["stall_hedged_superseded"] != 1 {
		t.Fatalf("expected wire-level hedge proof, got faults=%+v", faults)
	}
	events := p.net.stallEventSnapshot()
	if len(events) != 1 || events[0].Outcome != "hedged_superseded" || events[0].HedgeRange != "bytes=1024-65535" {
		t.Fatalf("unexpected stall events: %+v", events)
	}
}

func TestVerifyGoldenPCMStrictness(t *testing.T) {
	t.Parallel()
	idx := buildGoldenPCMIndex(map[string]goldenPCMEntry{
		"jp/1/alac/01. Track.m4a": {AdamID: "101", Codec: "alac", PCMSHA256: "aaaaaaaaaaaaaaaa"},
	})

	// 1. Zero files must fail loudly.
	if _, err := verifyGoldenPCM(nil, idx, 0, nil); err == nil {
		t.Fatal("expected error for zero files")
	}

	// 2. Missing golden baseline must fail loudly (no silent skip).
	rep, err := verifyGoldenPCM(
		[]pcmTarget{{Path: "/tmp/02. Unknown.m4a", AdamID: "999", Codec: "alac"}},
		idx, 0,
		func(string) (goldenPCMEntry, error) {
			return goldenPCMEntry{Codec: "alac", PCMSHA256: "bbbbbbbbbbbbbbbb"}, nil
		},
	)
	if err == nil || rep.Missing != 1 || rep.Matched != 0 || rep.Decoded != 1 {
		t.Fatalf("missing baseline must fail: rep=%+v err=%v", rep, err)
	}

	// 3. Mismatched PCM SHA-256 must fail loudly.
	rep, err = verifyGoldenPCM(
		[]pcmTarget{{Path: "/tmp/01. Track.m4a", AdamID: "101", Codec: "alac"}},
		idx, 0,
		func(string) (goldenPCMEntry, error) {
			return goldenPCMEntry{Codec: "alac", PCMSHA256: "deadbeefdeadbeef"}, nil
		},
	)
	if err == nil || rep.Mismatched != 1 || rep.Matched != 0 {
		t.Fatalf("mismatch must fail: rep=%+v err=%v", rep, err)
	}

	// 4. Decode error must fail loudly.
	rep, err = verifyGoldenPCM(
		[]pcmTarget{{Path: "/tmp/01. Track.m4a", AdamID: "101", Codec: "alac"}},
		idx, 0,
		func(string) (goldenPCMEntry, error) {
			return goldenPCMEntry{}, errors.New("corrupt stream")
		},
	)
	if err == nil || rep.DecodeErrs != 1 {
		t.Fatalf("decode error must fail: rep=%+v err=%v", rep, err)
	}

	// 5. FLAC transcode matching ALAC lossless baseline by adam_id must pass.
	rep, err = verifyGoldenPCM(
		[]pcmTarget{{Path: "/tmp/renamed.flac", AdamID: "101", Codec: "flac"}},
		idx, 0,
		func(string) (goldenPCMEntry, error) {
			return goldenPCMEntry{Codec: "flac", PCMSHA256: "aaaaaaaaaaaaaaaa"}, nil
		},
	)
	if err != nil || rep.Matched != 1 || rep.Missing != 0 || rep.Mismatched != 0 || rep.Mode != "full" {
		t.Fatalf("expected FLAC lossless match: rep=%+v err=%v", rep, err)
	}
}

func TestValidateProfileAssertionsRejectsFalsePositives(t *testing.T) {
	t.Parallel()

	edgeExp := &edgeExpectation{
		Refuse3076SongID:      "6001",
		UnavailableSongID:     "6002",
		ExpectedTotalTracks:   29,
		ExpectedWrittenTracks: 27,
	}
	goodItems := map[string]jobItemSnapshot{
		"6001": {AdamID: "6001", Status: "unavailable"},
		"6002": {AdamID: "6002", Status: "unavailable"},
	}

	// Edge without refuse_3076 trigger must fail.
	if err := validateProfileAssertions("edge", nil, goodItems, runResult{
		FilesWritten: 27,
		Proxy:        proxyStatsSnapshot{Faults: map[string]int64{}},
	}, 29, edgeExp); err == nil {
		t.Fatal("edge with refuse_3076=0 must fail")
	}

	// Edge with 29/29 written instead of 27/29 must fail.
	if err := validateProfileAssertions("edge", nil, goodItems, runResult{
		FilesWritten: 29,
		Proxy:        proxyStatsSnapshot{Faults: map[string]int64{"refuse_3076": 1}},
	}, 29, edgeExp); err == nil {
		t.Fatal("edge with 29/29 written must fail")
	}

	// Edge with unavailable track accidentally completed must fail.
	badItems := map[string]jobItemSnapshot{
		"6001": {AdamID: "6001", Status: "unavailable"},
		"6002": {AdamID: "6002", Status: "completed"},
	}
	if err := validateProfileAssertions("edge", nil, badItems, runResult{
		FilesWritten: 27,
		Proxy:        proxyStatsSnapshot{Faults: map[string]int64{"refuse_3076": 1}},
	}, 29, edgeExp); err == nil {
		t.Fatal("edge with unavailable track completed must fail")
	}

	// Valid edge passes.
	if err := validateProfileAssertions("edge", nil, goodItems, runResult{
		FilesWritten: 27,
		Proxy:        proxyStatsSnapshot{Faults: map[string]int64{"refuse_3076": 1}},
	}, 29, edgeExp); err != nil {
		t.Fatalf("valid edge should pass: %v", err)
	}

	// Fault without wire-level stall_hedged_superseded must fail.
	faultJobs := []jobSnapshot{
		{ID: "j1", Status: "completed"},
		{ID: "j2", Status: "cancelled"},
	}
	if err := validateProfileAssertions("fault", faultJobs, nil, runResult{
		FilesWritten: 14,
		CancelStatus: "cancelled",
		Proxy: proxyStatsSnapshot{Faults: map[string]int64{
			"status_429":    2,
			"status_503":    2,
			"stall_entered": 3,
			"stall_aborted": 3,
		}},
	}, 14, nil); err == nil {
		t.Fatal("fault without stall_hedged_superseded must fail")
	}

	// Valid fault with wire-level hedge proof passes.
	if err := validateProfileAssertions("fault", faultJobs, nil, runResult{
		FilesWritten: 14,
		CancelStatus: "cancelled",
		Proxy: proxyStatsSnapshot{Faults: map[string]int64{
			"status_429":              2,
			"status_503":              2,
			"stall_entered":           2,
			"stall_aborted":           1,
			"stall_hedged_superseded": 1,
		}},
	}, 14, nil); err != nil {
		t.Fatalf("valid fault should pass: %v", err)
	}

	// Distinct playlist with fewer written files than requested must fail.
	if err := validateProfileAssertions("playlist-distinct-100", []jobSnapshot{{ID: "j1", Status: "completed"}}, nil, runResult{
		FilesWritten: 20,
		Proxy:        proxyStatsSnapshot{},
	}, 100, nil); err == nil {
		t.Fatal("distinct playlist with deduped count must fail")
	}
}
