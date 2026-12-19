//go:build !js

package listening

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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
	audio := tr
	audio.Codec = "mp4a.40.2"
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
	for range limit + 2 {
		wg.Go(func() {
			resp, err := hc.Get(base + "audio/0.m4s")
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
