package ui

import (
	"testing"
	"time"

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

func TestMediaCDNOptimizerSmoothHeightAndProgressMotion(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(mode.Settings{})
	a.PageMotion = true
	a.ensureSignals()
	a.Store.Config.MediaCDNOptimize.Loaded = true
	a.Store.Config.MediaCDNOptimize.Snapshot = client.MediaCDNOptimizeSnapshot{
		State: "running",
		Phase: "discovering",
	}

	var clipH float32
	tt := ui.NewTester(func() {
		ui.Column().Style(style.Width(820)).Children(func() {
			wrap := ui.Column().Style(style.Width(style.Fill)).Children(func() {
				a.mediaCDNOptimizerDrawer(func() bool { return false })
			})
			ui.Effect(func() {
				clipH = wrap.Size().Get().Height
			})
		})
	}, 860, 700)
	defer tt.Close()

	// Closed initially: height == 0.
	tt.Frame()
	if clipH > 1 {
		t.Fatalf("closed drawer height = %.1f, want 0", clipH)
	}

	// Open drawer: Frame 1 must stay at 0 (no 1-frame full-height flash), then
	// height glides smoothly through intermediate values to settled height.
	a.set.cdnOptOpen = true
	a.Sync()
	tt.Frame()
	if clipH > 1 {
		t.Fatalf("first frame on open flashed height=%.1f, want 0", clipH)
	}
	tt.Advance(60 * time.Millisecond)
	midOpen := clipH
	for range 12 {
		tt.Advance(50 * time.Millisecond)
	}
	settledOpen := clipH
	if settledOpen < 40 {
		t.Fatalf("settled open drawer height = %.1f, want > 40", settledOpen)
	}
	if midOpen <= 0 || midOpen >= settledOpen-2 {
		t.Fatalf("expected intermediate height on open: mid=%.1f settled=%.1f", midOpen, settledOpen)
	}

	// Arrive 4 live nodes: height must glide smoothly from settledOpen to taller.
	a.Store.Config.MediaCDNOptimize.Snapshot = client.MediaCDNOptimizeSnapshot{
		State: "running",
		Phase: "benchmarking",
		Done:  4,
		Total: 12,
		Nodes: []client.MediaCDNNodeResult{
			{IP: "202.102.11.134", Class: "domestic_cdn", Provider: "alibaba", LatencyMS: 37, SpeedMBps: 19.5},
			{IP: "58.216.60.2", Class: "domestic_cdn", Provider: "kingsoft", LatencyMS: 43, SpeedMBps: 16.9},
			{IP: "17.253.85.140", Class: "apple_edge", Provider: "apple", LatencyMS: 121, SpeedMBps: 16.5},
			{IP: "17.253.87.204", Class: "apple_edge", Provider: "apple", LatencyMS: 112, SpeedMBps: 15.7},
		},
	}
	a.sig.revConfig.Set(a.sig.revConfig.Peek() + 1)
	tt.Frame()
	tt.Advance(60 * time.Millisecond)
	midGrow := clipH
	for range 14 {
		tt.Advance(50 * time.Millisecond)
	}
	settledGrow := clipH
	if settledGrow <= settledOpen+80 {
		t.Fatalf("expected taller height after 4 nodes arrived: before=%.1f after=%.1f", settledOpen, settledGrow)
	}
	if midGrow <= settledOpen+1 || midGrow >= settledGrow-5 {
		t.Fatalf("expected smooth height growth on live nodes: before=%.1f mid=%.1f settled=%.1f", settledOpen, midGrow, settledGrow)
	}
}
