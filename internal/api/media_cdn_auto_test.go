package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/config"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const autoEdge = "192.0.2.2"

func autoCDNServer() *Server {
	s := &Server{cfg: config.NewStore(config.Default()), mediaCDNAuto: newMediaCDNAuto(), mediaCDNOpt: newMediaCDNOptimizer(), logger: quietLogger}
	o := s.mediaCDNAuto.opt
	o.network = func(netip.Addr) mediaCDNNetwork { return mediaCDNNetwork{v4: netip.MustParseAddr("192.0.2.1")} }
	o.discover = func(context.Context, string) []mediaCDNCandidate {
		return []mediaCDNCandidate{{Addr: netip.MustParseAddr(autoEdge)}}
	}
	o.triage = func(context.Context, mediaCDNCandidate) mediaCDNTriageOutcome {
		return mediaCDNTriageOutcome{OK: true, LatencyMS: 3}
	}
	o.resolveHot = func(context.Context, bool) (mediaCDNProbeAsset, error) {
		return mediaCDNProbeAsset{URL: "https://aod.itunes.apple.com/hot"}, nil
	}
	o.resolveCold = func(context.Context, uint64) (mediaCDNProbeAsset, error) { return mediaCDNProbeAsset{}, nil }
	o.bench = func(context.Context, mediaCDNCandidate, mediaCDNProbeAsset, time.Duration) mediaCDNBenchOutcome {
		return mediaCDNBenchOutcome{OK: true, SpeedMBps: 20}
	}
	o.resolveValidation = func(context.Context, uint64, mediaCDNProbeAsset, mediaCDNProbeAsset) []mediaCDNProbeAsset {
		return make([]mediaCDNProbeAsset, mediaCDNValidationTracks)
	}
	rate := func(ips []netip.Addr) float64 {
		if len(ips) == 1 && ips[0].String() == autoEdge {
			return 20
		}
		return 10
	}
	o.benchPool = func(_ context.Context, _ mediaCDNProbeAsset, ips []netip.Addr, _ int64) float64 { return rate(ips) }
	o.benchValidation = func(_ context.Context, _ []mediaCDNProbeAsset, ips []netip.Addr, _ int64) (float64, map[string][]netip.Addr) {
		return rate(ips), nil
	}
	return s
}

func setAutoCDN(t *testing.T, s *Server, body string) {
	t.Helper()
	r := requestJSON(t, s.Routes(), http.MethodPut, "/api/v1/config", body)
	if r.Code != http.StatusOK {
		t.Fatalf("config PUT %d: %s", r.Code, r.Body)
	}
	synctest.Wait()
}

func expectAutoCDN(t *testing.T, s *Server, state, value string) {
	t.Helper()
	synctest.Wait()
	r := requestJSON(t, s.Routes(), http.MethodGet, "/api/v1/config", "")
	var answer struct {
		Status mediaCDNStatus `json:"media_cdn_status"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	st := answer.Status
	if st.State != state || st.EffectiveValue != value || state == "ready" && st.MeasuredAt == nil {
		t.Fatalf("want %q on %q, got %+v", state, value, st)
	}
}

func TestMediaCDNAutoYieldsToTransfers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		o := s.mediaCDNAuto.opt
		discover := o.discover
		var first context.Context
		release := make(chan struct{})
		o.discover = func(ctx context.Context, current string) []mediaCDNCandidate {
			if first == nil {
				first = ctx
				<-release // A resolver that takes time to honor cancellation.
			}
			return discover(ctx, current)
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.RunMediaCDNAuto(ctx)
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":true,"media_cdn_ip":"192.0.2.3"}}`)
		expectAutoCDN(t, s, "testing", "192.0.2.3")
		value, finish := s.BeginMediaCDNTransfer()
		if value != "192.0.2.3" || first.Err() != context.Canceled {
			t.Fatal("foreground transfer did not preempt automatic discovery")
		}
		close(release)
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				value, end := s.BeginMediaCDNTransfer()
				if value != "192.0.2.3" {
					t.Errorf("unverified route: %s", value)
				}
				end(cdnhttp.DownloadResult{}, context.Canceled)
			})
		}
		wg.Wait()
		time.Sleep(time.Minute)
		expectAutoCDN(t, s, "pending", "192.0.2.3")
		finish(cdnhttp.DownloadResult{}, nil)
		time.Sleep(time.Second)
		expectAutoCDN(t, s, "pending", "192.0.2.3")
		time.Sleep(5 * time.Second)
		expectAutoCDN(t, s, "ready", autoEdge)
		if o.runID != 2 || s.currentConfig().Download.MediaCDNIP != "192.0.2.3" || readCDNSnapshot(t, s).State != "idle" {
			t.Fatal("expected one coalesced retest without modifying settings or manual results")
		}
		route, old := s.BeginMediaCDNTransfer()
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":false}}`)
		next, end := s.BeginMediaCDNTransfer()
		if route != autoEdge || next != "192.0.2.3" {
			t.Fatalf("automatic -> manual: %q -> %q", route, next)
		}
		old(cdnhttp.DownloadResult{}, cdnhttp.ErrTransferStalled)
		end(cdnhttp.DownloadResult{}, nil)
		time.Sleep(time.Hour)
		expectAutoCDN(t, s, "", "")
		if o.runID != 2 {
			t.Fatal("worker restarted after disable")
		}
	})
}

