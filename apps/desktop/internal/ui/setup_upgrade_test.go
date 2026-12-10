package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/internal/client"
)

func TestSetupUpgradeGuideToolsStatesAndSkip(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	a, _ := newTestApp(s)
	a.Store.Upgrades.Loaded = true
	a.Store.Upgrades.Tools = []client.UpgradeTool{{
		ID:         client.UpgradeToolFaststartM4A,
		MinVersion: "2.5.0",
		State:      client.UpgradeStateIdle,
		Options: client.UpgradeOptions{
			Scope:           client.UpgradeScopeDB,
			PreserveModTime: client.UpgradeBoolPtr(true),
		},
		Probe: &client.UpgradeProbeSummary{
			Scanned:        1420,
			Actionable:     312,
			Compliant:      1108,
			EstimatedBytes: 184 * (1 << 30) / 10,
			Scope:          client.UpgradeScopeDB,
		},
	}}

	a.OpenUpgradeGuide(true)
	tt := stillTester(a.View, 1280, 800)

	for _, want := range []string{
		"Welcome to the new AMDL",
		"Faststart M4A migration",
		"312 / 1420",
		"Upgrade 312 files",
		"Migration options",
		"Skip for now, run later in Settings",
	} {
		if !tt.HasText(want) {
			t.Fatalf("upgrade guide missing %q in %q", want, tt.Texts())
		}
	}

	// Expand in-place options drawer (U-03) from the quiet footnote row (U-06).
	if err := tt.Click("Migration options"); err != nil {
		t.Fatalf("click Migration options: %v", err)
	}
	tt.Frame()
	if !tt.HasText("SCAN SCOPE") || !tt.HasText("Keep original modified date") {
		t.Fatalf("options drawer did not expand: %q", tt.Texts())
	}

	// Transition to running state and verify background handoff CTA + cancel footnote.
	a.Store.Upgrades.Tools[0].State = client.UpgradeStateRunning
	a.Store.Upgrades.Tools[0].Progress = &client.UpgradeProgress{
		Phase:           "running",
		Processed:       120,
		Total:           312,
		Migrated:        120,
		CurrentItem:     "01. Hotel California.m4a",
		RateBytesPerSec: 468 << 20,
	}
	a.Sync()
	tt.Frame()
	for _, want := range []string{
		"Upgrading Library Containers",
		"120 / 312",
		"01. Hotel California.m4a",
		"Continue in background",
		"Cancel migration",
	} {
		if !tt.HasText(want) {
			t.Fatalf("running state missing %q in %q", want, tt.Texts())
		}
	}

	// Clicking Continue in background leaves setup for Home while keeping upgrade state.
	if err := tt.Click("Continue in background"); err != nil {
		t.Fatalf("click Continue in background: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenHome || a.su.upgradeTools {
		t.Fatalf("expected ScreenHome after background handoff, got screen=%v upgradeTools=%v", a.Screen, a.su.upgradeTools)
	}

	// Re-open in Done state.
	a.Store.Upgrades.Tools[0].State = client.UpgradeStateDone
	a.Store.Upgrades.Tools[0].Progress = nil
	a.Store.Upgrades.Tools[0].Probe.Actionable = 0
	a.Store.Upgrades.Tools[0].LastRun = &client.UpgradeRunSummary{
		Migrated:   312,
		Skipped:    1108,
		DurationMS: 42000,
	}
	a.OpenUpgradeGuide(false)
	tt.Frame()
	if !tt.HasText("Migration Complete") || !tt.HasText("312 upgraded") || !tt.HasText("Open AMDL") {
		t.Fatalf("done state mismatch: %q", tt.Texts())
	}
}

func TestUpgradeDisplayVersion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{"v2.5.0", "2.5"},
		{"2.5.1", "2.5"},
		{"v2.5.0-rc.1", "2.5"},
		{"v3.0.0", "3.0"},
		{"v2.4.1-25-gbee19190-dirty", ""},
		{"v2.4.1-25-gbee19190", ""},
		{"dev", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := upgradeDisplayVersion(tc.in); got != tc.want {
			t.Errorf("upgradeDisplayVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
