package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestClassifyMediaEdge(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		ip           string
		cname        string
		region       string
		via          string
		server       string
		xcache       string
		wantClass    string
		wantProvider string
	}{
		{
			name:         "apple 17.253 edge",
			ip:           "17.253.85.137",
			cname:        "aod.itunes.g.aaplimg.com.",
			region:       "HK",
			via:          "1.1 hkhkg1-edge-fx-014.ts.apple.com",
			wantClass:    mediaCDNClassApple,
			wantProvider: "apple",
		},
		{
			name:         "isp embedded apple edge cache",
			ip:           "203.185.44.16",
			cname:        "aod.itunes.g.aaplimg.com.",
			region:       "HK",
			via:          "1.1 hkbn-hkhkg1a-fe-002.ec.edge.apple",
			wantClass:    mediaCDNClassApple,
			wantProvider: "isp_cache",
		},
		{
			name:         "akamai edgesuite",
			ip:           "184.27.185.80",
			cname:        "a1233.dscw11.akamai.net.",
			region:       "US",
			wantClass:    mediaCDNClassApple,
			wantProvider: "akamai",
		},
		{
			name:         "alibaba cn cdn",
			ip:           "221.231.47.26",
			cname:        "aod.itunes.apple.com.w.alikunlun.com.",
			region:       "CN",
			via:          "ens-cache14.cn7444[,403666]",
			server:       "Tengine",
			wantClass:    mediaCDNClassDomestic,
			wantProvider: "alibaba",
		},
		{
			name:         "kingsoft cn cdn with apple 3p-pfe origin relay",
			ip:           "36.156.19.195",
			cname:        "k128-iosapps-all-cloudcsp007.gslb.ygc007.cloudcsp.com.",
			region:       "CN",
			via:          "1.1 jptyo12-3p-pfe-002.ts.apple.com",
			server:       "nginx",
			xcache:       "MISS KS-CLOUD",
			wantClass:    mediaCDNClassDomestic,
			wantProvider: "kingsoft",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotClass, gotProv := classifyMediaEdge(netip.MustParseAddr(tc.ip), tc.cname, tc.region, tc.via, tc.server, tc.xcache)
			if gotClass != tc.wantClass || gotProv != tc.wantProvider {
				t.Fatalf("classifyMediaEdge() = (%q, %q), want (%q, %q)", gotClass, gotProv, tc.wantClass, tc.wantProvider)
			}
		})
	}
}

func TestExtractMediaEdgePoPMultiHop(t *testing.T) {
	t.Parallel()
	if got := extractMediaEdgePoP("1.1 jptyo12-3p-pfe-002.ts.apple.com, 1.1 hkhkg3-edge-bx-008.ts.apple.com"); got != "hkhkg3" {
		t.Fatalf("multi-hop Apple Via = %q, want hkhkg3", got)
	}
	if got := extractMediaEdgePoP("1.1 jptyo12-3p-pfe-002.ts.apple.com, cache22.cn7444[,200]"); got != "cn7444" {
		t.Fatalf("multi-hop CN Via = %q, want cn7444", got)
	}
	if got := extractMediaEdgePoP("1.1 jptyo12-3p-pfe-002.ts.apple.com"); got != "jptyo12-3p-pfe" {
		t.Fatalf("relay-only Via = %q, want jptyo12-3p-pfe", got)
	}
}

func TestParseMediaCacheStatus(t *testing.T) {
	t.Parallel()
	if got := parseMediaCacheStatus("dismissed", ""); got != "" {
		t.Fatalf("partial token misread as cache miss: %q", got)
	}
	if got := parseMediaCacheStatus("TCP_MISS from white.example", ""); got != "miss" {
		t.Fatalf("host name overrode the cache outcome: %q", got)
	}
	if got := parseMediaCacheStatus("HIT TCP_MEM_HIT dirn:3:12", ""); got != "hit" {
		t.Fatalf("HIT = %q, want hit", got)
	}
	if got := parseMediaCacheStatus("MISS KS-CLOUD", ""); got != "miss" {
		t.Fatalf("MISS = %q, want miss", got)
	}
	if got := parseMediaCacheStatus("MISS from origin, HIT from edge", ""); got != "hit" {
		t.Fatalf("multi-hop HIT = %q, want hit", got)
	}
	if got := parseMediaCacheStatus("", "420"); got != "hit" {
		t.Fatalf("Age>0 = %q, want hit", got)
	}
	if got := parseMediaCacheStatus("", "0"); got != "" {
		t.Fatalf("empty = %q, want empty", got)
	}
}

