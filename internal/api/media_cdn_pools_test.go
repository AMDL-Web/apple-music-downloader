package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
)

func TestMediaCDNPoolSelection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		dns, current, challenger []float64
		want                     string
	}{
		{"retain original within margin", []float64{50, 52, 54}, []float64{49, 49, 49}, []float64{51, 52, 53}, "current"},
		{"long stall outweighs two wins", []float64{40, 40, 40}, nil, []float64{52, 4, 52}, "dns"},
		{"one spike", []float64{30, 31, 32}, []float64{40, 41, 42}, []float64{85, 40, 39}, "current"},
		{"median inflated by a single paired win", []float64{20, 40, 60}, nil, []float64{21, 56, 61}, "dns"},
		{"prefer DNS to a marginally faster pin", []float64{50, 50, 50}, []float64{31, 32, 33}, []float64{53, 54, 53}, "dns"},
		{"exact sustained ten percent", []float64{39, 40, 40}, []float64{40, 40, 40}, []float64{44, 44, 43}, "fast"},
		{"failed challenger sample", []float64{30, 31, 32}, nil, []float64{50, 0, 55}, "dns"},
		{"failed DNS challenger sample", []float64{50, 0, 55}, []float64{30, 31, 32}, []float64{25, 26, 27}, "current"},
		{"recover when original fails", []float64{30, 31, 32}, []float64{0, 0, 0}, []float64{23, 22, 25}, "dns"},
		{"no evidence", []float64{0, 0, 0}, nil, []float64{0, 20, 0}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pools := []MediaCDNPreset{{ID: "dns", Samples: tc.dns}}
			original := 0
			if tc.current != nil {
				pools = append(pools, MediaCDNPreset{ID: "current", Samples: tc.current})
				original = 1
			}
			pools = append(pools, MediaCDNPreset{ID: "fast", Samples: tc.challenger})
			got := rankMediaCDNPools(pools, original)
			var rec string
			for i, p := range got {
				if p.Recommended {
					if i != 0 {
						t.Fatalf("extra recommendation: %+v", got)
					}
					rec = p.ID
				}
			}
			if rec != tc.want {
				t.Fatalf("got %q, want %q: %+v", rec, tc.want, got)
			}
		})
	}
}

func TestMediaCDNPoolComparisonOrderAndBounds(t *testing.T) {
	t.Parallel()
	var order []string
	var progress []int
	proposals := []MediaCDNPreset{
		{ID: "subnet", IPs: []string{"192.0.2.2", "192.0.2.1"}, Value: "192.0.2.2,192.0.2.1", PeakMBps: 3.2},
		{ID: "fast", IPs: []string{"192.0.2.3"}, Value: "192.0.2.3", PeakMBps: 2},
	}
	track := mediaCDNProbeAsset{Label: "chart"}
	got := compareMediaCDNPools(t.Context(), track, "192.0.2.1,192.0.2.2", proposals,
		func(ctx context.Context, asset mediaCDNProbeAsset, ips []netip.Addr, target int64) float64 {
			if asset.Label != track.Label {
				t.Fatalf("different tracks in one round: %q", asset.Label)
			}
			if _, ok := ctx.Deadline(); !ok || target != 4<<20 {
				t.Fatalf("unbounded trial or unequal samples: %d", target)
			}
			order = append(order, fmt.Sprint(ips))
			return []float64{1, 3, 2}[len(ips)]
		}, func(done, total int) {
			if total != 9 {
				t.Fatalf("duplicate route benchmarked: %d trials", total)
			}
			progress = append(progress, done)
		})
	if len(got) != 3 || got[0].ID != "fast" || got[0].PoolMBps != 3 || got[1].ID != "current" || got[2].ID != "dns" {
		t.Fatalf("unexpected results: %+v", got)
	}
	if !slices.Equal(progress, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}) {
		t.Fatalf("progress regressed: %v", progress)
	}
	if order[0] == order[3] || order[0] == order[6] || order[3] == order[6] {
		t.Fatalf("unchanged starting order: %v", order)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	got = compareMediaCDNPools(ctx, track, "", proposals, func(context.Context, mediaCDNProbeAsset, []netip.Addr, int64) float64 {
		calls++
		cancel()
		return 100
	}, func(int, int) {})
	if calls != 1 || len(got) > 0 {
		t.Fatalf("cancelled run proceeded: %d, %+v", calls, got)
	}
}

