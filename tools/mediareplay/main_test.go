package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func proxyClient(t *testing.T, p *proxy) (*httptest.Server, *http.Client) {
	t.Helper()
	front := httptest.NewServer(p)
	t.Cleanup(front.Close)
	pool := x509.NewCertPool()
	pool.AddCert(p.caCert)
	proxyURL, err := url.Parse(front.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{RootCAs: pool},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	t.Cleanup(client.CloseIdleConnections)
	return front, client
}

// A response recorded once through the proxy is replayed with the origin
// gone, whatever the query string, and Range requests get the right bytes.
func TestRecordThenReplayWithoutTheOrigin(t *testing.T) {
	t.Parallel()
	media := bytes.Repeat([]byte("0123456789"), 4096)
	var originHits atomic.Int64
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHits.Add(1)
		if r.URL.Path == "/redir" {
			w.Header().Set("Location", "https://example.invalid/media.mp4")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("ETag", `"m1"`)
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write(media)
	}))
	p, err := newProxy(t.TempDir(), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	p.origin = origin.Client()
	p.origin.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	front, client := proxyClient(t, p)

	get := func(path, rng string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, origin.URL+path, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, body
	}

	if _, body := get("/media.mp4?sig=a", ""); !bytes.Equal(body, media) {
		t.Fatalf("recorded body differs: %d bytes", len(body))
	}
	if resp, _ := get("/redir", ""); resp.StatusCode != http.StatusFound {
		t.Fatalf("redirect record status %d, want 302", resp.StatusCode)
	}
	if originHits.Load() != 2 || p.recorded.Load() != 2 {
		t.Fatalf("origin hits %d, recorded %d; want 2 and 2", originHits.Load(), p.recorded.Load())
	}

	p.record = false
	origin.Close()
	if resp, body := get("/media.mp4?sig=b", ""); resp.StatusCode != http.StatusOK || !bytes.Equal(body, media) || resp.Header.Get("ETag") != `"m1"` {
		t.Fatalf("replay: status %d, %d bytes, ETag %q", resp.StatusCode, len(body), resp.Header.Get("ETag"))
	}
	if resp, body := get("/media.mp4", "bytes=100-199"); resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, media[100:200]) {
		t.Fatalf("range replay: status %d, body %q", resp.StatusCode, body)
	}
	if resp, _ := get("/redir", ""); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "https://example.invalid/media.mp4" {
		t.Fatalf("redirect replay: status %d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := get("/missing.mp4", ""); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("a miss with the origin gone answered %d, want 502", resp.StatusCode)
	}

	resp, err := http.Get(front.URL + "/__stats")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var stats struct {
		Hits   int64            `json:"hits"`
		Misses map[string]int64 `json:"misses"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&stats); err != nil {
		t.Fatal(err)
	}
	if stats.Hits != 3 || len(stats.Misses) != 1 {
		t.Fatalf("stats %+v, want 3 hits and misses on one host", stats)
	}
}

func TestStrictReplayForbidsOriginAndTracksRejects(t *testing.T) {
	t.Parallel()
	var originHits atomic.Int64
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHits.Add(1)
		_, _ = w.Write([]byte("unexpected"))
	}))
	defer origin.Close()

	p, err := newProxyWithOptions(proxyOptions{
		Dir:    t.TempDir(),
		Mode:   modeReplay,
		Strict: true,
		FakeAM: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	p.origin = origin.Client()
	front, client := proxyClient(t, p)

	resp, err := client.Get(origin.URL + "/never-cached.mp4")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != statusStrictMiss {
		t.Fatalf("strict miss status = %d, want %d", resp.StatusCode, statusStrictMiss)
	}
	if originHits.Load() != 0 {
		t.Fatalf("strict mode dialed origin %d times, want 0", originHits.Load())
	}

	stResp, err := http.Get(front.URL + "/__stats")
	if err != nil {
		t.Fatal(err)
	}
	defer stResp.Body.Close()
	var stats struct {
		StrictRejects int64 `json:"strict_rejects"`
	}
	if err := json.NewDecoder(stResp.Body).Decode(&stats); err != nil {
		t.Fatal(err)
	}
	if stats.StrictRejects != 1 {
		t.Fatalf("strict_rejects = %d, want 1", stats.StrictRejects)
	}
}

func TestStructuredFakeAMRoutesAndEdgeRules(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p, err := newProxyWithOptions(proxyOptions{
		Dir:    dir,
		Mode:   modeReplay,
		Strict: true,
		FakeAM: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed a real-shaped album with 2 tracks, a dispatch plist, lyrics, and artwork.
	albumJSON := []byte(`{
		"data": [{
			"id": "1001",
			"type": "albums",
			"attributes": {"name": "Test Album"},
			"relationships": {
				"tracks": {
					"data": [
						{"id": "2001", "type": "songs", "attributes": {"name": "Track 1", "playParams": {"id": "2001"}, "extendedAssetUrls": {"enhancedHls": "https://aod.itunes.apple.com/t1.m3u8"}}},
						{"id": "2002", "type": "songs", "attributes": {"name": "Track 2", "playParams": {"id": "2002"}, "extendedAssetUrls": {"enhancedHls": "https://aod.itunes.apple.com/t2.m3u8"}}}
					]
				}
			}
		}]
	}`)
	p.corpus.saveAlbumFile("jp", "1001", "catalog.json", albumJSON)
	p.corpus.saveTrackFile("2001", "dispatch.plist", []byte(`<?xml version="1.0"?><plist><dict><key>songList</key><array><dict><key>hls-playlist-url</key><string>https://aod.itunes.apple.com/t1-hi.m3u8</string></dict></array></dict></plist>`))
	p.corpus.saveTrackFile("2001", "syllable-lyrics.json", []byte(`{"data":[{"id":"2001","attributes":{"ttml":"<tt></tt>"}}]}`))

	// Seed an artwork object at 5000x5000 and verify 600x600 falls back cleanly.
	artReq, _ := http.NewRequest(http.MethodGet, "https://is1-ssl.mzstatic.com/image/thumb/Music1/v4/aa/bb/cc/cover.jpg/5000x5000bb.jpg", nil)
	bodyPath, metaPath := p.paths(cacheKey(artReq))
	if err := writeFileAtomic(bodyPath, []byte("FAKEJPEGDATA"), 0o644); err != nil {
		t.Fatal(err)
	}
	metaRaw, _ := json.Marshal(entry{Key: cacheKey(artReq), Status: http.StatusOK, Header: http.Header{"Content-Type": []string{"image/jpeg"}}})
	if err := writeFileAtomic(metaPath, metaRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	stem, ok := artworkStem(artReq.URL)
	if !ok {
		t.Fatal("expected artworkStem match")
	}
	p.corpus.saveArtworkStem(stem, cacheKey(artReq))

	call := func(method, rawURL, body string, hdr map[string]string) *httptest.ResponseRecorder {
		req, _ := http.NewRequest(method, rawURL, strings.NewReader(body))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		p.handle(rec, req)
		return rec
	}

	// 1. Offline auth & token endpoints
	if rec := call(http.MethodGet, "https://music.apple.com/assets/index-offline.js", "", nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "eyJ") {
		t.Fatalf("web token js failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "https://sf-api-token-service.itunes.apple.com/apiToken?clientId=musicAndroid&version=1", "", nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"token"`) {
		t.Fatalf("apiToken failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/createMusicToken", "{}", map[string]string{"X-Apple-Store-Front": "143462-9,29"}); rec.Code != 200 || !strings.Contains(rec.Body.String(), "offline_replay_mut_jp") {
		t.Fatalf("createMusicToken failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodGet, "https://amp-api.music.apple.com/v1/me/storefront", "", map[string]string{"Media-User-Token": "offline_replay_mut_jp_0000"}); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"id":"jp"`) {
		t.Fatalf("me/storefront failed: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Cross-version batch songs assembly regardless of ordering or query params
	rec := call(http.MethodGet, "https://amp-api-edge.music.apple.com/v1/catalog/jp/songs?ids=2002,2001&extend=extendedAssetUrls&foo=bar", "", nil)
	if rec.Code != 200 {
		t.Fatalf("batch songs status = %d: %s", rec.Code, rec.Body.String())
	}
	var batch struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &batch); err != nil || len(batch.Data) != 2 || batch.Data[0].ID != "2002" || batch.Data[1].ID != "2001" {
		t.Fatalf("unexpected batch response: %s", rec.Body.String())
	}

	// 3. Dynamic virtual stress playlist with pagination
	vplRec := call(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/playlists/pl.virtual-stress-150", "", nil)
	if vplRec.Code != 200 || !strings.Contains(vplRec.Body.String(), "offset=100") {
		t.Fatalf("virtual playlist page 1 failed: %d %s", vplRec.Code, vplRec.Body.String())
	}
	vplP2 := call(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/playlists/pl.virtual-stress-150/tracks?offset=100&limit=100", "", nil)
	if vplP2.Code != 200 {
		t.Fatalf("virtual playlist page 2 status = %d", vplP2.Code)
	}
	var p2 struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(vplP2.Body.Bytes(), &p2); err != nil || len(p2.Data) != 50 {
		t.Fatalf("virtual playlist page 2 len = %d, want 50", len(p2.Data))
	}

	// 4. subPlaybackDispatch keyed by salableAdamId (recorded + catalog-synthesized) + 3076 refusal rule
	dispatchReq := `<plist><dict><key>guid</key><string>RANDOM-GUID</string><key>salableAdamId</key><string>2001</string><key>sbsync</key><string>EPHEMERAL</string></dict></plist>`
	if dRec := call(http.MethodPost, "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/subPlaybackDispatch", dispatchReq, map[string]string{"X-Apple-Store-Front": "143462-9,29"}); dRec.Code != 200 || !strings.Contains(dRec.Body.String(), "t1-hi.m3u8") {
		t.Fatalf("dispatch replay failed: %d %s", dRec.Code, dRec.Body.String())
	}
	// Track 2002 has no recorded dispatch.plist, so FakeAM synthesizes one from enhancedHls.
	dispatchReq2 := `<plist><dict><key>salableAdamId</key><string>2002</string></dict></plist>`
	if dRec := call(http.MethodPost, "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/subPlaybackDispatch", dispatchReq2, map[string]string{"X-Apple-Store-Front": "143462-9,29"}); dRec.Code != 200 || !strings.Contains(dRec.Body.String(), "t2.m3u8") {
		t.Fatalf("synthesized dispatch replay failed: %d %s", dRec.Code, dRec.Body.String())
	}

	p.corpus.setEdgeRules(edgeRules{
		Refuse3076:         map[string][]string{"us": {"2001"}},
		PartialUnavailable: map[string][]string{"1001": {"2002"}},
	})
	if dRec := call(http.MethodPost, "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/subPlaybackDispatch", dispatchReq, map[string]string{"X-Apple-Store-Front": "143441-1,29"}); dRec.Code != 200 || !strings.Contains(dRec.Body.String(), "<string>3076</string>") {
		t.Fatalf("3076 refusal rule failed: %d %s", dRec.Code, dRec.Body.String())
	}
	albRec := call(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/albums/1001", "", nil)
	if albRec.Code != 200 || !strings.Contains(albRec.Body.String(), "t1.m3u8") || strings.Contains(albRec.Body.String(), "t2.m3u8") {
		t.Fatalf("partial_unavailable failed: %d %s", albRec.Code, albRec.Body.String())
	}

	// 5. Artwork dimension fallback
	if cRec := call(http.MethodGet, "https://is1-ssl.mzstatic.com/image/thumb/Music1/v4/aa/bb/cc/cover.jpg/600x600bb.jpg", "", nil); cRec.Code != 200 || cRec.Body.String() != "FAKEJPEGDATA" {
		t.Fatalf("artwork fallback failed: %d %q", cRec.Code, cRec.Body.String())
	}

	// 6. Lyrics hit and known-track missing-lyrics 404
	if lRec := call(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/songs/2001/syllable-lyrics", "", nil); lRec.Code != 200 {
		t.Fatalf("syllable lyrics hit failed: %d", lRec.Code)
	}
	if lRec := call(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/songs/2002/syllable-lyrics", "", nil); lRec.Code != 404 {
		t.Fatalf("known song missing lyrics should return 404, got %d", lRec.Code)
	}
}

func TestFaultInjectionStatusAndStallCancel(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p, err := newProxyWithOptions(proxyOptions{
		Dir:    dir,
		Mode:   modeReplay,
		Strict: true,
		FakeAM: true,
		NetProfile: netProfile{
			StatusFaults: []statusFaultRule{
				{HostPattern: "aod.*", StatusCode: http.StatusTooManyRequests, RetryAfter: "1", FailFirstN: 2},
			},
			Stall: &stallConfig{
				HostPattern: "aod.*",
				EveryN:      1,
				AfterBytes:  1024,
				DurationMS:  5000,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed a 128 KiB cached object.
	req, _ := http.NewRequest(http.MethodGet, "https://aod.itunes.apple.com/track.mp4", nil)
	bodyPath, metaPath := p.paths(cacheKey(req))
	if err := writeFileAtomic(bodyPath, bytes.Repeat([]byte("A"), 128<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	metaRaw, _ := json.Marshal(entry{Key: cacheKey(req), Status: http.StatusOK, Header: http.Header{"Content-Type": []string{"video/mp4"}}})
	if err := writeFileAtomic(metaPath, metaRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	// First two requests must return 429 with Retry-After.
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		r, _ := http.NewRequest(http.MethodGet, "https://aod.itunes.apple.com/track.mp4", nil)
		p.handle(rec, r)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
			t.Fatalf("attempt %d: got %d Retry-After=%q, want 429/1", i+1, rec.Code, rec.Header().Get("Retry-After"))
		}
	}

	// Third request enters the 0 B/s stall after 1024 bytes and aborts promptly
	// when the client cancels its context (as a hedged Range worker does).
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://aod.itunes.apple.com/track.mp4", nil)
	rec := httptest.NewRecorder()
	start := time.Now()
	p.handle(rec, r)
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("stalled read did not honor context cancel promptly: %v", elapsed)
	}
	faults := p.net.faultSnapshot()
	if faults["status_429"] != 2 || faults["stall_entered"] != 1 || faults["stall_aborted"] != 1 || faults["stall_hedged_superseded"] != 0 {
		t.Fatalf("unexpected fault counts: %+v", faults)
	}
}

func TestRecordCoalescesConcurrentRangeRequests(t *testing.T) {
	t.Parallel()
	payload := make([]byte, 256<<10)
	for i := range payload {
		payload[i] = byte(i * 31)
	}
	var originHits atomic.Int64
	originStarted := make(chan struct{}, 1)
	releaseOrigin := make(chan struct{})
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHits.Add(1)
		if r.Header.Get("Range") != "" {
			t.Errorf("expected coalesced full-object fetch without Range, got %q", r.Header.Get("Range"))
		}
		select {
		case originStarted <- struct{}{}:
		default:
		}
		<-releaseOrigin
		w.Header().Set("Content-Type", "audio/mp4")
		_, _ = w.Write(payload)
	}))
	defer origin.Close()

	dir := t.TempDir()
	p, err := newProxyWithOptions(proxyOptions{Dir: dir, Mode: modeRecord, FakeAM: true})
	if err != nil {
		t.Fatal(err)
	}
	p.origin = origin.Client()
	_, client := proxyClient(t, p)

	const chunks = 4
	chunkSize := len(payload) / chunks
	var wg sync.WaitGroup
	errs := make(chan error, chunks)
	for i := 0; i < chunks; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			start := idx * chunkSize
			end := start + chunkSize - 1
			req, _ := http.NewRequest(http.MethodGet, origin.URL+"/alac.mp4", nil)
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
			resp, err := client.Do(req)
			if err != nil {
				errs <- err
				return
			}
			defer resp.Body.Close()
			got, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(got, payload[start:end+1]) {
				errs <- fmt.Errorf("chunk %d: status=%d len=%d", idx, resp.StatusCode, len(got))
			}
		}(i)
	}
	<-originStarted
	close(releaseOrigin)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if originHits.Load() != 1 {
		t.Fatalf("originHits = %d, want 1 coalesced full fetch", originHits.Load())
	}

	// Reload strictly offline in a fresh proxy and verify full replay without origin.
	origin.Close()
	p2, err := newProxyWithOptions(proxyOptions{Dir: dir, Mode: modeReplay, Strict: true, FakeAM: true})
	if err != nil {
		t.Fatal(err)
	}
	_, client2 := proxyClient(t, p2)
	req, _ := http.NewRequest(http.MethodGet, origin.URL+"/alac.mp4", nil)
	req.Header.Set("Range", "bytes=1000-1999")
	resp, err := client2.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(got, payload[1000:2000]) {
		t.Fatalf("strict offline range replay failed: status=%d len=%d", resp.StatusCode, len(got))
	}
}

func TestRecordGzipAMPIngestionAndAugment(t *testing.T) {
	t.Parallel()
	albumBody := `{"data":[{"id":"999","type":"albums","attributes":{"name":"Gzip Album"},"relationships":{"tracks":{"data":[{"id":"9991","type":"songs","attributes":{"name":"Gzip Song"}}]}}}]}`
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write([]byte(albumBody))
	_ = gz.Close()

	var originHits atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(gzBuf.Bytes())
	}))
	defer origin.Close()

	dir := t.TempDir()
	p, err := newProxyWithOptions(proxyOptions{Dir: dir, Mode: modeRecord, FakeAM: true})
	if err != nil {
		t.Fatal(err)
	}
	// Route proxy origin client to local test server while keeping Apple host in req.URL.
	originURL, _ := url.Parse(origin.URL)
	p.origin = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			clone := r.Clone(r.Context())
			clone.URL.Scheme = originURL.Scheme
			clone.URL.Host = originURL.Host
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}

	req, _ := http.NewRequest(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/albums/999?include=tracks", nil)
	rec := httptest.NewRecorder()
	p.handle(rec, req)
	if rec.Code != 200 || originHits.Load() != 1 {
		t.Fatalf("record failed: code=%d hits=%d", rec.Code, originHits.Load())
	}

	// Reopen in augment mode and query the embedded song by ID with different query params;
	// structured corpus must answer without dialing origin again.
	pAug, err := newProxyWithOptions(proxyOptions{Dir: dir, Mode: modeAugment, FakeAM: true})
	if err != nil {
		t.Fatal(err)
	}
	pAug.origin = p.origin
	req2, _ := http.NewRequest(http.MethodGet, "https://amp-api-edge.music.apple.com/v1/catalog/jp/songs?ids=9991&extend=extendedAssetUrls", nil)
	rec2 := httptest.NewRecorder()
	pAug.handle(rec2, req2)
	if rec2.Code != 200 || !strings.Contains(rec2.Body.String(), "Gzip Song") {
		t.Fatalf("augment structured lookup failed: code=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if originHits.Load() != 1 {
		t.Fatalf("augment dialed origin on already-indexed song: hits=%d", originHits.Load())
	}

	// Augment mode must NOT cross-storefront fallback albums or fabricate 404
	// for missing lyrics — both must dial origin to record authentic responses.
	reqCN, _ := http.NewRequest(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/cn/albums/999", nil)
	recCN := httptest.NewRecorder()
	pAug.handle(recCN, reqCN)
	if originHits.Load() != 2 {
		t.Fatalf("augment should fetch cn/999 from origin rather than falling back to jp: hits=%d", originHits.Load())
	}
	reqLyr, _ := http.NewRequest(http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/songs/9991/syllable-lyrics", nil)
	recLyr := httptest.NewRecorder()
	pAug.handle(recLyr, reqLyr)
	if originHits.Load() != 3 {
		t.Fatalf("augment should fetch unrecorded lyrics from origin rather than returning 404: hits=%d", originHits.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
