package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"testing"
	"time"
)

func readCDNSnapshot(t *testing.T, s *Server) MediaCDNOptimizeSnapshot {
	t.Helper()
	rec := requestJSON(t, s.Routes(), http.MethodGet, "/api/v1/config/media-cdn/optimize", "")
	var snap MediaCDNOptimizeSnapshot
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &snap) != nil {
		t.Fatalf("GET %d: %s", rec.Code, rec.Body)
	}
	return snap
}

func TestMediaCDNExpiredRecommendation(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{})
	now := time.Now().UTC()
	s.now = func() time.Time { return now.Add(15 * time.Minute) }
	opt := s.mediaCDNOpt
	opt.network = func(netip.Addr) mediaCDNNetwork { return mediaCDNNetwork{} }
	opt.snap = MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &now,
		Presets: []MediaCDNPreset{{ID: "single", IPs: []string{"192.0.2.2"}, Recommended: true}}, Alternatives: []MediaCDNPreset{{ID: "subnet", IPs: []string{"192.0.2.2", "192.0.2.3"}}}, Nodes: []MediaCDNNodeResult{{IP: "192.0.2.2", Class: "apple_edge"}}}
	got := readCDNSnapshot(t, s)
	if got.State != "stale" || got.Note != "expired" || len(got.Presets)+len(got.Alternatives)+len(got.Nodes) != 0 {
		t.Fatalf("expired choices still available: %+v", got)
	}
}

func TestMediaCDNShortWinAloneCannotSwitch(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{})
	opt := s.mediaCDNOpt
	opt.discover = func(context.Context, string) []mediaCDNCandidate {
		return []mediaCDNCandidate{{Addr: netip.MustParseAddr("192.0.2.2")}}
	}
	opt.triage = func(context.Context, mediaCDNCandidate) mediaCDNTriageOutcome {
		return mediaCDNTriageOutcome{OK: true, LatencyMS: 3}
	}
	opt.resolveHot = func(context.Context, bool) (mediaCDNProbeAsset, error) {
		return mediaCDNProbeAsset{URL: "https://aod.itunes.apple.com/hot", Label: "hot"}, nil
	}
	opt.resolveCold = func(context.Context, uint64) (mediaCDNProbeAsset, error) { return mediaCDNProbeAsset{}, nil }
	opt.bench = func(context.Context, mediaCDNCandidate, mediaCDNProbeAsset, time.Duration) mediaCDNBenchOutcome {
		return mediaCDNBenchOutcome{OK: true, SpeedMBps: 21}
	}
	opt.benchPool = func(_ context.Context, _ mediaCDNProbeAsset, ips []netip.Addr, _ int64) float64 {
		if len(ips) == 0 {
			return 40
		}
		return 20
	}
	s.catalog = nil
	opt.startedOn = opt.network(opt.edge)
	opt.snap.State = "running"
	ctx, cancel := context.WithCancel(t.Context())
	s.runMediaCDNOptimize(ctx, opt, cancel, 0, 1, "192.0.2.2")
	got := readCDNSnapshot(t, s)
	if got.State != "completed" || !got.ThroughputTested || got.Note != "inconclusive" || len(got.Presets) < 2 || got.Presets[0].Recommended {
		t.Fatalf("a short win with no independent tracks must not recommend a switch: %+v", got)
	}
}

func TestMediaCDNNetworkChangeInvalidatesRunAndResult(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"running", "completed"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			s := newServer(t, Deps{})
			o := s.mediaCDNOpt
			now := time.Now().UTC()
			s.now = func() time.Time { return now }
			a := mediaCDNNetwork{v4: netip.MustParseAddr("192.0.2.2")}
			active := a
			o.network = func(netip.Addr) mediaCDNNetwork { return active }
			o.startedOn = a
			o.snap = MediaCDNOptimizeSnapshot{State: state, MeasuredAt: &now, Presets: []MediaCDNPreset{{ID: "dns", IPs: []string{}, Recommended: true}}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if state == "running" {
				o.cancel = cancel
			}
			if got := readCDNSnapshot(t, s); got.State != state {
				t.Fatalf("unchanged route invalidated: %+v", got)
			}
			now = now.Add(3 * time.Second)
			active = mediaCDNNetwork{v4: netip.MustParseAddr("192.0.2.3")}
			got := readCDNSnapshot(t, s)
			if got.State != "stale" || got.Note != "network_changed" || len(got.Presets) > 0 || (state == "running" && ctx.Err() == nil) {
				t.Fatalf("old route survived network change: %+v", got)
			}
			active = a
			if got := readCDNSnapshot(t, s); got.State != "stale" {
				t.Fatal("previous results resurrected")
			}
		})
	}
}

func TestMediaCDNWaitForReconnection(t *testing.T) {
	t.Parallel()
	o := newMediaCDNOptimizer()
	now := time.Now()
	var current mediaCDNNetwork
	o.network = func(netip.Addr) mediaCDNNetwork { return current }
	o.startedOn = mediaCDNNetwork{v4: netip.MustParseAddr("192.0.2.2")}
	o.snap = MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &now, Presets: []MediaCDNPreset{{ID: "dns", Recommended: true}}}
	for range 2 {
		got := o.snapshot(t.Context(), func() time.Time { return now })
		if got.State != "stale" || got.Note != "offline" || len(got.Presets) != 0 {
			t.Fatalf("used a disconnected network: %+v", got)
		}
	}
	current = o.startedOn
	if got := o.snapshot(t.Context(), func() time.Time { return now }); got.Note != "network_changed" || got.State != "stale" {
		t.Fatal("old results revived after reconnect", got)
	}
}