func TestMediaCDNPoolSample(t *testing.T) {
	t.Parallel()
	// The real downloader must see a range-capable object, stop at the
	// aggregate target, and never treat a truncated response as successful.
	payload := make([]byte, 24<<20)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/short" {
			w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
			_, _ = w.Write(payload[:1<<16])
			return
		}
		w.Header().Set("ETag", `"sample"`)
		if r.Header.Get("Range") == "" {
			// Hold the primary body open. Only out-of-order Range streams
			// can reach the sample target and cancel this request.
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, "song.mp4", time.Time{}, bytes.NewReader(payload))
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if speed := sampleMediaCDNPool(ctx, ts.Client(), ts.URL, 2<<20); speed <= 0 {
		t.Fatal("aggregate Range progress did not finish the sample")
	}
	if speed := sampleMediaCDNPool(ctx, ts.Client(), ts.URL+"/short", 2<<20); speed != 0 {
		t.Fatalf("truncated response counted at %f", speed)
	}
	cancel()
	if speed := sampleMediaCDNPool(ctx, ts.Client(), ts.URL, 2<<20); speed != 0 {
		t.Fatalf("cancelled response counted at %f", speed)
	}
}

func TestMediaCDNOptimizeExplicitDNS(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := config.Default()
		cfg.Download.MediaCDNIP = "192.0.2.1"
		s := newServer(t, Deps{Config: config.NewStore(cfg)})
		s.mediaCDNOpt.network = func(netip.Addr) mediaCDNNetwork {
			return mediaCDNNetwork{v4: netip.MustParseAddr("192.0.2.1")}
		}
		s.mediaCDNOpt.lookupDNS = func(context.Context, string) []netip.Addr { return nil }
		input := make(chan string, 1)
		s.mediaCDNOpt.discover = func(_ context.Context, current string) []mediaCDNCandidate {
			input <- current
			return nil
		}
		path := "/api/v1/config/media-cdn/optimize"
		if rec := requestJSON(t, s.Routes(), http.MethodPost, path, `{"current_value":"oops"}`); rec.Code != 422 {
			t.Fatal(rec.Code)
		}
		if rec := requestJSON(t, s.Routes(), http.MethodPost, path, `{"current_value":""}`); rec.Code != 202 {
			t.Fatal(rec.Code)
		}
		select {
		case val := <-input:
			if val != "" || s.currentConfig().Download.MediaCDNIP != cfg.Download.MediaCDNIP {
				t.Fatal("explicit DNS replaced by saved value or persisted")
			}
		case <-time.After(time.Second):
			t.Fatal("optimizer not started")
		}
		synctest.Wait()
	})
}

func TestMediaCDNFailedControlStaysVisible(t *testing.T) {
	t.Parallel()
	got := rankMediaCDNPools([]MediaCDNPreset{
		{ID: "dns", Samples: []float64{0, 18, 0}},
		{ID: "current", Samples: []float64{31, 32, 31}},
		{ID: "balanced", Samples: []float64{35, 30, 36}},
		{ID: "fast", Samples: []float64{33, 30, 46}},
	}, 1)
	if len(got) != 4 || got[3].ID != "fast" || got[0].ID != "balanced" || !got[0].Recommended || got[1].ID != "current" ||
		got[2].ID != "dns" || got[2].Recommended || !slices.Equal(got[2].Samples, []float64{0, 18, 0}) {
		t.Fatalf("failed control or alternative was lost or misranked: %+v", got)
	}
}

func TestMediaCDNPairAlternates(t *testing.T) {
	t.Parallel()
	var order []int
	compareMediaCDNPools(t.Context(), mediaCDNProbeAsset{}, "", []MediaCDNPreset{
		{ID: "single", IPs: []string{"192.0.2.2"}, Value: "192.0.2.2", PeakMBps: 20},
	}, func(_ context.Context, _ mediaCDNProbeAsset, ips []netip.Addr, _ int64) float64 {
		order = append(order, len(ips))
		return 10
	}, func(int, int) {})
	if !slices.Equal(order, []int{0, 1, 1, 0, 0, 1}) {
		t.Fatalf("two routes must alternate who goes first: %v", order)
	}
}

type poolTestRoundTrip func(*http.Request) (*http.Response, error)

