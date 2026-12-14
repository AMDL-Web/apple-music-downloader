package ui

import (
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestToggleMediaCDNIPHelper(t *testing.T) {
	t.Parallel()
	got := toggleMediaCDNIP("", "221.231.47.26")
	if got != "221.231.47.26" {
		t.Fatalf("add first = %q, want 221.231.47.26", got)
	}
	got = toggleMediaCDNIP(got, "17.253.85.137")
	if got != "221.231.47.26, 17.253.85.137" {
		t.Fatalf("add second = %q", got)
	}
	got = toggleMediaCDNIP(got, "221.231.47.26")
	if got != "17.253.85.137" {
		t.Fatalf("remove first = %q", got)
	}
	got = toggleMediaCDNIP(got, "17.253.85.137")
	if got != "" {
		t.Fatalf("remove last = %q, want empty", got)
	}
}

func TestMediaCDNOptimizerDrawerRenderStates(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(mode.Settings{})
	a.ensureSignals()
	a.set.cdnOptOpen = true
	a.set.cdnOptNodesOpen = true
	a.Store.Config.Values = map[string]any{
		"download": map[string]any{
			"media_cdn_ip": "221.231.47.26, 17.253.85.137",
		},
	}
	a.Store.Config.MediaCDNOptimize.Loaded = true
	a.Store.Config.MediaCDNOptimize.Snapshot = client.MediaCDNOptimizeSnapshot{
		State:            "completed",
		Phase:            "done",
		Done:             3,
		Total:            3,
		Discovered:       28,
		Reachable:        24,
		Benchmarked:      3,
		ThroughputTested: true,
		ColdTested:       true,
		Presets: []client.MediaCDNPreset{
			{
				ID:          "balanced",
				IPs:         []string{"221.231.47.26", "17.253.85.137"},
				Value:       "221.231.47.26, 17.253.85.137",
				Recommended: true,
				PeakMBps:    56.7,
				ColdMBps:    22.4,
				BestMS:      18,
			},
			{
				ID:       "stable",
				IPs:      []string{"17.253.85.137", "17.253.71.143"},
				Value:    "17.253.85.137, 17.253.71.143",
				PeakMBps: 34.7,
				ColdMBps: 22.4,
				BestMS:   44,
			},
		},
		Nodes: []client.MediaCDNNodeResult{
			{IP: "221.231.47.26", Class: "domestic_cdn", Provider: "alibaba", PoP: "cn7444", LatencyMS: 18, SpeedMBps: 56.7, HotCache: "hit", ColdMBps: 7.4},
			{IP: "17.253.85.137", Class: "apple_edge", Provider: "apple", PoP: "hkhkg1", LatencyMS: 44, SpeedMBps: 34.7, HotCache: "hit", ColdMBps: 22.4},
			{IP: "17.253.71.143", Class: "apple_edge", Provider: "apple", PoP: "jptyo7", LatencyMS: 68, SpeedMBps: 27.5, HotCache: "hit", ColdMBps: 18.2},
		},
	}

	tt := stillTester(func() {
		ui.Column().Style(style.Width(820)).Children(func() {
			a.mediaCDNOptimizerDrawer(func() bool { return false })
		})
	}, 860, 560)
	defer tt.Close()
	tt.Frame()

	for _, want := range []string{
		locales.CdnOptPresetBalancedTitle(),
		locales.CdnOptPresetStableTitle(),
		locales.CdnOptApplied(),
		locales.CdnOptApply(),
		"221.231.47.26",
		"56.7 MB/s",
		"22.4 MB/s",
		"HIT",
		"17.253.85.137",
	} {
		if _, ok := tt.Find(want); !ok {
			t.Errorf("completed drawer missing expected text %q; got %v", want, tt.Texts())
		}
	}
}
