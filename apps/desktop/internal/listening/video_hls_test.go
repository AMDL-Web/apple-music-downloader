//go:build !js

package listening

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/SyngUp/amcore-hiro-go/hls"

	"amdl/internal/mvstream"
)

func TestPrerollBudgetAndExpiry(t *testing.T) {
	t.Parallel()
	window := &videoPreroll{budget: 2}
	var reads [5]int
	fetch := func(_ context.Context, i int) ([]byte, error) {
		reads[i]++
		switch i {
		case 3:
			return make([]byte, 1, 3), nil
		case 4:
			// Expiry races with completion of an already admitted request.
			window.expire()
		}
		return []byte{byte(i)}, nil
	}
	for _, i := range []int{0, 1, 1, 3, 3, 2, 1, 0, 4, 4, 0} {
		if _, err := window.read(t.Context(), i, fetch); err != nil {
			t.Fatal(err)
		}
	}
	if reads != [5]int{3, 1, 1, 2, 2} || len(window.parts) != 0 {
		t.Fatalf("unexpected fetches %v; retained %d parts", reads, len(window.parts))
	}
}

func TestHLSLoopbackSeekAndStop(t *testing.T) {
	t.Parallel()
	var init bytes.Buffer
	if err := mp4.CreateEmptyInit().Encode(&init); err != nil {
		t.Fatal(err)
	}
	const limit = 4
	started := make(chan struct{}, limit+2)
	var reads atomic.Int32
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/init":
			_, _ = w.Write(init.Bytes())
		case "/last":
			reads.Add(1)
			_, _ = w.Write([]byte("last"))
		case "/blocked":
			started <- struct{}{}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer cdn.Close()
	tr := mvstream.Track{Codec: "avc1.640028", Init: mvstream.Piece{URL: cdn.URL + "/init"},
		Segments: []mvstream.Piece{{URL: cdn.URL + "/blocked", Duration: 6}, {URL: cdn.URL + "/last", Duration: 2.25}}}
	audio := mvstream.Track{Codec: "mp4a.40.2", Init: mvstream.Piece{URL: cdn.URL + "/init"},
		Segments: []mvstream.Piece{
			{URL: cdn.URL + "/blocked", Duration: 6},
			{URL: cdn.URL + "/last", Duration: 2.25},
			{URL: cdn.URL + "/blocked", Duration: 6},
			{URL: cdn.URL + "/blocked", Duration: 6},
			{URL: cdn.URL + "/blocked", Duration: 6},
			{URL: cdn.URL + "/blocked", Duration: 6},
			{URL: cdn.URL + "/blocked", Duration: 6},
		}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	u, stop, err := StartHLSVideoLoopback(ctx, ResolvedVideo{HLS: &mvstream.Plan{Video: tr, Audio: audio, Bandwidth: 1000000}})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	base := strings.TrimSuffix(u, "master.m3u8")
	hc := &http.Client{Timeout: 5 * time.Second}
	get := func(url string) string {
		t.Helper()
		resp, err := hc.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 || bytes.Contains(data, []byte(cdn.URL)) {
			t.Fatalf("bad loopback response: status=%d err=%v", resp.StatusCode, err)
		}
		return string(data)
	}
	master, err := hls.ParseMasterPlaylist(get(u), u)
	if err != nil || len(master.Variants) != 1 || len(master.AudioRenditions("")) != 1 {
		t.Fatalf("master: %v", err)
	}
	v := master.Variants[0]
	pl, err := hls.ParseEncryptedMediaPlaylist(get(v.URI), v.URI)
	if err != nil || !pl.EndList || len(pl.Segments) != 2 || pl.Duration != 8.25 || get(pl.Segments[1].URI) != "last" {
		t.Fatalf("seekable VOD: %v", err)
	}
	if get(pl.Segments[1].URI) != "last" || reads.Load() != 1 {
		t.Fatal("preroll seek fetched the same video segment twice")
	}
	if get(base+"audio/1.m4s") != "last" || reads.Load() != 2 {
		t.Fatal("video bytes reused for audio")
	}
	var wg sync.WaitGroup
	for _, segIdx := range []int{0, 2, 3, 4, 5, 6} {
		idx := segIdx
		wg.Go(func() {
			resp, err := hc.Get(base + "audio/" + strconv.Itoa(idx) + ".m4s")
			if err == nil {
				resp.Body.Close()
			}
		})
	}
	for range limit {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("did not fill segment window")
		}
	}
	cancel()
	stop()
	wg.Wait()
	if len(started) != 0 {
		t.Fatal("exceeded bounded CDN window")
	}
	if resp, err := hc.Get(u); err == nil {
		resp.Body.Close()
		t.Fatal("loopback still open after cancellation")
	}
}

