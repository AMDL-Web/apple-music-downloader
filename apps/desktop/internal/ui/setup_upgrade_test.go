package ui

import (
	"testing"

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
	if !tt.HasText("Faster M4A tag editing · Optional") || tt.HasText("Continue") {
		t.Fatalf("expected only a release note: %v", tt.Texts())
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

	t.Run("Faststart leads before More in AMDL 2.5; FLAC stays opt-in tool button", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		s.PendingWelcomeVersion = "2.5"
		a, act := newTestApp(s)
		a.AppVersion = "v2.5.0"
		a.Store.Upgrades.Loaded = true
		a.Store.Upgrades.Tools = fullTools()

		a.OpenReleaseWelcome(true, true)
		tt := stillTester(a.View, 1280, 800)
		defer tt.Close()

		// Stage 1: Faststart M4A (recommended) leads with app icon & welcome title.
		for _, want := range []string{
			"Stage 1 of 2 · Faststart M4A",
			"Welcome to AMDL 2.5",
			"312 / 1420",
			"Skip guide",
			"Skip this step",
			"Continue",
		} {
			if !tt.HasText(want) {
				t.Fatalf("stage 1 (Faststart) missing %q in %q", want, tt.Texts())
			}
		}

		// Skipping Faststart goes directly to Stage 2: More in AMDL 2.5 (FLAC is NOT auto-expanded).
		if err := tt.Click("Skip this step"); err != nil {
			t.Fatalf("skip Faststart -> What's New: %v", err)
		}
		tt.Frame()
		for _, want := range []string{
			"Stage 2 of 2 · What's New",
			"More in AMDL 2.5",
			"Native lossless FLAC & library converter",
			"Smoother, rebuilt desktop app",
			"Multi-account balancing & faster downloads",
			"Readable errors & one-click diagnostics",
			"Back",
			"Open AMDL",
		} {
			if !tt.HasText(want) {
				t.Fatalf("stage 2 (What's New) missing %q in %q", want, tt.Texts())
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
		if act.applied.LastSeenVersion != "2.5" || act.applied.PendingWelcomeVersion != "" {
			t.Fatalf("expected LastSeenVersion=2.5 and cleared PendingWelcomeVersion, got %+v", act.applied)
		}
	})

	t.Run("top-right Skip guide exits the entire flow immediately and marks version seen", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		a, act := newTestApp(s)
		a.AppVersion = "v2.5.0"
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
		if act.applied.LastSeenVersion != "2.5" {
			t.Fatalf("Skip guide should persist LastSeenVersion=2.5, got %+v", act.applied)
		}
	})

	t.Run("moving running Faststart to background advances to What's New instead of skipping it", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		a, act := newTestApp(s)
		a.AppVersion = "v2.5.0"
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
		if a.currentUpgradeStage() != upgradeStageWelcome || !tt.HasText("More in AMDL 2.5") {
			t.Fatalf("expected What's New stage after moving running Faststart to background, stage=%q texts=%q", a.currentUpgradeStage(), tt.Texts())
		}
		if err := tt.Click("Open AMDL"); err != nil {
			t.Fatalf("click Open AMDL: %v", err)
		}
		tt.Frame()
		if a.Screen != ScreenHome || act.applied.LastSeenVersion != "2.5" {
			t.Fatalf("expected ScreenHome and LastSeenVersion=2.5, screen=%v settings=%+v", a.Screen, act.applied)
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

		// Blocking legacy cleanup must be Stage 1 of 3 and hide Skip guide until resolved.
		if !tt.HasText("Stage 1 of 3 · Retire Legacy Wrapper") || tt.HasText("Skip guide") {
			t.Fatalf("expected blocking legacy stage 1 of 3 without Skip guide, texts=%q", tt.Texts())
		}
		if err := tt.Click("Skip this step"); err != nil {
			t.Fatalf("skip legacy to faststart: %v", err)
		}
		tt.Frame()
		if a.currentUpgradeStage() != upgradeStageFaststart || !tt.HasText("Stage 2 of 3 · Faststart M4A") || !tt.HasText("Skip guide") {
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