func (fn poolTestRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestMediaCDNPoolDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		bytes  int
		cancel bool
		want   float64
	}{
		{"received data", 3 << 20, false, 1},
		{"too little data", 256 << 10, false, 0},
		{"user cancelled", 3 << 20, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				client := &http.Client{Transport: poolTestRoundTrip(func(req *http.Request) (*http.Response, error) {
					r, w := io.Pipe()
					go func() {
						_, _ = w.Write(make([]byte, tc.bytes))
						if tc.cancel {
							cancel()
						}
						<-req.Context().Done()
						_ = w.CloseWithError(req.Context().Err())
					}()
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Length": {"33554432"}}, ContentLength: 32 << 20, Body: r}, nil
				})}
				got := sampleMediaCDNPool(ctx, client, "https://aod.itunes.apple.com/probe", 8<<20)
				if got != tc.want {
					t.Fatalf("rate %g, want %g", got, tc.want)
				}
			})
		})
	}
}

func TestMediaCDNPoolRejectsSmallObject(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: poolTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		const n = 14 << 20
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Length": {fmt.Sprint(n)}}, ContentLength: n, Body: io.NopCloser(bytes.NewReader(make([]byte, n)))}, nil
	})}
	if speed := sampleMediaCDNPool(t.Context(), client, "https://aod.itunes.apple.com/short", 16<<20); speed != 0 {
		t.Fatalf("small single-stream file counted as segmented measurement: %g", speed)
	}
}

func TestMediaCDNPartialTrials(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		got := compareMediaCDNPools(t.Context(), mediaCDNProbeAsset{}, "", []MediaCDNPreset{
			{ID: "single", IPs: []string{"192.0.2.2"}, Value: "192.0.2.2", PeakMBps: 20},
		}, func(ctx context.Context, _ mediaCDNProbeAsset, ips []netip.Addr, target int64) float64 {
			if target != 12<<20 {
				t.Fatalf("unexpected high-speed target: %d", target)
			}
			<-ctx.Done()
			return float64(1 + len(ips))
		}, func(int, int) {})
		if len(got) != 2 || got[0].ID != "single" || !got[0].Recommended ||
			!slices.Equal(got[0].Timeouts, []bool{true, true, true}) {
			t.Fatalf("lost the usable partial measurements: %+v", got)
		}
		// Completion wins a close race at the deadline.
		got[1].Timeouts = []bool{false, true, false}
		if beatsMediaCDNPool(got[0], got[1]) {
			t.Fatal("a timeout counted as a paired win against a completed transfer")
		}
	})
}

func TestMediaCDNHotTrackSkipsSmallObject(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/small", "/large":
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=900000,CODECS=\"alac\"\n%s.m3u8\n", r.URL.Path)
		case "/small.m3u8", "/large.m3u8":
			size := 14 << 20
			if r.URL.Path == "/large.m3u8" {
				size = 24 << 20
			}
			uri := "https://aod.itunes.apple.com" + r.URL.Path + ".mp4"
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-MAP:URI=%q,BYTERANGE=\"2048@0\"\n#EXTINF:180,\n#EXT-X-BYTERANGE:%d@2048\n%s\n#EXT-X-ENDLIST\n", uri, size, uri)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	catalog := &fakeCatalog{t: t, search: &applemusic.SearchResults{Songs: []applemusic.Song{
		{ID: "1", Name: "Quiet", EnhancedHLS: ts.URL + "/small", DurationInMillis: 240000},
		{ID: "2", Name: "Full", EnhancedHLS: ts.URL + "/large", DurationInMillis: 240000},
	}}}
	s := newServer(t, Deps{Catalog: catalog})
	got, err := s.resolveMediaCDNHotProbeAsset(t.Context(), s.mediaCDNOpt, true)
	if err != nil || got.URL != "https://aod.itunes.apple.com/large.m3u8.mp4" {
		t.Fatalf("did not skip the short media object: %q, %v", got.Label, err)
	}
	other, err := s.resolveMediaCDNCatalogAsset(t.Context(), 2, 16<<20)
	if err != nil || other.TrackID != "2" || other.URL != got.URL {
		t.Fatalf("catalog selection stopped at the first undersized object: %q, %v", other.Label, err)
	}
}

func TestMediaCDNPreferLessTransferTimeAmongWinners(t *testing.T) {
	t.Parallel()
	// Both beat DNS consistently. The mixed pool has a slightly higher
	// median, yet its second round costs more than the difference.
	got := rankMediaCDNPools([]MediaCDNPreset{
		{ID: "dns", Samples: []float64{2, 2.4, 13.5}},
		{ID: "fast", Samples: []float64{33.8, 13.9, 30.4}},
		{ID: "single", Samples: []float64{26.1, 29.6, 40.1}},
	}, 0)
	if !(got[0].Recommended && got[0].ID == "single") {
		t.Fatalf("selected a slower overall transfer: %+v", got)
	}
}
