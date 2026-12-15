package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/schedule"
)

func TestMediaCDNSwitchValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		rates     []float64
		want, top string
	}{
		{"two consistent wins", []float64{11, 10, 9, 10, 9, 11}, "passed", "fast"},
		{"DNS faster second time", []float64{25, 10, 14, 23, 11, 22}, "rejected", "current"},
		{"original within margin", []float64{18, 17, 10, 12, 10, 27}, "rejected", "current"},
		{"incomplete baseline", []float64{20, 0}, "unavailable", ""},
		{"incomplete challenger", []float64{22, 10, 12, 12, 10, 0}, "unavailable", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := newMediaCDNOptimizer()
			s := &Server{mediaCDNOpt: o}
			o.resolveValidation = func(context.Context, uint64, mediaCDNProbeAsset, mediaCDNProbeAsset) []mediaCDNProbeAsset {
				return []mediaCDNProbeAsset{{Label: "A"}, {Label: "B"}, {Label: "C"}, {Label: "D"}}
			}
			var order []string
			o.benchValidation = func(ctx context.Context, tracks []mediaCDNProbeAsset, ips []netip.Addr, target int64) (float64, map[string][]netip.Addr) {
				if _, ok := ctx.Deadline(); !ok || target != 4<<20 || len(tracks) != 4 || tracks[0].Label != "A" || tracks[1].Label != "B" {
					t.Fatalf("inconsistent validation trial: %v %d", tracks, target)
				}
				order = append(order, fmt.Sprint(ips))
				return tc.rates[len(order)-1], nil
			}
			ranked := []MediaCDNPreset{
				{ID: "fast", Value: "192.0.2.1", PoolMBps: 20, Recommended: true},
				{ID: "current", Value: "192.0.2.2", PoolMBps: 9},
				{ID: "dns", PoolMBps: 10},
				{ID: "stable", Value: "192.0.2.3", PoolMBps: 5},
			}
			last := -1
			check := s.validateMediaCDNSwitch(t.Context(), o, 0, mediaCDNProbeAsset{}, mediaCDNProbeAsset{}, ranked, func(done, total int) {
				if total != 6 || done != last+1 {
					t.Fatalf("invalid progress after %d: %d/%d", last, done, total)
				}
				last = done
			})
			wantOrder := []string{"[192.0.2.1]", "[192.0.2.2]", "[]", "[]", "[192.0.2.2]", "[192.0.2.1]"}
			if check.status != tc.want || last != len(tc.rates) || !slices.Equal(order, wantOrder[:last]) {
				t.Fatalf("check=%+v order=%v", check, order)
			}
			for i, p := range ranked {
				if p.Recommended != (i == 0 && tc.top != "") || (p.Recommended && p.ID != tc.top) {
					t.Fatalf("wrong recommendation: %+v", ranked)
				}
				if i < 3 && tc.want != "unavailable" && len(p.ValidationMBps) != 2 {
					t.Fatalf("missing paired rates: %+v", p)
				}
			}
		})
	}
}

func TestMediaCDNValidationTrackIdentity(t *testing.T) {
	t.Parallel()
	hot := mediaCDNProbeAsset{TrackID: "1", ISRC: "A", URL: "https://aod.itunes.apple.com/path/one.mp4?sig=first"}
	for _, dup := range []mediaCDNProbeAsset{
		{TrackID: "1"}, {TrackID: "2", ISRC: "A"}, {URL: "https://aod.itunes.apple.com/path/one.mp4?sig=second"},
	} {
		if !sameMediaCDNTrack(hot, dup) {
			t.Fatal("reused a previous track")
		}
	}
	if sameMediaCDNTrack(hot, mediaCDNProbeAsset{URL: "https://aod.itunes.apple.com/path/two.mp4"}) {
		t.Fatal("distinct objects collapsed")
	}
}

func TestMediaCDNParallelSampler(t *testing.T) {
	t.Parallel()
	// The four primary requests must overlap, even when only one extra
	// Range stream fits. Both the successful and failed batch must drain.
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("fail=", fail), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			started := map[string]bool{}
			ready := make(chan struct{})
			payload := make([]byte, 20<<20)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				if !started[r.URL.Path] {
					started[r.URL.Path] = true
					if len(started) == 4 {
						close(ready)
					}
				}
				mu.Unlock()
				select {
				case <-ready:
				case <-r.Context().Done():
					return
				}
				if fail {
					if r.URL.Path == "/a" {
						http.Error(w, "gone", http.StatusNotFound)
					} else {
						<-r.Context().Done()
					}
					return
				}
				w.Header().Set("ETag", `"media"`)
				http.ServeContent(w, r, "song.mp4", time.Time{}, bytes.NewReader(payload))
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			extra := schedule.NewSemaphore(1)
			budget := cdnhttp.NewByteBudget(512 << 10)
			client := server.Client()
			tracker := &mediaCDNPeerTracker{base: client.Transport}
			client.Transport = tracker
			dl := cdnhttp.NewSegmentedDownloader(cdnhttp.SegmentedOptions{
				Client: client, ChunkBytes: 512 << 10, ExtraConns: extra, ByteBudget: budget, SyncEvery: -1,
			})
			tracks := []mediaCDNProbeAsset{{URL: server.URL + "/a"}, {URL: server.URL + "/b"}, {URL: server.URL + "/c"}, {URL: server.URL + "/d"}}
			speed := sampleMediaCDNTracks(ctx, dl, tracks, 2<<20)
			if (speed > 0) == fail || ctx.Err() != nil || extra.Load() != 0 || budget.Available() != budget.Capacity() {
				t.Fatalf("speed=%v err=%v permits=%d bytes=%d", speed, ctx.Err(), extra.Load(), budget.Available())
			}
			if !fail {
				if peers := tracker.snapshot(); !hasValidatedDNSPeers(tracks, peers) {
					t.Fatalf("peer tracker missed validation host peers: %+v", peers)
				}
			}
			cancel()
			if sampleMediaCDNTracks(ctx, dl, tracks, 2<<20) != 0 {
				t.Fatal("cancelled batch accepted")
			}
		})
	}
}
