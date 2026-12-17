package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/internal/client"
)

func TestSetupUpgradeOptionalTagEditing(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	s.DismissUpgrade(client.UpgradeToolFaststartM4A)
	a, _ := newTestApp(s)
	a.Store.Upgrades.Loaded = true
	a.Store.Upgrades.Tools = []client.UpgradeTool{{
		ID: client.UpgradeToolFaststartM4A, State: client.UpgradeStateIdle,
		Probe: &client.UpgradeProbeSummary{Scanned: 4, Actionable: 4, MetadataPadding: 4},
	}}
	a.OpenReleaseWelcome(false, true)
	tt := stillTester(a.View, 1180, 760)
	defer tt.Close()
	if a.currentUpgradeStage() != upgradeStageWelcome || tt.HasText("Skip this step") {
		t.Fatalf("expected welcome stage instead of Faststart wizard: %v", tt.Texts())
	}
	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("advance welcome to skippable rules stage: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Skip this step"); err != nil {
		t.Fatalf("skip optional rules stage to final changes stage: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Faster M4A tag editing · Optional") || tt.HasText("Continue") {
		t.Fatalf("expected optional tag notice on final welcome step: %v", tt.Texts())
	}
	a.markReleaseWelcomeSeen()
	if a.showTagPaddingNotice() || !a.Settings.UpgradeDismissed(client.UpgradeToolFaststartM4A) {
		t.Fatal("the note should only appear once and must not reset the old dismissal")
	}
	a.OpenUpgradeToolGuide(client.UpgradeToolFaststartM4A, false)
	tt.Frame()
	for _, label := range []string{"Not now", "After the first migration", "Same file size"} {
		if !tt.HasText(label) {
			t.Fatalf("missing %q: %v", label, tt.Texts())
		}
	}
	if err := tt.Click("Continue"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText("File size & checksum change") || !tt.HasText("Same file size") {
		t.Fatalf("unexpected padding impact: %v", tt.Texts())
	}
}

func TestUpgradeBackgroundAndRemoteCompatibility(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := mode.DefaultSettings()
	s.Mode, s.LastSeenVersion = mode.Standalone, "2.5"
	a, _ := newTestApp(s)
	// In 2.5 a background run left the local dismissal unset, and the
	// backend might still be connecting when the first frame is drawn.
	a.OpenReleaseWelcome(true, true)
	if a.currentUpgradeStage() != upgradeStageWelcome || !a.showTagPaddingNotice() {
		t.Fatal("previous wizard must not take over the welcome screen again")
	}
	a.Settings.Mode = mode.Remote
	a.Store.Upgrades.Tools = []client.UpgradeTool{{
		ID:    client.UpgradeToolFaststartM4A,
		Probe: &client.UpgradeProbeSummary{Scanned: 1, Compliant: 1},
	}}
	if a.showTagPaddingNotice() || a.supportsTagPadding() {
		t.Fatal("old remote backend cannot offer tag padding migration")
	}
	a.Store.Upgrades.Tools[0].SupportsTagPadding = true
	if !a.showTagPaddingNotice() {
		t.Fatal("capable backend should enable the optional note")
	}
}

func TestSetupUpgradeWizardSteppedFlow(t *testing.T) {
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

	// Single-stage Faststart pipeline: step 1 -> step 2 -> step 3.
	a.OpenUpgradeGuide(true)
	tt := stillTester(a.View, 1280, 800)
	for _, want := range []string{
		"Welcome to the new AMDL",
		"312 / 1420",
		"Previous layout",
		"After migration",
		"Continue",
		"Skip this step",
	} {
		if !tt.HasText(want) {
			t.Fatalf("step 1 missing %q in %q", want, tt.Texts())
		}
	}

	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("step 1 -> 2 Continue: %v", err)
	}
	tt.Frame()
	for _, want := range []string{
		"Before you start",
		"Zero audio re-encoding",
		"File size & checksum change",
		"Original modified time kept by default",
		"Safe to cancel, minimal temp space",
		"Back",
		"Continue",
	} {
		if !tt.HasText(want) {
			t.Fatalf("step 2 missing %q in %q", want, tt.Texts())
		}
	}

	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("step 2 -> 3 Continue: %v", err)
	}
	tt.Frame()
	for _, want := range []string{
		"Choose scope & start",
		"Scan scope",
		"Keep original modified date",
		"Back",
		"Upgrade 312 files",
	} {
		if !tt.HasText(want) {
			t.Fatalf("step 3 missing %q in %q", want, tt.Texts())
		}
	}

	if err := tt.Click("Back"); err != nil {
		t.Fatalf("step 3 -> 2 Back: %v", err)
	}
	tt.Frame()
	if a.su.upgradeStep != 1 || !tt.HasText("Before you start") {
		t.Fatalf("expected step 2 after Back, step=%d texts=%q", a.su.upgradeStep, tt.Texts())
	}

	// Running stage: background handoff + cancel.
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

	if err := tt.Click("Continue in background"); err != nil {
		t.Fatalf("click Continue in background: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenHome || a.upgradePipelineActive() {
		t.Fatalf("expected ScreenHome after background handoff, screen=%v active=%v", a.Screen, a.upgradePipelineActive())
	}

	// Failed state re-entry lands directly on Step 3 (Confirm & Retry).
	a.Store.Upgrades.Tools[0].State = client.UpgradeStateFailed
	a.Store.Upgrades.Tools[0].Progress = nil
	a.Store.Upgrades.Tools[0].LastError = "insufficient free disk space"
	a.OpenUpgradeGuide(false)
	tt.Frame()
	if a.su.upgradeStep != 2 || !tt.HasText("Retry remaining 312 files") || !tt.HasText("insufficient free disk space") {
		t.Fatalf("failed reopen mismatch: step=%d texts=%q", a.su.upgradeStep, tt.Texts())
	}

	// Done state.
	a.Store.Upgrades.Tools[0].State = client.UpgradeStateDone
	a.Store.Upgrades.Tools[0].LastError = ""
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

func TestSetupUpgradeMultiVersionPipeline(t *testing.T) {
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
		Probe: &client.UpgradeProbeSummary{
			Scanned:    1420,
			Actionable: 312,
			Compliant:  1108,
		},
	}}

	legacy := &mode.LegacyWrapper{
		WrapperAddress: "http://127.0.0.1:20020",
		HasWrapperDir:  true,
		Accounts:       []mode.LegacyAccount{{ID: "1", Name: "demo@example.com"}},
	}
	a.OpenUpgradePipeline(legacy, true, true)
	tt := stillTester(a.View, 1280, 800)

	// Stage 1 (Retire Legacy Wrapper) shows quiet stage eyebrow across both stages.
	for _, want := range []string{
		"Stage 1 of 2 · Retire Legacy Wrapper",
		"AMDL · Native Engine",
		"Skip this step",
		"Continue",
	} {
		if !tt.HasText(want) {
			t.Fatalf("pipeline stage 1 step 1 missing %q in %q", want, tt.Texts())
		}
	}

	// Skipping Stage 1 advances smoothly into Stage 2 (Faststart) without exiting.
	if err := tt.Click("Skip this step"); err != nil {
		t.Fatalf("skip stage 1: %v", err)
	}
	tt.Frame()
	if a.su.upgradeStageIdx != 1 || !tt.HasText("Stage 2 of 2 · Faststart M4A") || !tt.HasText("Faststart M4A migration") {
		t.Fatalf("expected pipeline stage 2, idx=%d texts=%q", a.su.upgradeStageIdx, tt.Texts())
	}
}