func TestSynthesizeMediaCDNPresets(t *testing.T) {
	t.Parallel()

	nodes := []MediaCDNNodeResult{
		{IP: "36.156.19.195", Class: mediaCDNClassDomestic, Provider: "kingsoft", SpeedMBps: 74.5, ColdMBps: 6.2, ColdCache: "miss"},
		{IP: "36.156.19.194", Class: mediaCDNClassDomestic, Provider: "kingsoft", SpeedMBps: 68},
		{IP: "221.231.47.26", Class: mediaCDNClassDomestic, Provider: "alibaba", SpeedMBps: 56.7, ColdMBps: 7.4, ColdCache: "miss"},
		{IP: "58.216.60.3", Class: mediaCDNClassDomestic, Provider: "kingsoft", SpeedMBps: 53},
		{IP: "17.253.85.137", Class: mediaCDNClassApple, Provider: "apple", SpeedMBps: 34.7, ColdMBps: 21, ColdCache: "miss"},
		{IP: "203.117.83.48", Class: mediaCDNClassApple, Provider: "isp_cache", SpeedMBps: 31.2, ColdMBps: 26.8, ColdCache: "miss"},
	}
	want := map[string][]string{
		"single":   {"36.156.19.195"},
		"fast":     {"36.156.19.195", "221.231.47.26", "58.216.60.3"},
		"balanced": {"36.156.19.195", "221.231.47.26", "203.117.83.48"},
		"stable":   {"203.117.83.48", "17.253.85.137"},
		"subnet":   {"36.156.19.195", "36.156.19.194"},
	}
	for _, p := range synthesizeMediaCDNPresets(nodes, true, true) {
		if !slices.Equal(p.IPs, want[p.ID]) {
			t.Errorf("%s = %v, want %v", p.ID, p.IPs, want[p.ID])
		}
		delete(want, p.ID)
	}
	if len(want) != 0 {
		t.Fatalf("missing proposals %v", want)
	}

	// The three edges qualify in both directions, with the cold ranking
	// reversing their order. They should only be benchmarked once.
	nodes = []MediaCDNNodeResult{
		{IP: "202.102.11.139", Class: mediaCDNClassDomestic, SpeedMBps: 20, ColdMBps: 17, ColdCache: "miss"},
		{IP: "17.253.87.198", Class: mediaCDNClassApple, SpeedMBps: 19, ColdMBps: 18, ColdCache: "miss"},
		{IP: "223.113.135.66", Class: mediaCDNClassDomestic, SpeedMBps: 18, ColdMBps: 19, ColdCache: "miss"},
	}
	if got := synthesizeMediaCDNPresets(nodes, true, true); len(got) != 2 || len(got[0].IPs) != 3 || len(got[1].IPs) != 1 {
		t.Fatalf("equivalent pools were not merged: %+v", got)
	}
}