func TestMediaCDNAutoNetworkAndIdle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		o := s.mediaCDNAuto.opt
		var source atomic.Value
		source.Store(mediaCDNNetwork{v4: netip.MustParseAddr("192.0.2.5")})
		o.network = func(netip.Addr) mediaCDNNetwork { return source.Load().(mediaCDNNetwork) }
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.RunMediaCDNAuto(ctx)
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":true}}`)
		expectAutoCDN(t, s, "ready", autoEdge)
		source.Store(mediaCDNNetwork{})
		got, end := s.BeginMediaCDNTransfer()
		if got != "" {
			t.Fatal("returned old override during a handoff")
		}
		end(cdnhttp.DownloadResult{}, context.Canceled)
		time.Sleep(20 * time.Second)
		expectAutoCDN(t, s, "offline", "")
		source.Store(mediaCDNNetwork{v4: netip.MustParseAddr("192.0.2.6")})
		time.Sleep(8 * time.Second)
		expectAutoCDN(t, s, "ready", autoEdge)
		time.Sleep(time.Hour)
		expectAutoCDN(t, s, "standby", "")
		if o.runID != 2 {
			t.Fatalf("unexpected idle measurements: %d", o.runID)
		}
		got, end = s.BeginMediaCDNTransfer()
		if got != "" {
			t.Fatal("expired override reused")
		}
		end(cdnhttp.DownloadResult{}, nil)
		time.Sleep(6 * time.Second)
		expectAutoCDN(t, s, "ready", autoEdge)
		if o.runID != 3 {
			t.Fatalf("missing refresh on demand: %d", o.runID)
		}
	})
}

func TestMediaCDNAutoValidationAndCooldown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		o := s.mediaCDNAuto.opt
		validate := o.benchValidation
		o.benchValidation = func(context.Context, []mediaCDNProbeAsset, []netip.Addr, int64) (float64, map[string][]netip.Addr) {
			return 0, nil
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.RunMediaCDNAuto(ctx)
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":true}}`)
		expectAutoCDN(t, s, "unavailable", "")
		if o.snap.Validation != "unavailable" {
			t.Fatalf("wanted short win without validation: %+v", o.snap)
		}
		o.benchValidation = validate
		for range 10 {
			v, done := s.BeginMediaCDNTransfer()
			if v != "" {
				t.Fatal("a short test alone changed the pin")
			}
			done(cdnhttp.DownloadResult{}, nil)
			time.Sleep(6 * time.Second)
		}
		synctest.Wait()
		if o.runID != 1 {
			t.Fatal("retried during cooldown")
		}
		time.Sleep(2 * time.Minute)
		_, done := s.BeginMediaCDNTransfer()
		done(cdnhttp.DownloadResult{}, nil)
		time.Sleep(6 * time.Second)
		expectAutoCDN(t, s, "ready", autoEdge)
		for range 2 {
			_, done = s.BeginMediaCDNTransfer()
			done(cdnhttp.DownloadResult{}, cdnhttp.ErrTransferStalled)
		}
		expectAutoCDN(t, s, "pending", "")
		time.Sleep(6 * time.Second)
		expectAutoCDN(t, s, "ready", autoEdge)
	})
}

func TestMediaCDNAutoStopsWithServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		o := s.mediaCDNAuto.opt
		o.discover = func(ctx context.Context, _ string) []mediaCDNCandidate { <-ctx.Done(); return nil }
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		done := make(chan struct{})
		go func() { defer close(done); s.RunMediaCDNAuto(ctx) }()
		setAutoCDN(t, s, `{"simulate":{"enabled":true},"download":{"media_cdn_auto":true}}`)
		expectAutoCDN(t, s, "simulated", "")
		if o.runID != 0 {
			t.Fatal("network I/O in simulation")
		}
		setAutoCDN(t, s, `{"simulate":{"enabled":false}}`)
		expectAutoCDN(t, s, "testing", "")
		setAutoCDN(t, s, `{"download":{"media_cdn_ip":"192.0.2.3"}}`)
		expectAutoCDN(t, s, "testing", "192.0.2.3")
		if o.runID != 2 || o.snap.CurrentValue != "192.0.2.3" {
			t.Fatal("old control survived manual edit")
		}
		stop()
		<-done
		if o.snap.State != "cancelled" {
			t.Fatal("worker outlived server")
		}
	})
}

func TestMediaCDNAutoRetestsAgainstLiveRoute(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		o := s.mediaCDNAuto.opt
		discover := o.discover
		var controls []string
		o.discover = func(ctx context.Context, current string) []mediaCDNCandidate {
			controls = append(controls, current)
			return discover(ctx, current)
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.RunMediaCDNAuto(ctx)
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":true,"media_cdn_ip":"192.0.2.3"}}`)
		expectAutoCDN(t, s, "ready", autoEdge)
		time.Sleep(3 * time.Minute)
		for _, d := range []time.Duration{1, 1, 1, 3, 3, 3} {
			v, end := s.BeginMediaCDNTransfer()
			if v != autoEdge {
				t.Fatal("a speed sample changed the route")
			}
			time.Sleep(d * time.Second)
			end(cdnhttp.DownloadResult{Written: 16 << 20}, nil)
		}
		expectAutoCDN(t, s, "pending", autoEdge)
		time.Sleep(6 * time.Second)
		expectAutoCDN(t, s, "ready", autoEdge)
		if len(controls) != 2 || controls[0] != "192.0.2.3" || controls[1] != autoEdge {
			t.Fatalf("retest compared the wrong control: %q", controls)
		}
	})
}

func TestMediaCDNAutoWithdrawsChangedDNS(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		o := s.mediaCDNAuto.opt
		var subnet atomic.Value
		subnet.Store([]netip.Addr{netip.MustParseAddr("192.0.2.9"), netip.MustParseAddr("2001:db8::9")})
		o.lookupDNS = func(_ context.Context, _ string) []netip.Addr {
			return subnet.Load().([]netip.Addr)
		}
		rate := func(ips []netip.Addr) float64 {
			if len(ips) == 0 {
				return 30
			}
			return 10
		}
		o.benchPool = func(_ context.Context, _ mediaCDNProbeAsset, ips []netip.Addr, _ int64) float64 { return rate(ips) }
		o.benchValidation = func(_ context.Context, _ []mediaCDNProbeAsset, ips []netip.Addr, _ int64) (float64, map[string][]netip.Addr) {
			if len(ips) == 0 {
				// Only the IPv4 peer actually served the validation trials.
				return rate(ips), map[string][]netip.Addr{mediaCDNProbeHost: {netip.MustParseAddr("192.0.2.9")}}
			}
			return rate(ips), nil
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.RunMediaCDNAuto(ctx)
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":true,"media_cdn_ip":"192.0.2.3"}}`)
		expectAutoCDN(t, s, "ready", "")
		subnet.Store([]netip.Addr{netip.MustParseAddr("192.0.2.253"), netip.MustParseAddr("2001:db8::9")})
		time.Sleep(time.Minute)
		expectAutoCDN(t, s, "ready", "")
		// Dropping the tested IPv4 subnet while keeping the untested IPv6 subnet
		// must withdraw the DNS override instead of keeping it fresh.
		subnet.Store([]netip.Addr{netip.MustParseAddr("203.0.113.20"), netip.MustParseAddr("2001:db8::9")})
		time.Sleep(time.Minute)
		expectAutoCDN(t, s, "standby", "192.0.2.3")
		if o.runID != 1 {
			t.Fatal("DNS rotation started a bandwidth test")
		}
	})
}

