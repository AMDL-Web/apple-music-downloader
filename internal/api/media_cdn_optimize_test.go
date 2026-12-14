package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"testing"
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

	t.Run("dual class produces balanced, fast, and stable pools using real cold speed", func(t *testing.T) {
		t.Parallel()
		nodes := []MediaCDNNodeResult{
			{IP: "36.156.19.195", Class: mediaCDNClassDomestic, Provider: "kingsoft", LatencyMS: 22, SpeedMBps: 74.5, ColdMBps: 6.2},
			{IP: "36.156.19.194", Class: mediaCDNClassDomestic, Provider: "kingsoft", LatencyMS: 24, SpeedMBps: 68.0, ColdMBps: 6.0},
			{IP: "221.231.47.26", Class: mediaCDNClassDomestic, Provider: "alibaba", PoP: "cn7444", LatencyMS: 18, SpeedMBps: 56.7, ColdMBps: 7.4},
			{IP: "58.216.60.3", Class: mediaCDNClassDomestic, Provider: "kingsoft", LatencyMS: 28, SpeedMBps: 52.1, ColdMBps: 5.8},
			{IP: "17.253.85.137", Class: mediaCDNClassApple, Provider: "apple", PoP: "hkhkg1", LatencyMS: 44, SpeedMBps: 34.7, ColdMBps: 21.0},
			{IP: "203.117.83.48", Class: mediaCDNClassApple, Provider: "isp_cache", PoP: "starhub", LatencyMS: 68, SpeedMBps: 31.2, ColdMBps: 26.8},
			{IP: "17.253.71.143", Class: mediaCDNClassApple, Provider: "apple", PoP: "jptyo7", LatencyMS: 72, SpeedMBps: 27.5, ColdMBps: 18.5},
			{IP: "121.17.122.56", Class: mediaCDNClassDomestic, Provider: "alibaba", PoP: "cn1234", LatencyMS: 20, SpeedMBps: 3.4, ColdMBps: 2.0},
		}
		sortMediaCDNNodes(nodes, true)
		presets := synthesizeMediaCDNPresets(nodes, true, true)
		if len(presets) != 3 {
			t.Fatalf("len(presets) = %d (%+v), want 3", len(presets), presets)
		}
		// Balanced picks top 2 diverse domestic + fastest-COLD Apple edge (203.117.83.48 @ 26.8 MB/s cold).
		wantBalanced := []string{"36.156.19.195", "221.231.47.26", "203.117.83.48"}
		if !slices.Equal(presets[0].IPs, wantBalanced) || presets[0].ColdMBps != 26.8 {
			t.Fatalf("balanced = %+v, want IPs %v cold 26.8", presets[0], wantBalanced)
		}
		wantFast := []string{"36.156.19.195", "221.231.47.26", "58.216.60.3"}
		if presets[1].ID != mediaCDNPresetFast || !slices.Equal(presets[1].IPs, wantFast) {
			t.Fatalf("fast = %+v, want %v", presets[1], wantFast)
		}
		wantStable := []string{"203.117.83.48", "17.253.85.137", "17.253.71.143"}
		if presets[2].ID != mediaCDNPresetStable || !slices.Equal(presets[2].IPs, wantStable) {
			t.Fatalf("stable = %+v, want %v", presets[2], wantStable)
		}
	})

	t.Run("deduplicates presets with identical IP sets in different order", func(t *testing.T) {
		t.Parallel()
		// Reproduces [202.102.11.139, 223.113.135.66, 17.253.87.198] vs
		// [202.102.11.139, 17.253.87.198, 223.113.135.66]: must collapse!
		nodes := []MediaCDNNodeResult{
			{IP: "202.102.11.139", Class: mediaCDNClassDomestic, Provider: "alibaba", LatencyMS: 52, SpeedMBps: 23.3},
			{IP: "17.253.87.198", Class: mediaCDNClassApple, Provider: "apple", LatencyMS: 122, SpeedMBps: 15.5},
			{IP: "223.113.135.66", Class: mediaCDNClassDomestic, Provider: "kingsoft", LatencyMS: 165, SpeedMBps: 14.3},
			{IP: "17.253.85.142", Class: mediaCDNClassApple, Provider: "apple", LatencyMS: 124, SpeedMBps: 14.0},
		}
		presets := synthesizeMediaCDNPresets(nodes, true, false)
		for _, p := range presets {
			if p.ID == mediaCDNPresetFast {
				t.Fatalf("duplicate IP-set preset fast was not deduplicated: %+v", presets)
			}
		}
	})

	t.Run("apple-only environment deduplicates identical presets", func(t *testing.T) {
		t.Parallel()
		nodes := []MediaCDNNodeResult{
			{IP: "17.253.71.143", Class: mediaCDNClassApple, Provider: "apple", PoP: "jptyo7", LatencyMS: 12, SpeedMBps: 88.0},
			{IP: "17.253.69.197", Class: mediaCDNClassApple, Provider: "apple", PoP: "jptyo5", LatencyMS: 14, SpeedMBps: 76.0},
			{IP: "17.253.75.139", Class: mediaCDNClassApple, Provider: "apple", PoP: "jposa3", LatencyMS: 21, SpeedMBps: 65.0},
		}
		presets := synthesizeMediaCDNPresets(nodes, true, false)
		if len(presets) != 1 || presets[0].ID != mediaCDNPresetBalanced || !presets[0].Recommended {
			t.Fatalf("apple-only presets = %+v, want 1 deduplicated balanced preset", presets)
		}
	})
}

func TestMediaCDNOptimizeLifecycleAndCancel(t *testing.T) {
	t.Parallel()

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
				return mediaCDNBenchOutcome{OK: true, LatencyMS: 120, SpeedMBps: 7.4, CacheStatus: "miss", BytesTested: 4 << 20}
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

	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/media-cdn/optimize", `{"current_value":"221.231.47.26"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST start status = %d, body = %s", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rec = requestJSON(t, routes, http.MethodGet, "/api/v1/config/media-cdn/optimize", "")
		snap = MediaCDNOptimizeSnapshot{}
		if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
			t.Fatal(err)
		}
		if snap.State == mediaCDNOptimizeStateCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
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
	if snap.Presets[0].ColdMBps != 24.8 {
		t.Fatalf("balanced preset cold_mbps = %v, want 24.8", snap.Presets[0].ColdMBps)
	}

	// Verify RTT-only graceful fallback when probe asset lookup fails.
	srv.mediaCDNOpt.resolveHot = func(_ context.Context, _ bool) (mediaCDNProbeAsset, error) {
		return mediaCDNProbeAsset{}, errors.New("offline")
	}
	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/config/media-cdn/optimize", `{}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("second POST status = %d", rec.Code)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rec = requestJSON(t, routes, http.MethodGet, "/api/v1/config/media-cdn/optimize", "")
		snap = MediaCDNOptimizeSnapshot{}
		_ = json.Unmarshal(rec.Body.Bytes(), &snap)
		if snap.State == mediaCDNOptimizeStateCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if snap.ThroughputTested || snap.Note != "rtt_only" || len(snap.Presets) == 0 {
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
	snap = MediaCDNOptimizeSnapshot{}
	_ = json.Unmarshal(rec.Body.Bytes(), &snap)
	if snap.State != mediaCDNOptimizeStateCancelled {
		t.Fatalf("after cancel state = %q, want cancelled", snap.State)
	}
}