func TestHLSLoopbackStartAtPrefetchAndSingleflight(t *testing.T) {
	t.Parallel()
	var init bytes.Buffer
	if err := mp4.CreateEmptyInit().Encode(&init); err != nil {
		t.Fatal(err)
	}
	var seg0Hits, seg1VideoHits, seg1AudioHits atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/init":
			_, _ = w.Write(init.Bytes())
		case "/v0", "/a0":
			seg0Hits.Add(1)
			_, _ = w.Write([]byte("seg0"))
		case "/v1":
			seg1VideoHits.Add(1)
			started <- struct{}{}
			<-release
			_, _ = w.Write([]byte("video-seg1"))
		case "/a1":
			seg1AudioHits.Add(1)
			started <- struct{}{}
			<-release
			_, _ = w.Write([]byte("audio-seg1"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer cdn.Close()

	plan := &mvstream.Plan{
		Bandwidth: 4_000_000,
		Video: mvstream.Track{
			Codec: "hvc1.1.6.L120.90",
			Init:  mvstream.Piece{URL: cdn.URL + "/init"},
			Segments: []mvstream.Piece{
				{URL: cdn.URL + "/v0", Duration: 6},
				{URL: cdn.URL + "/v1", Duration: 6},
			},
		},
		Audio: mvstream.Track{
			Codec: "mp4a.40.2",
			Init:  mvstream.Piece{URL: cdn.URL + "/init"},
			Segments: []mvstream.Piece{
				{URL: cdn.URL + "/a0", Duration: 6},
				{URL: cdn.URL + "/a1", Duration: 6},
			},
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	u, stop, err := StartHLSVideoLoopback(ctx, ResolvedVideo{
		HLS:     plan,
		StartAt: 7500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	// Both background prefetches (video seg 1 + audio seg 1) should kick off immediately.
	for range 2 {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("target segments were not prefetched")
		}
	}

	hc := &http.Client{Timeout: 5 * time.Second}
	get := func(target string) string {
		t.Helper()
		resp, err := hc.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status=%d err=%v", target, resp.StatusCode, err)
		}
		return string(b)
	}
	masterBody := get(u)
	if !strings.Contains(masterBody, "#EXT-X-START:TIME-OFFSET=7.500,PRECISE=YES") {
		t.Fatalf("master missing #EXT-X-START:\n%s", masterBody)
	}
	base := strings.TrimSuffix(u, "master.m3u8")
	videoBody := get(base + "video/index.m3u8")
	if !strings.Contains(videoBody, "#EXT-X-START:TIME-OFFSET=7.500,PRECISE=YES") {
		t.Fatalf("video playlist missing #EXT-X-START:\n%s", videoBody)
	}

	// Concurrent client fetches for video/1.m4s must join the in-flight prefetch.
	var wg sync.WaitGroup
	got := make([]string, 3)
	for i := range got {
		idx := i
		wg.Go(func() {
			got[idx] = get(base + "video/1.m4s")
		})
	}
	close(release)
	wg.Wait()
	for i, body := range got {
		if body != "video-seg1" {
			t.Fatalf("caller %d got %q, want video-seg1", i, body)
		}
	}
	if gotAudio := get(base + "audio/1.m4s"); gotAudio != "audio-seg1" {
		t.Fatalf("audio/1.m4s got %q, want audio-seg1", gotAudio)
	}
	if seg0Hits.Load() != 0 {
		t.Fatalf("segment 0 fetched %d times during mid-playback switch, want 0", seg0Hits.Load())
	}
	if seg1VideoHits.Load() != 1 || seg1AudioHits.Load() != 1 {
		t.Fatalf("singleflight broken: video hits=%d audio hits=%d, want 1 each", seg1VideoHits.Load(), seg1AudioHits.Load())
	}
}