func TestSetupUpgradeALACToFLACSteppedFlow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	a, _ := newTestApp(s)
	a.Store.Upgrades.Loaded = true
	a.Store.Upgrades.Tools = []client.UpgradeTool{
		{
			ID:         client.UpgradeToolFaststartM4A,
			MinVersion: "2.5.0",
			State:      client.UpgradeStateIdle,
			Probe:      &client.UpgradeProbeSummary{Scanned: 1420, Actionable: 0, Compliant: 1420},
		},
		{
			ID:         client.UpgradeToolALACToFLAC,
			MinVersion: "2.5.0",
			State:      client.UpgradeStateIdle,
			Options: client.UpgradeOptions{
				Scope:            client.UpgradeScopeDB,
				PreserveModTime:  client.UpgradeBoolPtr(true),
				CompressionLevel: client.UpgradeIntPtr(5),
				CoverMode:        client.UpgradeCoverModeAllJPEG,
			},
			Probe: &client.UpgradeProbeSummary{
				Scanned:         1420,
				Actionable:      588,
				Compliant:       412,
				Unsupported:     420,
				OversizedCovers: 11,
				DamagedSources:  2,
				DamagedFiles: []client.UpgradeProbeDamagedFile{
					{Path: "YOASOBI/THE BOOK 3/01. 勇者.m4a", DamagedEscapeFrames: 2, PatchedPackets: 2, SampleRate: 96000},
					{Path: "Kenshi Yonezu/LOST CORNER/03. KICK BACK.m4a", DamagedEscapeFrames: 1, Untouched: true, SampleRate: 48000},
				},
				ExistingFLAC:      1,
				ExistingFLACFiles: []string{"Ado/Kyogen/02. Odo.m4a"},
				DBPathSync:        1,
				DBPathSyncFiles:   []string{"Vaundy/strobo/04. Tokyo Flash.flac"},
				EstimatedBytes:    342 * (1 << 30) / 10,
				Scope:             client.UpgradeScopeDB,
			},
		},
	}

	a.OpenUpgradeToolGuide(client.UpgradeToolALACToFLAC, false)
	tt := stillTester(a.View, 1280, 800)
	for _, want := range []string{
		"ALAC to FLAC conversion",
		"589 / 1420",
		"11 tracks carry >16 MiB embedded PNG covers",
		"FLAC frames (MD5)",
		"Continue",
	} {
		if !tt.HasText(want) {
			t.Fatalf("flac step 1 missing %q in %q", want, tt.Texts())
		}
	}

	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("flac step 1 -> 2: %v", err)
	}
	tt.Frame()
	for _, want := range []string{
		"Before you start",
		"Bit-for-bit lossless",
		"Only ALAC tracks converted",
		"16 MiB cover limit",
		"Safe & cancellable",
	} {
		if !tt.HasText(want) {
			t.Fatalf("flac step 2 missing %q in %q", want, tt.Texts())
		}
	}

	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("flac step 2 -> 3: %v", err)
	}
	tt.Frame()
	for _, want := range []string{
		"Choose scope & options",
		"Scan scope",
		"Keep original modified date",
		"Embedded cover",
		"All to JPEG",
		"Oversized only",
		"Keep original",
		"Continue",
	} {
		if !tt.HasText(want) {
			t.Fatalf("flac step 3 missing %q in %q", want, tt.Texts())
		}
	}

	// Switching scope while Probe.Scope is still "db" must show Rescan instead
	// of advancing with stale DB probe results.
	a.su.upgradeScope = client.UpgradeScopeDir
	a.Sync()
	tt.Frame()
	if !tt.HasText("Scan again") || tt.HasText("Continue") {
		t.Fatalf("expected Scan again when scope != Probe.Scope, texts=%q", tt.Texts())
	}
	a.su.upgradeScope = client.UpgradeScopeDB
	a.Sync()
	tt.Frame()

	// U-02: switching between Ready (oversized warning), Scanning (progress bar),
	// and Ready (no oversized covers) must keep the options panel Y strictly constant.
	scopeRect := func(label string) ui.Rect {
		r, ok := tt.Find("Scan scope")
		if !ok {
			t.Fatalf("%s: missing Scan scope in %q", label, tt.Texts())
		}
		return r
	}
	baseY := scopeRect("ready-oversized").Y

	a.Store.Upgrades.Tools[1].State = client.UpgradeStateScanning
	a.Store.Upgrades.Tools[1].Progress = &client.UpgradeProgress{Phase: "scanning", Processed: 1275, Total: 1420}
	a.Sync()
	tt.Frame()
	if got := scopeRect("scanning").Y; got-baseY > 0.5 || baseY-got > 0.5 {
		t.Fatalf("SCAN SCOPE shifted vertically on Scanning: got Y=%.1f, want %.1f", got, baseY)
	}

	a.Store.Upgrades.Tools[1].State = client.UpgradeStateIdle
	a.Store.Upgrades.Tools[1].Progress = nil
	a.Store.Upgrades.Tools[1].Probe.OversizedCovers = 0
	a.Sync()
	tt.Frame()
	if got := scopeRect("ready-clean").Y; got-baseY > 0.5 || baseY-got > 0.5 {
		t.Fatalf("SCAN SCOPE shifted vertically on clean Ready: got Y=%.1f, want %.1f", got, baseY)
	}

	// Step 3 -> Step 4 (Review & convert): shows damaged files + non-strictly-lossless explanation.
	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("flac step 3 -> 4: %v", err)
	}
	tt.Frame()
	for _, want := range []string{
		"Review & convert",
		"Source damaged (2)",
		"Source ALAC frames are already damaged; converted FLAC is not strictly lossless.",
		"YOASOBI/THE BOOK 3/01. 勇者.m4a",
		"2 frames · END patched",
		"Kenshi Yonezu/LOST CORNER/03. KICK BACK.m4a",
		"1 frame · untouched",
		"Convert 588 files to FLAC",
	} {
		if !tt.HasText(want) {
			t.Fatalf("flac step 4 damaged preview missing %q in %q", want, tt.Texts())
		}
	}

	// U-02: switching tabs between Source damaged, Existing .flac, and Sync DB paths
	// must keep the primary CTA Y strictly constant (0px vertical jitter).
	ctaY := func(label string) float32 {
		r, ok := tt.Find("Convert 588 files to FLAC")
		if !ok {
			t.Fatalf("%s: missing CTA in %q", label, tt.Texts())
		}
		return r.Y
	}
	baseCTAY := ctaY("tab-damaged")

	if err := tt.Click("Existing .flac (1)"); err != nil {
		t.Fatalf("click Existing .flac tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Ado/Kyogen/02. Odo.m4a") || !tt.HasText("Exists · skipped") {
		t.Fatalf("existing .flac tab missing file in %q", tt.Texts())
	}
	if got := ctaY("tab-existing"); got-baseCTAY > 0.5 || baseCTAY-got > 0.5 {
		t.Fatalf("CTA shifted vertically on Existing .flac tab: got Y=%.1f, want %.1f", got, baseCTAY)
	}

	if err := tt.Click("Sync DB paths (1)"); err != nil {
		t.Fatalf("click Sync DB paths tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Vaundy/strobo/04. Tokyo Flash.flac") || !tt.HasText("Sync DB path") {
		t.Fatalf("sync DB paths tab missing file in %q", tt.Texts())
	}
	if got := ctaY("tab-sync"); got-baseCTAY > 0.5 || baseCTAY-got > 0.5 {
		t.Fatalf("CTA shifted vertically on Sync DB paths tab: got Y=%.1f, want %.1f", got, baseCTAY)
	}

	// Hook sync-only state (Actionable=0, DBPathSync=4) must offer Sync DB paths CTA.
	a.Store.Upgrades.Tools[1].Probe.Actionable = 0
	a.Store.Upgrades.Tools[1].Probe.DamagedSources = 0
	a.Store.Upgrades.Tools[1].Probe.DamagedFiles = nil
	a.Store.Upgrades.Tools[1].Probe.ExistingFLAC = 0
	a.Store.Upgrades.Tools[1].Probe.ExistingFLACFiles = nil
	a.Store.Upgrades.Tools[1].Probe.DBPathSync = 4
	a.Sync()
	tt.Frame()
	if !tt.HasText("Sync 4 DB paths") {
		t.Fatalf("expected Sync 4 DB paths CTA in %q", tt.Texts())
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

func TestSetupUpgradeReleaseWelcomeFlow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	fullTools := func() []client.UpgradeTool {
		return []client.UpgradeTool{
			{
				ID:         client.UpgradeToolFaststartM4A,
				MinVersion: "2.5.0",
				State:      client.UpgradeStateIdle,
				Options:    client.UpgradeOptions{Scope: client.UpgradeScopeDB, PreserveModTime: client.UpgradeBoolPtr(true)},
				Probe:      &client.UpgradeProbeSummary{Scanned: 1420, Actionable: 312, Compliant: 1108, Scope: client.UpgradeScopeDB},
			},
			{
				ID:         client.UpgradeToolALACToFLAC,
				MinVersion: "2.5.0",
				State:      client.UpgradeStateIdle,
				Options:    client.UpgradeOptions{Scope: client.UpgradeScopeDB, PreserveModTime: client.UpgradeBoolPtr(true), CoverMode: client.UpgradeCoverModeAllJPEG},
				Probe:      &client.UpgradeProbeSummary{Scanned: 1420, Actionable: 588, Compliant: 412, Unsupported: 420, Scope: client.UpgradeScopeDB},
			},
		}
	}

	t.Run("Faststart leads before 2.6 highlights and changes; FLAC stays opt-in tool button", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		s.PendingWelcomeVersion = "2.6"
		a, act := newTestApp(s)
		a.AppVersion = "v2.6.0"
		a.Store.Upgrades.Loaded = true
		a.Store.Upgrades.Tools = fullTools()

		a.OpenReleaseWelcome(true, true)
		tt := stillTester(a.View, 1280, 800)
		defer tt.Close()

		// Stage 1: Faststart M4A (recommended) leads with app icon & welcome title.
		for _, want := range []string{
			"Stage 1 of 4 · Faststart M4A",
			"Welcome to AMDL 2.6",
			"312 / 1420",
			"Skip guide",
			"Skip this step",
			"Continue",
		} {
			if !tt.HasText(want) {
				t.Fatalf("stage 1 (Faststart) missing %q in %q", want, tt.Texts())
			}
		}

		// Skipping Faststart goes directly to Stage 2: More in AMDL 2.6 (FLAC is NOT auto-expanded).
		if err := tt.Click("Skip this step"); err != nil {
			t.Fatalf("skip Faststart -> What's New: %v", err)
		}
		tt.Frame()
		for _, want := range []string{
			"Stage 2 of 4 · What's New",
			"More in AMDL 2.6",
			"Lossless playback",
			"Processing rules & AI",
			"Refreshed settings & appearance",
			"Faster delivery & companion tools",
			"Back",
			"Continue",
			"Skip guide",
		} {
			if !tt.HasText(want) {
				t.Fatalf("stage 2 (What's New) missing %q in %q", want, tt.Texts())
			}
		}

		// Continue enters Stage 3 (Rules & AI, Optional): Step 1 Rules playground with native Skip this step.
		if err := tt.Click("Continue"); err != nil {
			t.Fatalf("What's New -> Rules & AI: %v", err)
		}
		tt.Frame()
		for _, want := range []string{
			"Stage 3 of 4 · Rules & AI (Optional)",
			"Try processing rules",
			"Strip EP/Single",
			"Artist separator",
			"Year-only DATE",
			"Filename feat.",
			"Glass Weather - EP",
			"Save path",
			"Back",
			"Skip this step",
			"Continue",
			"Skip guide",
		} {
			if !tt.HasText(want) {
				t.Fatalf("stage 3 step 1 (Rules playground) missing %q in %q", want, tt.Texts())
			}
		}

		// Continue advances to Stage 3 Step 2: Draft rules with AI prompt walkthrough.
		if err := tt.Click("Continue"); err != nil {
			t.Fatalf("Rules & AI step 1 -> 2: %v", err)
		}
		tt.Frame()
		for _, want := range []string{
			"Stage 3 of 4 · Rules & AI (Optional)",
			"Draft rules with AI",
			"Open rules",
			"Copy prompt",
			"Describe goal to any AI",
			"Paste JSON & verify",
			"Copy AI prompt",
			"Back",
			"Continue",
			"Skip guide",
		} {
			if !tt.HasText(want) {
				t.Fatalf("stage 3 step 2 (AI prompt) missing %q in %q", want, tt.Texts())
			}
		}

		// Continue advances to Stage 4: Settings, defaults & add-ons.
		if err := tt.Click("Continue"); err != nil {
			t.Fatalf("Rules & AI -> Final Setup: %v", err)
		}
		tt.Frame()
		for _, want := range []string{
			"Stage 4 of 4 · Final Setup",
			"Settings, defaults & add-ons",
			"Artist separator moved to Processing rules",
			"Open rules",
			"ALACBROKEN marker",
			"Back",
			"Open AMDL",
		} {
			if !tt.HasText(want) {
				t.Fatalf("stage 4 (Settings & Add-ons) missing %q in %q", want, tt.Texts())
			}
		}
		if tt.HasText("Skip guide") {
			t.Fatalf("final What's New page should not show redundant top-right Skip guide")
		}

		if err := tt.Click("Open AMDL"); err != nil {
			t.Fatalf("click Open AMDL: %v", err)
		}
		tt.Frame()
		if a.Screen != ScreenHome || a.upgradePipelineActive() {
			t.Fatalf("expected ScreenHome after welcome completion, screen=%v active=%v", a.Screen, a.upgradePipelineActive())
		}
		if act.applied.LastSeenVersion != "2.6" || act.applied.PendingWelcomeVersion != "" {
			t.Fatalf("expected LastSeenVersion=2.6 and cleared PendingWelcomeVersion, got %+v", act.applied)
		}
	})

	t.Run("top-right Skip guide exits the entire flow immediately and marks version seen", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		a, act := newTestApp(s)
		a.AppVersion = "v2.6.0"
		a.Store.Upgrades.Loaded = true
		a.Store.Upgrades.Tools = fullTools()

		a.OpenReleaseWelcome(true, true)
		tt := stillTester(a.View, 1280, 800)
		defer tt.Close()

		if err := tt.Click("Skip guide"); err != nil {
			t.Fatalf("click Skip guide: %v", err)
		}
		tt.Frame()
		if a.Screen != ScreenHome || a.upgradePipelineActive() {
			t.Fatalf("Skip guide should exit directly to ScreenHome, screen=%v active=%v", a.Screen, a.upgradePipelineActive())
		}
		if act.applied.LastSeenVersion != "2.6" {
			t.Fatalf("Skip guide should persist LastSeenVersion=2.6, got %+v", act.applied)
		}
	})

	t.Run("moving running Faststart to background advances to What's New instead of skipping it", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		a, act := newTestApp(s)
		a.AppVersion = "v2.6.0"
		a.Store.Upgrades.Loaded = true
		tools := fullTools()
		tools[0].State = client.UpgradeStateRunning
		tools[0].Progress = &client.UpgradeProgress{
			Phase:       "running",
			Processed:   40,
			Total:       312,
			Migrated:    40,
			CurrentItem: "01. Hotel California.m4a",
		}
		a.Store.Upgrades.Tools = tools

		a.OpenReleaseWelcome(true, true)
		tt := stillTester(a.View, 1280, 800)
		defer tt.Close()

		if !tt.HasText("Background & continue") {
			t.Fatalf("expected Background & continue when more stages follow, texts=%q", tt.Texts())
		}
		if err := tt.Click("Background & continue"); err != nil {
			t.Fatalf("click Background & continue: %v", err)
		}
		tt.Frame()
		if a.currentUpgradeStage() != upgradeStageWelcome || !tt.HasText("More in AMDL 2.6") {
			t.Fatalf("expected What's New stage after moving running Faststart to background, stage=%q texts=%q", a.currentUpgradeStage(), tt.Texts())
		}
		// Continue enters Rules & AI, and native Skip this step jumps directly to Settings & Add-ons.
		if err := tt.Click("Continue"); err != nil {
			t.Fatalf("click Continue on What's New: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Skip this step"); err != nil {
			t.Fatalf("click Skip this step on optional Rules & AI stage: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Open AMDL"); err != nil {
			t.Fatalf("click Open AMDL: %v", err)
		}
		tt.Frame()
		if a.Screen != ScreenHome || act.applied.LastSeenVersion != "2.6" {
			t.Fatalf("expected ScreenHome and LastSeenVersion=2.6, screen=%v settings=%+v", a.Screen, act.applied)
		}
		if !act.applied.UpgradeDismissed(client.UpgradeToolFaststartM4A) {
			t.Fatal("sending a migration to the background must dismiss the old wizard")
		}
	})

	t.Run("blocking legacy wrapper leads the 3-stage pipeline before Faststart and highlights", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		a, _ := newTestApp(s)
		a.AppVersion = "v2.5.0"
		a.Store.Upgrades.Loaded = true
		a.Store.Upgrades.Tools = fullTools()
		legacy := &mode.LegacyWrapper{
			WrapperAddress: "http://127.0.0.1:20020",
			HasWrapperDir:  true,
			Accounts:       []mode.LegacyAccount{{ID: "1", Name: "demo@example.com"}},
		}

		a.OpenReleaseUpgrade(true, legacy, true, true)
		tt := stillTester(a.View, 1280, 800)
		defer tt.Close()

		// Blocking legacy cleanup must be Stage 1 of 5 and hide Skip guide until resolved.
		if !tt.HasText("Stage 1 of 5 · Retire Legacy Wrapper") || tt.HasText("Skip guide") {
			t.Fatalf("expected blocking legacy stage 1 of 5 without Skip guide, texts=%q", tt.Texts())
		}
		if err := tt.Click("Skip this step"); err != nil {
			t.Fatalf("skip legacy to faststart: %v", err)
		}
		tt.Frame()
		if a.currentUpgradeStage() != upgradeStageFaststart || !tt.HasText("Stage 2 of 5 · Faststart M4A") || !tt.HasText("Skip guide") {
			t.Fatalf("expected stage 2 Faststart with Skip guide available, stage=%q texts=%q", a.currentUpgradeStage(), tt.Texts())
		}
	})
}