func TestMediaCDNResumeOnChangedNetwork(t *testing.T) {
	t.Parallel()
	now := time.Now()
	o := newMediaCDNOptimizer()
	o.startedOn = mediaCDNNetwork{v4: netip.MustParseAddr("192.0.2.2")}
	active := o.startedOn
	o.network = func(netip.Addr) mediaCDNNetwork { return active }
	o.snap = MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &now}
	active.v4 = netip.MustParseAddr("203.0.113.4")
	// A laptop can wake on a new network after the normal expiry window.
	if got := o.snapshot(t.Context(), func() time.Time { return now.Add(time.Hour) }); got.Note != "network_changed" {
		t.Fatalf("a move during sleep must trigger a fresh measurement: %+v", got)
	}
}

func TestMediaCDNSplitTunnelChange(t *testing.T) {
	t.Parallel()
	o := newMediaCDNOptimizer()
	now := time.Now()
	edge := netip.MustParseAddr("203.0.113.9")
	o.edge = edge
	src := netip.MustParseAddr("192.0.2.1")
	o.network = func(dst netip.Addr) mediaCDNNetwork {
		if dst != edge {
			t.Fatalf("freshness probe changed destination to %v", dst)
		}
		return mediaCDNNetwork{v4: netip.MustParseAddr("192.0.2.2"), edge: src}
	}
	o.startedOn = o.network(edge)
	o.snap = MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &now}
	if got := o.snapshot(t.Context(), func() time.Time { return now.Add(time.Minute) }); got.State != "completed" {
		t.Fatal("stable route discarded", got)
	}
	src = netip.MustParseAddr("198.51.100.3")
	if got := o.snapshot(t.Context(), func() time.Time { return now.Add(2 * time.Minute) }); got.State != "stale" || got.Note != "network_changed" {
		t.Fatal("missed a route change limited to the measured edge", got)
	}
}

// A poll may arrive just as the worker publishes its final measurement.
// If the caller reads the clock before acquiring the snapshot lock, make
// the worker win that race. The poll can see running or completed, but it
// must never discard a result published a microsecond after it arrived.
func TestMediaCDNCompletionDuringPoll(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{})
	o := s.mediaCDNOpt
	now := time.Now().UTC()
	finished := now.Add(time.Microsecond)
	o.snap.State = "running"
	o.network = func(netip.Addr) mediaCDNNetwork { return mediaCDNNetwork{} }
	publish := func() { o.snap = MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &finished} }
	s.now = func() time.Time {
		if o.mu.TryLock() {
			publish()
			o.mu.Unlock()
		}
		return now
	}
	if snap := readCDNSnapshot(t, s); snap.State != "completed" && snap.State != "running" {
		t.Fatalf("lost fresh measurement: %s %s", snap.State, snap.Note)
	}
	now = finished
	o.mu.Lock()
	publish()
	o.mu.Unlock()
	if got := readCDNSnapshot(t, s); got.State != "completed" {
		t.Fatalf("failed to publish: %+v", got)
	}
}

func TestMediaCDNCheckDoesNotInvalidateAnotherRun(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{})
	o := s.mediaCDNOpt
	now := time.Now()
	o.network = func(netip.Addr) mediaCDNNetwork { return mediaCDNNetwork{} }
	o.snap = MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &now}
	o.validatedDNS = map[string][]netip.Addr{mediaCDNProbeHost: {netip.MustParseAddr("192.0.2.1")}}
	o.lookupDNS = func(context.Context, string) []netip.Addr {
		if !o.mu.TryLock() {
			t.Fatal("resolver blocked other clients")
		}
		defer o.mu.Unlock()
		o.runID++
		o.validatedDNS = nil
		o.snap.CurrentValue = "192.0.2.9"
		return nil
	}
	if got := readCDNSnapshot(t, s); got.State != "completed" || got.CurrentValue != "192.0.2.9" {
		t.Fatalf("late resolver erased newer results: %+v", got)
	}
	o.lookupDNS = func(context.Context, string) []netip.Addr {
		t.Fatal("queried DNS without a recommendation to clear the input")
		return nil
	}
	if got := readCDNSnapshot(t, s); got.State != "completed" {
		t.Fatal(got)
	}
}

func TestMediaCDNDNSFreshnessChecksActualHostsAndSubnets(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{})
	o := s.mediaCDNOpt
	now := time.Now()
	o.network = func(netip.Addr) mediaCDNNetwork { return mediaCDNNetwork{} }
	o.snap = MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &now}
	o.validatedDNS = map[string][]netip.Addr{
		"audio.itunes.apple.com": {netip.MustParseAddr("192.0.2.10")},
	}
	var queried []string
	o.lookupDNS = func(_ context.Context, host string) []netip.Addr {
		queried = append(queried, host)
		// Surviving IPv6 subnet was never tested during validation.
		return []netip.Addr{netip.MustParseAddr("2001:db8::10")}
	}
	if got := readCDNSnapshot(t, s); got.State != "stale" || got.Note != "dns_changed" {
		t.Fatalf("untested subnet kept DNS result fresh: %+v", got)
	}
	if len(queried) != 1 || queried[0] != "audio.itunes.apple.com" {
		t.Fatalf("queried hosts = %v, want [audio.itunes.apple.com]", queried)
	}
}