func TestMediaCDNOptimizeLifecycleAndCancel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv := newServer(t, Deps{})
		routes := srv.Routes()

		rec := requestJSON(t, routes, http.MethodGet, "/api/v1/config/media-cdn/optimize", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("initial GET status = %d", rec.Code)
		}
		var snap MediaCDNOptimizeSnapshot
		if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
			t.Fatal(err)
		}
		if snap.State != mediaCDNOptimizeStateIdle {
			t.Fatalf("initial state = %q, want idle", snap.State)
		}

		srv.mediaCDNOpt.network = func(netip.Addr) mediaCDNNetwork {
			return mediaCDNNetwork{v4: netip.MustParseAddr("192.0.2.1")}
		}
		srv.mediaCDNOpt.lookupDNS = func(context.Context, string) []netip.Addr {
			return []netip.Addr{netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("2001:db8::10")}
		}
		srv.mediaCDNOpt.discover = func(_ context.Context, _ string) []mediaCDNCandidate {
			return []mediaCDNCandidate{
				{Addr: netip.MustParseAddr("221.231.47.26"), CNAME: "aod.itunes.apple.com.w.alikunlun.com.", Region: "CN", Configured: true},
				{Addr: netip.MustParseAddr("36.156.19.195"), CNAME: "k128-iosapps-all.gslb.ksyuncdn.com.", Region: "CN"},
				{Addr: netip.MustParseAddr("17.253.85.137"), CNAME: "aod.itunes.g.aaplimg.com.", Region: "HK"},
				{Addr: netip.MustParseAddr("121.17.122.56"), CNAME: "aod.itunes.apple.com.w.alikunlun.com.", Region: "CN"},
			}
		}
		srv.mediaCDNOpt.triage = func(_ context.Context, c mediaCDNCandidate) mediaCDNTriageOutcome {
			switch c.Addr.String() {
			case "221.231.47.26":
				return mediaCDNTriageOutcome{OK: true, LatencyMS: 19, Via: "ens-cache14.cn7444", Server: "Tengine"}
			case "36.156.19.195":
				return mediaCDNTriageOutcome{OK: true, LatencyMS: 22, Server: "nginx", XCache: "MISS KS-CLOUD"}
			case "17.253.85.137":
				return mediaCDNTriageOutcome{OK: true, LatencyMS: 45, Via: "1.1 hkhkg1-edge-fx-014.ts.apple.com"}
			case "121.17.122.56":
				return mediaCDNTriageOutcome{OK: true, LatencyMS: 15, Via: "ens-cache2.cn1234", Server: "Tengine"}
			default:
				return mediaCDNTriageOutcome{}
			}
		}
		srv.mediaCDNOpt.resolveHot = func(_ context.Context, _ bool) (mediaCDNProbeAsset, error) {
			return mediaCDNProbeAsset{URL: "https://aod.itunes.apple.com/hot.mp4", Host: "aod.itunes.apple.com", Label: "Hot Song · CN"}, nil
		}
		srv.mediaCDNOpt.resolveCold = func(_ context.Context, _ uint64) (mediaCDNProbeAsset, error) {
			return mediaCDNProbeAsset{URL: "https://aod.itunes.apple.com/cold.mp4", Host: "aod.itunes.apple.com", Label: "Cold Track", RangeStart: 4 << 20, RangeLen: 4 << 20}, nil
		}
		srv.mediaCDNOpt.bench = func(_ context.Context, c mediaCDNCandidate, asset mediaCDNProbeAsset, _ time.Duration) mediaCDNBenchOutcome {
			isCold := asset.RangeStart > 0
			switch c.Addr.String() {
			case "221.231.47.26":
				if isCold {
					return mediaCDNBenchOutcome{OK: true, LatencyMS: 120, SpeedMBps: 7.4, CacheStatus: "hit", BytesTested: 4 << 20}
				}
				return mediaCDNBenchOutcome{OK: true, LatencyMS: 20, SpeedMBps: 58.2, CacheStatus: "hit", BytesTested: 6 << 20}
			case "36.156.19.195":
				if isCold {
					return mediaCDNBenchOutcome{OK: true, LatencyMS: 140, SpeedMBps: 6.5, CacheStatus: "miss", BytesTested: 4 << 20}
				}
				return mediaCDNBenchOutcome{OK: true, LatencyMS: 24, SpeedMBps: 73.4, CacheStatus: "hit", BytesTested: 6 << 20}
			case "17.253.85.137":
				if isCold {
					return mediaCDNBenchOutcome{OK: true, LatencyMS: 65, SpeedMBps: 24.8, CacheStatus: "miss", BytesTested: 4 << 20}
				}
				return mediaCDNBenchOutcome{OK: true, LatencyMS: 46, SpeedMBps: 34.1, CacheStatus: "hit", BytesTested: 6 << 20}
			case "121.17.122.56":
				return mediaCDNBenchOutcome{OK: true, LatencyMS: 16, SpeedMBps: 3.2, CacheStatus: "miss", BytesTested: 2 << 20}
			default:
				return mediaCDNBenchOutcome{}
			}
		}

		srv.mediaCDNOpt.benchPool = func(_ context.Context, _ mediaCDNProbeAsset, ips []netip.Addr, _ int64) float64 {
			if len(ips) == 0 {
				return 51.24
			}
			return 35
		}

		srv.mediaCDNOpt.resolveValidation = func(_ context.Context, _ uint64, hot, cold mediaCDNProbeAsset) []mediaCDNProbeAsset {
			if hot.Label != "Hot Song · CN" || cold.Label != "Cold Track" {
				return nil
			}
			return []mediaCDNProbeAsset{{Label: "Third"}, {Label: "Fourth"}, {Label: "Fifth"}, {Label: "Sixth"}}
		}
		srv.mediaCDNOpt.benchValidation = func(_ context.Context, _ []mediaCDNProbeAsset, ips []netip.Addr, _ int64) (float64, map[string][]netip.Addr) {
			if len(ips) == 0 {
				return 70, map[string][]netip.Addr{mediaCDNProbeHost: {netip.MustParseAddr("192.0.2.10")}}
			}
			return 50, nil
		}
		rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/media-cdn/optimize", `{"current_value":"221.231.47.26"}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("POST start status = %d, body = %s", rec.Code, rec.Body.String())
		}

		synctest.Wait()
		rec = requestJSON(t, routes, http.MethodGet, "/api/v1/config/media-cdn/optimize", "")
		snap = MediaCDNOptimizeSnapshot{}
		if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
			t.Fatal(err)
		}
		if snap.State != mediaCDNOptimizeStateCompleted {
			t.Fatalf("final state = %q (%+v), want completed", snap.State, snap)
		}
		if !snap.ThroughputTested || !snap.ColdTested || len(snap.Nodes) != 4 {
			t.Fatalf("snap = %+v, want throughput_tested=true cold_tested=true and 4 nodes", snap)
		}
		if snap.Nodes[0].IP != "36.156.19.195" || snap.Nodes[0].HotCache != "hit" || snap.Nodes[3].IP != "121.17.122.56" {
			t.Fatalf("node ranking = %+v", snap.Nodes)
		}
		if snap.Validation != "passed" || len(snap.Presets) != 3 || len(snap.Presets[0].ValidationMBps) != 2 || snap.Presets[0].ID != "dns" || snap.Presets[0].Value != "" || !snap.Presets[0].Recommended || snap.Presets[0].PoolMBps != 51.2 {
			t.Fatalf("faster DNS should beat both the original and proposed pools: %+v", snap.Presets)
		}
		if snap.Nodes[2].ColdMBps != 24.8 || snap.Nodes[2].ColdCache != "miss" {
			t.Fatalf("cold sample missing: %+v", snap.Nodes[2])
		}
		if snap.Nodes[1].ColdCache != "hit" || snap.Nodes[1].ColdMBps != 0 {
			t.Fatalf("already cached sample counted as a cache miss: %+v", snap.Nodes[1])
		}
		srv.mediaCDNOpt.lookupDNS = func(context.Context, string) []netip.Addr { return []netip.Addr{netip.MustParseAddr("192.0.2.99")} }
		if got := readCDNSnapshot(t, srv); got.State != "completed" {
			t.Fatal("ordinary DNS rotation invalidated the measurement")
		}
		srv.mediaCDNOpt.lookupDNS = func(context.Context, string) []netip.Addr {
			return []netip.Addr{netip.MustParseAddr("203.0.113.11"), netip.MustParseAddr("2001:db8::10")}
		}
		if got := readCDNSnapshot(t, srv); got.State != "stale" || got.Note != "dns_changed" || len(got.Presets) != 0 {
			t.Fatal("recommended removing a pin after losing all measured DNS subnets", got)
		}

		// Verify RTT-only graceful fallback when probe asset lookup fails.
		srv.mediaCDNOpt.resolveHot = func(_ context.Context, _ bool) (mediaCDNProbeAsset, error) {
			return mediaCDNProbeAsset{}, errors.New("offline")
		}
		rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/media-cdn/optimize", `{}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("second POST status = %d", rec.Code)
		}
		synctest.Wait()
		rec = requestJSON(t, routes, http.MethodGet, "/api/v1/config/media-cdn/optimize", "")
		snap = MediaCDNOptimizeSnapshot{}
		_ = json.Unmarshal(rec.Body.Bytes(), &snap)
		if snap.State != mediaCDNOptimizeStateCompleted {
			t.Fatalf("rtt fallback state = %q (%+v), want completed", snap.State, snap)
		}
		if snap.ThroughputTested || snap.Note != "rtt_only" || len(snap.Presets) == 0 || snap.Presets[0].Recommended {
			t.Fatalf("rtt fallback snap = %+v, want throughput_tested=false note=rtt_only with presets", snap)
		}

		// Verify cancellation mid-run releases cleanly.
		started := make(chan struct{})
		srv.mediaCDNOpt.discover = func(ctx context.Context, _ string) []mediaCDNCandidate {
			close(started)
			<-ctx.Done()
			return nil
		}
		rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/media-cdn/optimize", `{}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("cancel test POST status = %d", rec.Code)
		}
		<-started
		rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/media-cdn/optimize/cancel", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("cancel POST status = %d", rec.Code)
		}
		synctest.Wait()
		snap = MediaCDNOptimizeSnapshot{}
		_ = json.Unmarshal(rec.Body.Bytes(), &snap)
		if snap.State != mediaCDNOptimizeStateCancelled {
			t.Fatalf("after cancel state = %q, want cancelled", snap.State)
		}
	})
}