func TestSetupWASMConsoleWelcomeFlow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	s := mode.DefaultSettings()
	s.Mode = mode.Remote
	s.RemoteURL = "http://127.0.0.1:18570"
	a, _ := newTestApp(s)
	a.AppVersion = "v2.6.0-beta.1"
	a.BrowserConsole = true

	var switchedClassic bool
	var seenVersion string
	a.SwitchToClassicConsole = func() { switchedClassic = true }
	a.MarkWASMWelcomeSeen = func(v string) { seenVersion = v }

	a.OpenWASMConsoleWelcome(true)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()

	for _, want := range []string{
		"Beta Preview",
		"Welcome to the WebAssembly Console",
		"Refined motion & fluid transitions",
		"Cross-compiled from desktop with MyGo",
		"Higher browser resource usage",
		"Switch back to classic anytime",
		"Switch to classic",
		"Open AMDL",
	} {
		if !tt.HasText(want) {
			t.Fatalf("WASM welcome missing %q in %q", want, tt.Texts())
		}
	}
	if tt.HasText("Close") || tt.HasText("Skip guide") {
		t.Fatalf("first-visit WASM welcome must not show Close or Skip guide: %q", tt.Texts())
	}

	// Returning to the classic console from the welcome screen must not mark
	// the WASM welcome as seen.
	if err := tt.Click("Switch to classic"); err != nil {
		t.Fatalf("click Switch to classic: %v", err)
	}
	if !switchedClassic || seenVersion != "" {
		t.Fatalf("switchedClassic=%v seenVersion=%q, want true and empty", switchedClassic, seenVersion)
	}

	// Entering AMDL persists the current version and navigates to ScreenHome.
	if err := tt.Click("Open AMDL"); err != nil {
		t.Fatalf("click Open AMDL: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenHome || seenVersion != "v2.6.0-beta.1" {
		t.Fatalf("screen=%v seenVersion=%q, want ScreenHome and v2.6.0-beta.1", a.Screen, seenVersion)
	}
}