func TestMediaCDNAutoPlaylistFailureDropsOverride(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.RunMediaCDNAuto(ctx)
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":true,"media_cdn_ip":"192.0.2.3"}}`)
		expectAutoCDN(t, s, "ready", autoEdge)

		// Non-transport errors (e.g. HTTP 404 or cancellation) keep the override.
		route, report := s.BeginMediaCDNPlaylist()
		if route != autoEdge {
			t.Fatalf("playlist route = %q, want %q", route, autoEdge)
		}
		report(errors.New("download playlist failed: 404 Not Found"))
		report(context.Canceled)
		if got := s.CurrentMediaCDNRoute(); got != autoEdge {
			t.Fatalf("non-transport error dropped route: %q", got)
		}

		// Two consecutive transport errors drop the automatic override back to the
		// saved route without changing the network fingerprint.
		for range 2 {
			r, done := s.BeginMediaCDNPlaylist()
			if r != autoEdge {
				t.Fatalf("unexpected route before threshold: %q", r)
			}
			done(io.ErrUnexpectedEOF)
		}
		if got := s.CurrentMediaCDNRoute(); got != "192.0.2.3" {
			t.Fatalf("route after playlist transport failures = %q, want saved 192.0.2.3", got)
		}
		expectAutoCDN(t, s, "pending", "192.0.2.3")
	})
}

func TestMediaCDNAutoNeverUsesInteractiveDraft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.RunMediaCDNAuto(ctx)
		manual := s.mediaCDNOpt
		manual.network = s.mediaCDNAuto.opt.network
		manual.discover = func(ctx context.Context, _ string) []mediaCDNCandidate { <-ctx.Done(); return nil }
		const path = "/api/v1/config/media-cdn/optimize"
		rec := requestJSON(t, s.Routes(), http.MethodPost, path, `{"current_value":"192.0.2.8"}`)
		if rec.Code != http.StatusAccepted {
			t.Fatal(rec.Body.String())
		}
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":true,"media_cdn_ip":"192.0.2.3"}}`)
		time.Sleep(time.Second)
		expectAutoCDN(t, s, "pending", "192.0.2.3")
		if s.mediaCDNAuto.opt.runID != 0 {
			t.Fatal("competing automatic run")
		}
		requestJSON(t, s.Routes(), http.MethodPost, path+"/cancel", "")
		time.Sleep(6 * time.Second)
		expectAutoCDN(t, s, "ready", autoEdge)
		if s.mediaCDNAuto.opt.snap.CurrentValue != "192.0.2.3" || readCDNSnapshot(t, s).CurrentValue != "192.0.2.8" {
			t.Fatal("manual draft leaked into automatic benchmark")
		}
	})
}

// A cloud-host album finished in 5.77s, with several cache hits finishing
// well ahead of the rest. Those early finishes used to establish a spurious
// high baseline, so the same batch would trigger another full measurement.
func TestMediaCDNAutoAlbumTailDoesNotTriggerRetest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.RunMediaCDNAuto(ctx)
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":true}}`)
		expectAutoCDN(t, s, "ready", autoEdge)
		for range 4 {
			ends := make([]func(cdnhttp.DownloadResult, error), 11)
			for i := range ends {
				_, ends[i] = s.BeginMediaCDNTransfer()
			}
			start := time.Now()
			for i, row := range []struct {
				ms    int
				bytes int64
			}{
				{743, 23194008}, {1750, 33309228}, {2292, 34489046}, {2345, 29768613},
				{2631, 24335336}, {2715, 23666401}, {3015, 25797023}, {4096, 28987490},
				{4386, 31427358}, {4390, 25953341}, {5771, 31385963},
			} {
				time.Sleep(time.Until(start.Add(time.Duration(row.ms) * time.Millisecond)))
				ends[i](cdnhttp.DownloadResult{Written: row.bytes}, nil)
			}
			expectAutoCDN(t, s, "ready", autoEdge)
		}
	})
}