func TestMediaCDNProposalsRequirePoolEvidence(t *testing.T) {
	t.Parallel()
	nodes := []MediaCDNNodeResult{
		{IP: "202.102.11.134", Class: mediaCDNClassDomestic, SpeedMBps: 16.5, ColdMBps: 16.8, ColdCache: "miss"},
		{IP: "17.253.85.132", Class: mediaCDNClassApple, SpeedMBps: 15.8, ColdMBps: 12.5, ColdCache: "miss"},
		{IP: "17.253.87.198", Class: mediaCDNClassApple, SpeedMBps: 14.3, ColdMBps: 37, ColdCache: "hit"},
		{IP: "17.253.117.132", Class: mediaCDNClassApple, SpeedMBps: 11, ColdMBps: 40},
	}
	for _, p := range synthesizeMediaCDNPresets(nodes, true, true) {
		if p.Recommended {
			t.Errorf("recommended %q before testing the pool against DNS", p.ID)
		}
		if p.ColdMBps > 16.8 || p.ID == "stable" && (slices.Contains(p.IPs, nodes[2].IP) || slices.Contains(p.IPs, nodes[3].IP)) {
			t.Errorf("cache hit or unknown cache state counted as a miss: %+v", p)
		}
	}
}

func TestMediaCDNProposalsAvoidSlowForcedMix(t *testing.T) {
	t.Parallel()
	nodes := []MediaCDNNodeResult{
		{IP: "17.253.85.132", Class: mediaCDNClassApple, SpeedMBps: 60},
		{IP: "17.253.85.134", Class: mediaCDNClassApple, SpeedMBps: 58},
		{IP: "17.253.87.198", Class: mediaCDNClassApple, SpeedMBps: 56},
		{IP: "202.102.11.134", Class: mediaCDNClassDomestic, SpeedMBps: 11},
	}
	pair := false
	for _, p := range synthesizeMediaCDNPresets(nodes, true, false) {
		if slices.Contains(p.IPs, nodes[3].IP) {
			t.Errorf("forced slow edge into candidate: %+v", p)
		}
		if len(p.IPs) == 2 && slices.Contains(p.IPs, nodes[0].IP) && slices.Contains(p.IPs, nodes[1].IP) {
			pair = true
		}
	}
	if !pair {
		t.Error("no candidate for the two fast siblings on the same subnet")
	}
}