func TestWelcome26ChangesAndALACBrokenToggle(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var (
		mu       sync.Mutex
		disabled = []string{"COMPOSER"}
		puts     int
		locked   = map[string]string{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/config":
			mu.Lock()
			if r.Method == http.MethodPut {
				var body struct {
					Download struct {
						DisabledTags []string `json:"disabled_tags"`
					} `json:"download"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					mu.Unlock()
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				disabled = slices.Clone(body.Download.DisabledTags)
				puts++
			}
			snap := slices.Clone(disabled)
			lockedCopy := make(map[string]string, len(locked))
			for k, v := range locked {
				lockedCopy[k] = v
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config":      map[string]any{"download": map[string]any{"disabled_tags": snap}},
				"persisted":   true,
				"locked_keys": lockedCopy,
			})
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			<-r.Context().Done()
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)

	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	s.LastSeenVersion = "2.5"
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	a, until := threadApp(t, s, c, nil)
	act := a.Act.(*fakeActions)
	a.AppVersion = "v2.6.0"
	var playerInstallCalls int
	a.Player = NewPlayback(false)
	a.Player.Available.Set(true)
	a.Player.Manage = func(remove bool) {
		if !remove {
			playerInstallCalls++
			a.Player.Busy.Set(true)
		}
	}

	// Upgrading from 2.5 skips the old Faststart wizard and lands directly on 2.6 highlights.
	a.OpenReleaseWelcome(true, true)
	tt := stillTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)

	until(func() bool {
		return a.Store.Config.Values != nil
	})
	tt.Frame()

	for _, want := range []string{
		"Welcome to AMDL 2.6",
		"Lossless playback",
		"Processing rules & AI",
		"Refreshed settings & appearance",
		"Faster delivery & companion tools",
		"Continue",
	} {
		if !tt.HasText(want) {
			t.Fatalf("welcome step 1 missing %q in %q", want, tt.Texts())
		}
	}

	ctaStep1, ok := tt.Find("Continue")
	if !ok {
		t.Fatalf("missing Continue button on step 1")
	}

	// Stage 2 Step 1: interactive processing rules sandbox (skippable via native Skip this step).
	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("advance to stage 2 (rules sandbox): %v", err)
	}
	tt.Frame()
	ctaStep2, ok := tt.Find("Continue")
	if !ok {
		t.Fatalf("missing Continue button on stage 2 step 1")
	}
	if ctaStep2.Y != ctaStep1.Y {
		t.Fatalf("footer jumped vertically between stage 1 and stage 2: stage1.Y=%.1f stage2.Y=%.1f", ctaStep1.Y, ctaStep2.Y)
	}
	if !tt.HasText("Stage 2 of 3 · Rules & AI (Optional)") || !tt.HasText("Skip this step") {
		t.Fatalf("expected native skippable Rules & AI stage kicker and Skip this step: %q", tt.Texts())
	}
	if !tt.HasText("Demo only; never changes your config.") || !tt.HasText("Glass Weather") {
		t.Fatalf("expected demo disclaimer and live EP/Single preview: %q", tt.Texts())
	}
	libFactBefore, ok := tt.Find("Live library preview")
	if !ok {
		t.Fatalf("missing Live library preview fact on step 2: %q", tt.Texts())
	}
	// Editing the sample input updates the live output immediately without saving config.
	a.su.welcomeRuleInputSig.Set("First Love - Single")
	tt.Frame()
	if !tt.HasText("Mira Solenne/First Love/01. Track.m4a") {
		t.Fatalf("live sample edit did not rewrite path: %q", tt.Texts())
	}
	for _, tc := range []struct {
		preset string
		want   string
	}{
		{"Artist separator", "Mira Solenne; Nightjar Coast"},
		{"Year-only DATE", "2026"},
		{"Filename feat.", "Unchanged"},
		{"Strip EP/Single", "Mira Solenne/Glass Weather/01. Track.m4a"},
	} {
		if err := tt.Click(tc.preset); err != nil {
			t.Fatalf("click preset %q: %v", tc.preset, err)
		}
		tt.Frame()
		if !tt.HasText(tc.want) {
			t.Fatalf("preset %q missing %q in %q", tc.preset, tc.want, tt.Texts())
		}
		if libFactAfter, ok := tt.Find("Live library preview"); !ok || libFactAfter != libFactBefore {
			t.Fatalf("preset %q shifted step 2 layout geometry: before=%+v after=%+v", tc.preset, libFactBefore, libFactAfter)
		}
	}
	// Editing separator in Artist separator mode rewrites output live.
	if err := tt.Click("Artist separator"); err != nil {
		t.Fatalf("click Artist separator: %v", err)
	}
	tt.Frame()
	a.su.welcomeRuleSepSig.Set(" / ")
	tt.Frame()
	if !tt.HasText("Mira Solenne / Nightjar Coast") {
		t.Fatalf("live separator edit did not update output: %q", tt.Texts())
	}

	// Step 3: interactive AI prompt walkthrough + real clipboard copy.
	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("advance to step 3 (AI prompt): %v", err)
	}
	tt.Frame()
	ctaStep3, ok := tt.Find("Continue")
	if !ok {
		t.Fatalf("missing Continue button on step 3")
	}
	if ctaStep3.Y != ctaStep1.Y {
		t.Fatalf("footer jumped vertically on step 3: step1.Y=%.1f step3.Y=%.1f", ctaStep1.Y, ctaStep3.Y)
	}
	wantGuideURL := "https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/refs/tags/v2.6.0/docs/processing-rules-ai.md"
	if !tt.HasText("Draft rules with AI") || !tt.HasText(wantGuideURL) {
		t.Fatalf("step 3 missing AI prompt title or versioned guide URL: %q", tt.Texts())
	}
	copyBtnBefore, ok := tt.Find("Copy AI prompt")
	if !ok {
		t.Fatalf("missing Copy AI prompt button on step 3: %q", tt.Texts())
	}
	if err := tt.Click("Copy AI prompt"); err != nil {
		t.Fatalf("click Copy AI prompt: %v", err)
	}
	tt.Frame()
	if !strings.Contains(act.copied, "Help me create an AMDL rule") || !strings.Contains(act.copied, wantGuideURL) {
		t.Fatalf("expected copied clipboard text to contain localized AI prompt and guide URL, got %q", act.copied)
	}
	copiedBtnAfter, ok := tt.Find("Copied")
	if !ok {
		t.Fatalf("expected Copied feedback after copying AI prompt: %q", tt.Texts())
	}
	if copiedBtnAfter.W != copyBtnBefore.W || copiedBtnAfter.Y != copyBtnBefore.Y {
		t.Fatalf("copy button shifted geometry when flipping to Copied: before=%+v after=%+v", copyBtnBefore, copiedBtnAfter)
	}

	// Step 4: changed settings & ALACBROKEN default toggle.
	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("advance to step 4 (changes): %v", err)
	}
	tt.Frame()
	ctaStep4, ok := tt.Find("Open AMDL")
	if !ok {
		t.Fatalf("missing Open AMDL button on step 4")
	}
	if ctaStep4.Y != ctaStep1.Y {
		t.Fatalf("footer jumped vertically on step 4: step1.Y=%.1f step4.Y=%.1f", ctaStep1.Y, ctaStep4.Y)
	}
	if !a.welcomeALACBrokenEnabled() {
		t.Fatal("ALACBROKEN tag writing should default to enabled")
	}
	bodyBefore, ok := tt.Find("Only marks damaged Apple sources; change anytime under Quality › File verification.")
	if !ok {
		t.Fatalf("missing ALACBROKEN body before toggle: %q", tt.Texts())
	}

	// Click the real toggle widget to turn off ALACBROKEN tag writing: must preserve COMPOSER.
	if err := tt.Click("ALACBROKEN marker"); err != nil {
		t.Fatalf("click ALACBROKEN toggle off: %v", err)
	}
	until(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return puts == 1 && slices.Equal(disabled, []string{"COMPOSER", "ALACBROKEN"}) && !a.Store.Config.Saving[disabledTagsConfigKey]
	})
	tt.Frame()
	if a.welcomeALACBrokenEnabled() {
		t.Fatal("expected ALACBROKEN to report disabled after toggling off")
	}
	if bodyAfter, ok := tt.Find("Only marks damaged Apple sources; change anytime under Quality › File verification."); !ok || bodyAfter != bodyBefore {
		t.Fatalf("ALACBROKEN toggle shifted layout geometry: before=%+v after=%+v", bodyBefore, bodyAfter)
	}

	// Click the real toggle widget again to re-enable ALACBROKEN tag writing.
	if err := tt.Click("ALACBROKEN marker"); err != nil {
		t.Fatalf("click ALACBROKEN toggle on: %v", err)
	}
	until(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return puts == 2 && slices.Equal(disabled, []string{"COMPOSER"}) && !a.Store.Config.Saving[disabledTagsConfigKey]
	})
	tt.Frame()
	if !a.welcomeALACBrokenEnabled() {
		t.Fatal("expected ALACBROKEN to report enabled after toggling back on")
	}

	// Optional player add-on row invokes Player.Manage(false) without shifting button width.
	installBtnBefore, ok := tt.Find("Install player")
	if !ok {
		t.Fatalf("missing Install player button on stage 3: %q", tt.Texts())
	}
	if err := tt.Click("Install player"); err != nil {
		t.Fatalf("click Install player: %v", err)
	}
	tt.Frame()
	if playerInstallCalls != 1 || !tt.HasText("Working…") {
		t.Fatalf("expected player install start and Working… state, calls=%d texts=%q", playerInstallCalls, tt.Texts())
	}
	workingBtn, ok := tt.Find("Working…")
	if !ok || workingBtn.W != installBtnBefore.W || workingBtn.Y != installBtnBefore.Y {
		t.Fatalf("player install button shifted geometry: before=%+v after=%+v", installBtnBefore, workingBtn)
	}
	a.Player.Busy.Set(false)
	a.Player.Installed.Set(true)
	tt.Frame()
	if !tt.HasText("Installed") {
		t.Fatalf("expected Installed state after player finishes installing: %q", tt.Texts())
	}

	// Stepping back traverses Stage 2 Step 2 (AI) -> Stage 2 Step 1 (Rules), and Skip this step jumps back to Stage 3.
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("step back to AI prompt: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Draft rules with AI") {
		t.Fatalf("expected AI prompt step after first Back: %q", tt.Texts())
	}
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("step back to rules playground: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Try processing rules") {
		t.Fatalf("expected rules playground step after second Back: %q", tt.Texts())
	}
	if err := tt.Click("Skip this step"); err != nil {
		t.Fatalf("skip Rules & AI stage to Settings & Add-ons: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Settings, defaults & add-ons") {
		t.Fatalf("expected Settings & Add-ons stage after Skip this step: %q", tt.Texts())
	}

	// Locked download.disabled_tags prevents clicks from sending PUTs.
	a.Store.Config.LockedKeys = map[string]string{disabledTagsConfigKey: "env"}
	a.Sync()
	tt.Frame()
	_ = tt.Click("ALACBROKEN marker")
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	gotPuts := puts
	mu.Unlock()
	if gotPuts != 2 || !a.welcomeALACBrokenEnabled() {
		t.Fatalf("locked key must ignore toggle: puts=%d enabled=%v", gotPuts, a.welcomeALACBrokenEnabled())
	}

	// Direct "Open rules" shortcut exits welcome, marks 2.6 seen, and lands in Settings -> rules.
	if err := tt.Click("Open rules"); err != nil {
		t.Fatalf("click Open rules: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenSettings || a.set.page != "rules" || act.applied.LastSeenVersion != "2.6" {
		t.Fatalf("expected ScreenSettings(rules) and LastSeenVersion=2.6, screen=%v page=%q settings=%+v", a.Screen, a.set.page, act.applied)
	}
}

func TestWelcome26DeferredALACBrokenFlushWhenConfigLoadsLate(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	releaseConfig := make(chan struct{})
	var (
		mu       sync.Mutex
		disabled = []string{"COPYRIGHT"}
		puts     int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/config":
			if r.Method == http.MethodGet {
				<-releaseConfig
			}
			mu.Lock()
			if r.Method == http.MethodPut {
				var body struct {
					Download struct {
						DisabledTags []string `json:"disabled_tags"`
					} `json:"download"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
					disabled = slices.Clone(body.Download.DisabledTags)
					puts++
				}
			}
			snap := slices.Clone(disabled)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config":    map[string]any{"download": map[string]any{"disabled_tags": snap}},
				"persisted": true,
			})
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			<-r.Context().Done()
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)

	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	s.LastSeenVersion = "2.5"
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	a, until := threadApp(t, s, c, nil)
	a.AppVersion = "v2.6.0"

	a.OpenReleaseWelcome(false, true)
	tt := stillTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	if err := tt.Click("Continue"); err != nil {
		t.Fatalf("advance to skippable rules stage: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Skip this step"); err != nil {
		t.Fatalf("skip rules stage to changes stage: %v", err)
	}
	tt.Frame()

	// Toggle off before GET /api/v1/config has returned.
	if err := tt.Click("ALACBROKEN marker"); err != nil {
		t.Fatalf("toggle off while config in flight: %v", err)
	}
	tt.Frame()
	if a.welcomeALACBrokenEnabled() || !a.su.welcomeALACBrokenDirty {
		t.Fatalf("expected local off + dirty intent before config arrives, enabled=%v dirty=%v", a.welcomeALACBrokenEnabled(), a.su.welcomeALACBrokenDirty)
	}

	// Once config arrives, the deferred preference merges with existing COPYRIGHT and flushes automatically.
	close(releaseConfig)
	until(func() bool {
		return a.Store.Config.Values != nil
	})
	tt.Frame()
	until(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return puts == 1 && slices.Equal(disabled, []string{"COPYRIGHT", "ALACBROKEN"}) && !a.Store.Config.Saving[disabledTagsConfigKey]
	})
}