func TestMediaCDNAutoBacksOffAfterRepeatedInterruptions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		o := s.mediaCDNAuto.opt
		discover := o.discover
		o.discover = func(ctx context.Context, _ string) []mediaCDNCandidate {
			<-ctx.Done()
			return nil
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.RunMediaCDNAuto(ctx)
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":true}}`)
		for i := range 2 {
			expectAutoCDN(t, s, "testing", "")
			_, end := s.BeginMediaCDNTransfer()
			end(cdnhttp.DownloadResult{}, nil)
			expectAutoCDN(t, s, "pending", "")
			if i == 0 {
				time.Sleep(5 * time.Second)
			}
		}
		o.discover = discover
		time.Sleep(25 * time.Second)
		expectAutoCDN(t, s, "pending", "")
		time.Sleep(8 * time.Second)
		expectAutoCDN(t, s, "ready", autoEdge)
		if o.runID != 3 {
			t.Fatalf("expected two interrupted runs and one recovery, got %d", o.runID)
		}
	})
}

func TestMediaCDNAutoInconclusiveRetestKeepsRouteAndRetriesOnUse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := autoCDNServer()
		o := s.mediaCDNAuto.opt
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go s.RunMediaCDNAuto(ctx)
		setAutoCDN(t, s, `{"download":{"media_cdn_auto":true}}`)
		expectAutoCDN(t, s, "ready", autoEdge)
		time.Sleep(3 * time.Minute)
		bench := o.benchPool
		o.benchPool = func(context.Context, mediaCDNProbeAsset, []netip.Addr, int64) float64 { return 0 }
		for range 2 {
			_, end := s.BeginMediaCDNTransfer()
			end(cdnhttp.DownloadResult{ChunkRetries: 2}, nil)
		}
		time.Sleep(6 * time.Second)
		expectAutoCDN(t, s, "unavailable", autoEdge)
		o.benchPool = bench
		time.Sleep(3 * time.Minute)
		expectAutoCDN(t, s, "unavailable", autoEdge)
		route, end := s.BeginMediaCDNTransfer()
		if route != autoEdge {
			t.Fatal("lost the last verified choice after inconclusive retest")
		}
		end(cdnhttp.DownloadResult{}, nil)
		time.Sleep(6 * time.Second)
		expectAutoCDN(t, s, "ready", autoEdge)
		if o.runID != 3 {
			t.Fatalf("expected one retry on the next transfer, got %d runs", o.runID)
		}
	})
}

// A live 11-track batch beat every sample of a challenger that passed both
// holdout rounds on a cloud host. The challenger lost three out of four
// subsequent full-album pairs. Protect only an untroubled, comparable batch.
func TestMediaCDNAutoProtectsRecentAlbum(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		duration time.Duration
		retries  int
		want     string
	}{
		{"fast", 4571 * time.Millisecond, 0, "192.0.2.3"},
		{"slow", 12 * time.Second, 0, autoEdge},
		{"retried", 4571 * time.Millisecond, 2, autoEdge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := autoCDNServer()
				setAutoCDN(t, s, `{"download":{"media_cdn_auto":true,"media_cdn_ip":"192.0.2.3"}}`)
				ends := make([]func(cdnhttp.DownloadResult, error), 11)
				for i := range ends {
					_, ends[i] = s.BeginMediaCDNTransfer()
				}
				time.Sleep(tc.duration)
				for i, end := range ends {
					result := cdnhttp.DownloadResult{Written: 312313807 / 11}
					if i == 0 {
						result.Written += 312313807 % 11
						result.ChunkRetries = tc.retries
					}
					end(result, nil)
				}
				snap := MediaCDNOptimizeSnapshot{
					State: mediaCDNOptimizeStateCompleted, ThroughputTested: true, Validation: "passed",
					MeasuredAt: new(time.Now()),
					Presets: []MediaCDNPreset{{Recommended: true, Value: autoEdge,
						Samples: []float64{38.9, 53.7, 44.0}, ValidationMBps: []float64{50.53, 37.75}}},
				}
				a := s.mediaCDNAuto
				a.opt.startedOn = a.route.network
				if !a.accept(snap, time.Now()) || s.CurrentMediaCDNRoute() != tc.want {
					t.Fatalf("after %s album: got %q, want %q", tc.name, a.route.value, tc.want)
				}
			})
		})
	}
}