func TestMediaCDNFinalistBudget(t *testing.T) {
	t.Parallel()
	var edges []triagedMediaCDN
	for _, class := range []string{mediaCDNClassDomestic, mediaCDNClassApple} {
		var zone byte = 1
		if class == mediaCDNClassApple {
			zone = 2
		}
		for i := range byte(9) {
			a := netip.AddrFrom4([4]byte{10, zone, max(i, 1), i + 1})
			edges = append(edges, triagedMediaCDN{
				cand: mediaCDNCandidate{Addr: a, Configured: zone == 1 && i >= 6},
				node: MediaCDNNodeResult{IP: a.String(), Class: class, LatencyMS: int64(i) + 1},
			})
		}
	}
	got := selectMediaCDNFinalists(edges)
	var configured, domestic, siblings int
	for _, edge := range got {
		if edge.cand.Configured {
			configured++
		}
		if edge.node.Class == mediaCDNClassDomestic {
			domestic++
		}
		if edge.cand.Addr.As4()[2] == 1 {
			siblings++
		}
	}
	if len(got) != 12 || configured != 3 || domestic != 6 || siblings != 4 {
		t.Fatalf("finalists %d, configured %d, domestic %d, siblings %d", len(got), configured, domestic, siblings)
	}
}

func TestMediaCDNProposalsKeepPairDespiteOutlier(t *testing.T) {
	t.Parallel()
	nodes := []MediaCDNNodeResult{
		{IP: "192.0.2.1", SpeedMBps: 60},
		{IP: "198.51.100.1", SpeedMBps: 32},
		{IP: "198.51.100.2", SpeedMBps: 31},
	}
	got := synthesizeMediaCDNPresets(nodes, true, false)
	if !slices.ContainsFunc(got, func(p MediaCDNPreset) bool {
		return slices.Equal(p.IPs, []string{"198.51.100.1", "198.51.100.2"})
	}) {
		t.Fatalf("single outlier prevented testing a competitive pair: %+v", got)
	}
}

