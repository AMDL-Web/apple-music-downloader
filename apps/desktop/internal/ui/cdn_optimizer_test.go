package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestMediaCDNAutoStatusPreservesManualField(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(mode.Settings{})
	a.Store.Config.Values = map[string]any{
		"download": map[string]any{"media_cdn_auto": true, "media_cdn_ip": "192.0.2.5"},
	}
	tt := stillTester(func() {
		ui.Column().Style(style.Width(680)).Children(func() {
			for _, f := range fieldsOf("jobs") {
				if f.key == mediaCDNAutoKey || f.key == mediaCDNConfigKey {
					a.fieldRow(f)
				}
			}
		})
	}, 720, 280)
	defer tt.Close()
	tt.Frame()
	before, ok := tt.Find(locales.CdnOptTrigger())
	if !ok {
		t.Fatal("missing manual benchmark")
	}
	const draft = "192.0.2.8"
	a.set.edit.text[mediaCDNConfigKey] = draft
	for _, state := range []string{"pending", "testing", "ready", "unavailable", "standby"} {
		a.Store.Config.MediaCDNStatus = store.MediaCDNStatus{
			State: state, EffectiveValue: strings.Repeat("2001:db8:1234:abcd::1, ", 15) + "2001:db8::1",
		}
		a.sig.revConfig.Set(a.sig.revConfig.Peek() + 1)
		tt.Frame()
		if after, ok := tt.Find(locales.CdnOptTrigger()); !ok || after != before {
			t.Errorf("manual control moved during %s: %v -> %v", state, before, after)
		}
		if a.currentMediaCDNValue() != draft {
			t.Fatalf("%s overwrote a manual draft", state)
		}
	}
}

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
			{ID: "dns", Recommended: true, PoolMBps: 51.2, Samples: []float64{50.4, 51.2, 56.8}},
			{
				ID:       "balanced",
				IPs:      []string{"221.231.47.26", "17.253.85.137"},
				Value:    "221.231.47.26, 17.253.85.137",
				PoolMBps: 43.1,
				Samples:  []float64{37.5, 43.3, 43.1},
				PeakMBps: 56.7,
				ColdMBps: 22.4,
				BestMS:   18,
			},
			{
				ID:       "stable",
				IPs:      []string{"17.253.85.137", "17.253.71.143"},
				Value:    "17.253.85.137, 17.253.71.143",
				PoolMBps: 27.4,
				Samples:  []float64{27.4, 34.3, 24.1},
				PeakMBps: 34.7,
				ColdMBps: 22.4,
				BestMS:   44,
			},
		},
		Alternatives: []client.MediaCDNPreset{
			{ID: "single", Value: "192.0.2.4", IPs: []string{"192.0.2.4"}, PoolMBps: 4.5, Samples: []float64{2.2, 4.5, 4.7}, Timeouts: []bool{true, false, false}},
		},
		Nodes: []client.MediaCDNNodeResult{
			{IP: "221.231.47.26", Class: "domestic_cdn", Provider: "alibaba", PoP: "cn7444", LatencyMS: 18, SpeedMBps: 56.7, HotCache: "hit", ColdMBps: 7.4, ColdCache: "hit"},
			{IP: "17.253.85.137", Class: "apple_edge", Provider: "apple", PoP: "hkhkg1", LatencyMS: 44, SpeedMBps: 34.7, HotCache: "hit", ColdMBps: 22.4, ColdCache: "miss"},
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

	if tt.HasExactText("7.4 MiB/s") || tt.HasExactText("56.7") {
		t.Fatal("cache hit presented as a miss or node speed shown as the pool speed")
	}
	for _, want := range []string{
		locales.CdnOptPresetBalancedTitle(),
		locales.CdnOptPresetStableTitle(),
		locales.CdnOptApplied(),
		locales.CdnOptApply(),
		"221.231.47.26",
		"51.2",
		"43.1",
		"56.7 MiB/s",
		"22.4 MiB/s",
		"HIT",
		"17.253.85.137",
	} {
		if _, ok := tt.Find(want); !ok {
			t.Errorf("completed drawer missing expected text %q; got %v", want, tt.Texts())
		}
	}
	if tt.HasExactText("192.0.2.4") {
		t.Fatal("alternatives expanded by default")
	}
	if err := tt.Click(locales.CdnOptAlternativesToggle(1)); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasExactText("192.0.2.4") || !tt.HasExactText("2.2* / 4.5 / 4.7") || tt.HasExactText("56.7 MiB/s") {
		t.Fatalf("alternative or timeout missing, or node table still open: %v", tt.Texts())
	}
	if err := tt.Click(locales.CdnOptNodesToggle(3)); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasExactText("192.0.2.4") || !tt.HasExactText("56.7 MiB/s") {
		t.Fatal("detail tabs did not switch back")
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

func TestMediaCDNExplicitDNSAndPoolProgress(t *testing.T) {
	t.Parallel()
	if !mediaCDNValuesEqual("", "") || mediaCDNValuesEqual("invalid", "") || mediaCDNValuesEqual("192.0.2.1", "") {
		t.Fatal("DNS card must be applied only when no addresses are pinned")
	}
	if !mediaCDNValuesEqual("192.0.2.1, 192.0.2.2", "192.0.2.2,192.0.2.1") {
		t.Fatal("equivalent pools must have the same applied state")
	}
	last := float32(0)
	for _, phase := range []string{"probing", "benchmarking", "benchmarking_cold", "comparing_pools", "validating"} {
		for i := 0; i <= 6; i++ {
			progress := mediaCDNProgressRatio(client.MediaCDNOptimizeSnapshot{Phase: phase, Done: i, Total: 6})
			if progress < last-0.0001 || progress >= 1 || (i > 0 && progress <= last) {
				t.Fatalf("phase %q sample %d: %v -> %v", phase, i, last, progress)
			}
			last = progress
		}
	}
}

func TestMediaCDNVisibleNetworkRetest(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const path = "/api/v1/config/media-cdn/optimize"
	var starts atomic.Int32
	a, until := demoOver(t, map[string]http.HandlerFunc{
		"GET " + path: func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, 200, map[string]any{"state": "stale", "note": "network_changed"})
		},
		"POST " + path: func(w http.ResponseWriter, r *http.Request) {
			var draft struct {
				Value string `json:"current_value"`
			}
			if json.NewDecoder(r.Body).Decode(&draft) != nil || draft.Value != "192.0.2.19" {
				http.Error(w, "wrong draft", 400)
				return
			}
			starts.Add(1)
			testkit.Reply(w, 202, map[string]any{"state": "running", "phase": "discovering"})
		},
	})
	a.ensureSignals()
	a.set.cdnOptOpen = true
	a.set.edit.text = map[string]string{mediaCDNConfigKey: "192.0.2.19"}
	m := &a.Store.Config.MediaCDNOptimize
	now := time.Now()
	m.Snapshot = client.MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &now, Presets: []client.MediaCDNPreset{{ID: "dns", Recommended: true}}}
	tt := stillTester(func() {
		ui.Column().Style(style.Width(820)).Children(func() {
			a.mediaCDNOptimizerDrawer(func() bool { return false })
		})
	}, 860, 560)
	defer tt.Close()
	tt.Frame()
	tt.Advance(16 * time.Second)
	until(func() bool { return m.Snapshot.State == "stale" || m.Err != "" })
	tt.Frame()
	if m.Err != "" || tt.HasExactText(locales.CdnOptApply()) {
		t.Fatalf("obsolete choices visible: %+v", m)
	}
	tt.Advance(time.Second)
	until(func() bool { return (!m.Running() && starts.Load() == 1) || m.Err != "" })
	tt.Frame()
	tt.Advance(time.Minute)
	if m.Err != "" || m.Snapshot.State != "stale" || m.Running() || starts.Load() != 1 || a.currentMediaCDNValue() != "192.0.2.19" {
		t.Fatalf("repeated network flaps must not loop or overwrite the draft: starts=%d state=%+v", starts.Load(), m)
	}
}
