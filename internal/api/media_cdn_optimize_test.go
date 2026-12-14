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

func TestSynthesizeMediaCDNPresets(t *testing.T) {
	t.Parallel()

	t.Run("dual class produces balanced, fast, and stable pools", func(t *testing.T) {
		t.Parallel()
		nodes := []MediaCDNNodeResult{
			{IP: "36.156.19.195", Class: mediaCDNClassDomestic, Provider: "kingsoft", PoP: "jptyo12-3p-pfe", LatencyMS: 22, SpeedMBps: 74.5},
			{IP: "36.156.19.194", Class: mediaCDNClassDomestic, Provider: "kingsoft", PoP: "jptyo12-3p-pfe", LatencyMS: 24, SpeedMBps: 68.0},
			{IP: "221.231.47.26", Class: mediaCDNClassDomestic, Provider: "alibaba", PoP: "cn7444", LatencyMS: 18, SpeedMBps: 56.7},
			{IP: "58.216.60.3", Class: mediaCDNClassDomestic, Provider: "kingsoft", PoP: "jptyo12-3p-pfe", LatencyMS: 28, SpeedMBps: 52.1},
			{IP: "17.253.85.137", Class: mediaCDNClassApple, Provider: "apple", PoP: "hkhkg1", LatencyMS: 44, SpeedMBps: 34.7},
			{IP: "203.117.83.48", Class: mediaCDNClassApple, Provider: "isp_cache", PoP: "starhub", LatencyMS: 68, SpeedMBps: 31.2},
			{IP: "17.253.71.143", Class: mediaCDNClassApple, Provider: "apple", PoP: "jptyo7", LatencyMS: 72, SpeedMBps: 27.5},
			{IP: "121.17.122.56", Class: mediaCDNClassDomestic, Provider: "alibaba", PoP: "cn1234", LatencyMS: 20, SpeedMBps: 3.4},
		}
		sortMediaCDNNodes(nodes, true)
		presets := synthesizeMediaCDNPresets(nodes, true)
		if len(presets) != 3 {
			t.Fatalf("len(presets) = %d (%+v), want 3", len(presets), presets)
		}
		if presets[0].ID != mediaCDNPresetBalanced || !presets[0].Recommended {
			t.Fatalf("preset[0] = %+v, want recommended balanced", presets[0])
		}
		wantBalanced := []string{"36.156.19.195", "221.231.47.26", "17.253.85.137"}
		if !slices.Equal(presets[0].IPs, wantBalanced) {
			t.Fatalf("balanced IPs = %v, want %v", presets[0].IPs, wantBalanced)
		}
		if presets[1].ID != mediaCDNPresetFast {
			t.Fatalf("preset[1].ID = %q, want fast", presets[1].ID)
		}
		wantFast := []string{"36.156.19.195", "221.231.47.26", "58.216.60.3"}
		if !slices.Equal(presets[1].IPs, wantFast) {
			t.Fatalf("fast IPs = %v, want %v", presets[1].IPs, wantFast)
		}
		if presets[2].ID != mediaCDNPresetStable {
			t.Fatalf("preset[2].ID = %q, want stable", presets[2].ID)
		}
		wantStable := []string{"17.253.85.137", "203.117.83.48", "17.253.71.143"}
		if !slices.Equal(presets[2].IPs, wantStable) {
			t.Fatalf("stable IPs = %v, want %v", presets[2].IPs, wantStable)
		}
	})

	t.Run("apple-only environment deduplicates identical presets", func(t *testing.T) {
		t.Parallel()
		nodes := []MediaCDNNodeResult{
			{IP: "17.253.71.143", Class: mediaCDNClassApple, Provider: "apple", PoP: "jptyo7", LatencyMS: 12, SpeedMBps: 88.0},
			{IP: "17.253.69.197", Class: mediaCDNClassApple, Provider: "apple", PoP: "jptyo5", LatencyMS: 14, SpeedMBps: 76.0},
			{IP: "17.253.75.139", Class: mediaCDNClassApple, Provider: "apple", PoP: "jposa3", LatencyMS: 21, SpeedMBps: 65.0},
		}
		presets := synthesizeMediaCDNPresets(nodes, true)
		if len(presets) != 1 || presets[0].ID != mediaCDNPresetBalanced || !presets[0].Recommended {
			t.Fatalf("apple-only presets = %+v, want 1 deduplicated balanced preset", presets)
		}
	})
}

func TestMediaCDNOptimizeLifecycleAndCancel(t *testing.T) {
	t.Parallel()

	srv := newServer(t, Deps{})
	routes := srv.Routes()

	// Initial GET returns idle.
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

	// Inject deterministic fast stubs.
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
	srv.mediaCDNOpt.resolve = func(_ context.Context) (mediaCDNProbeAsset, error) {
		return mediaCDNProbeAsset{URL: "https://aod.itunes.apple.com/test.mp4", Host: "aod.itunes.apple.com"}, nil
	}
	srv.mediaCDNOpt.bench = func(_ context.Context, c mediaCDNCandidate, _ mediaCDNProbeAsset) mediaCDNBenchOutcome {
		switch c.Addr.String() {
		case "221.231.47.26":
			return mediaCDNBenchOutcome{OK: true, LatencyMS: 20, SpeedMBps: 58.2, BytesTested: 6 << 20}
		case "36.156.19.195":
			return mediaCDNBenchOutcome{OK: true, LatencyMS: 24, SpeedMBps: 73.4, BytesTested: 6 << 20}
		case "17.253.85.137":
			return mediaCDNBenchOutcome{OK: true, LatencyMS: 46, SpeedMBps: 34.1, BytesTested: 6 << 20}
		case "121.17.122.56":
			// Low-RTT cross-ISP trap exposed by real throughput test!
			return mediaCDNBenchOutcome{OK: true, LatencyMS: 16, SpeedMBps: 3.2, BytesTested: 2 << 20}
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
	if !snap.ThroughputTested || len(snap.Nodes) != 4 {
		t.Fatalf("snap = %+v, want throughput_tested=true and 4 nodes", snap)
	}
	// Verify the 15ms/3.2 MB/s cross-ISP trap ranks LAST, not first!
	if snap.Nodes[0].IP != "36.156.19.195" || snap.Nodes[3].IP != "121.17.122.56" {
		t.Fatalf("node ranking = %+v, want 36.156.19.195 first and 121.17.122.56 last", snap.Nodes)
	}
	if len(snap.Presets) < 2 || snap.Presets[0].ID != mediaCDNPresetBalanced {
		t.Fatalf("presets = %+v, want balanced preset first", snap.Presets)
	}

	// Verify RTT-only graceful fallback when probe asset lookup fails.
	srv.mediaCDNOpt.resolve = func(_ context.Context) (mediaCDNProbeAsset, error) {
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
	_ = json.Unmarshal(rec.Body.Bytes(), &snap)
	if snap.State != mediaCDNOptimizeStateCancelled {
		t.Fatalf("after cancel state = %q, want cancelled", snap.State)
	}
}