func TestMediaCDNFinalistsCoverLocalProviders(t *testing.T) {
	t.Parallel()
	var edges []triagedMediaCDN
	for i := range byte(13) {
		a := netip.AddrFrom4([4]byte{10, 1, i, 1})
		provider := "kingsoft"
		if i >= 10 {
			provider = "alibaba"
		}
		edges = append(edges, triagedMediaCDN{
			cand: mediaCDNCandidate{Addr: a, Region: "local", Local: true},
			node: MediaCDNNodeResult{IP: a.String(), Class: mediaCDNClassDomestic, Provider: provider, LatencyMS: 30 + int64(i)},
		})
	}
	// A full Apple quota should not squeeze out all edges returned by a
	// second provider on the local connection.
	for i := range byte(6) {
		a := netip.AddrFrom4([4]byte{17, 1, i, 1})
		edges = append(edges, triagedMediaCDN{
			cand: mediaCDNCandidate{Addr: a},
			node: MediaCDNNodeResult{IP: a.String(), Class: mediaCDNClassApple, Provider: "apple", LatencyMS: 60 + int64(i)},
		})
	}
	got := selectMediaCDNFinalists(edges)
	if len(got) != 12 || !slices.ContainsFunc(got, func(e triagedMediaCDN) bool { return e.cand.Addr == edges[10].cand.Addr }) {
		t.Fatal("a local provider was crowded out by the lowest-RTT provider")
	}
}

func TestMediaCDNDiscoverySharesBudgetAcrossResolvers(t *testing.T) {
	t.Parallel()
	var broad []netip.Addr
	for i := range byte(60) {
		broad = append(broad, netip.AddrFrom4([4]byte{17, 1, i, 1}))
	}
	local := netip.MustParseAddr("192.0.2.3")
	other := netip.MustParseAddr("198.51.100.2")
	got := mergeMediaCDNCandidates("192.0.2.1", []mediaCDNDNSAnswer{
		{region: "CN", addrs: broad},
		{region: "JP", addrs: []netip.Addr{other, local}, cname: "example.apple.com"},
		{region: "local", addrs: []netip.Addr{local, netip.MustParseAddr("192.0.2.4")}},
	})
	if len(got) != 48 || !got[0].Configured || got[1].Addr != local || !got[1].Local || got[1].CNAME == "" ||
		!slices.ContainsFunc(got, func(e mediaCDNCandidate) bool { return e.Addr == other }) {
		t.Fatal("lost configured, local or regional answers under saturation")
	}
}
