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

// TestExplanatoryTextSingleLine enforces the UI constraint that every
// explanatory text (wizard subtitles, diagram captions, impact fact bodies,
// option descriptions, settings help lines, and inline warnings) must stay on
// a single line at standard desktop width (1280 DIP) across all 4 locales
// (en, zh-Hans, zh-Hant, ja).
func TestExplanatoryTextSingleLine(t *testing.T) {
	// Not t.Parallel(): setTestLocale mutates process-wide MYGO_LOCALE.
	ui.TakeTurn(t)

	const stdW float32 = 1280

	type fontSpec struct {
		size float32
		lh   float32
	}

	measureSingleLine := func(locale string, fs fontSpec) float32 {
		sample := "Ag"
		if locales.IsCJK(locale) {
			sample = "中文"
		}
		var h float32
		mtt := stillTester(func() {
			el := ui.Text(sample).Style(style.FontSize(fs.size), style.LineHeight(fs.lh))
			ui.Effect(func() {
				if sz := el.Size().Get(); sz.Height > 0 {
					h = sz.Height
				}
			})
		}, 400, 80)
		mtt.SetLocale(locale)
		mtt.Frame()
		mtt.Close()
		if h <= 0 {
			h = fs.size * fs.lh
		}
		return h
	}

	for _, loc := range []string{"en", "zh-Hans", "zh-Hant", "ja"} {
		t.Run(loc, func(t *testing.T) {
			setTestLocale(t, loc)

			// Measure single-line baselines once per font spec for this locale.
			refH := map[fontSpec]float32{}
			getRef := func(size, lh float32) float32 {
				spec := fontSpec{size: size, lh: lh}
				if h, ok := refH[spec]; ok {
					return h
				}
				h := measureSingleLine(loc, spec)
				refH[spec] = h
				return h
			}

			assertOneLine := func(tt *ui.Tester, where, text string, size, lh float32) {
				t.Helper()
				if text == "" {
					return
				}
				r, ok := tt.Find(text)
				if !ok {
					t.Errorf("[%s] %s: text not found: %q", loc, where, text)
					return
				}
				single := getRef(size, lh)
				if r.H > single*1.45 {
					t.Errorf("[%s] %s: wrapped past 1 line (h=%.1f > 1.45*%.1f, w=%.1f): %q", loc, where, r.H, single, r.W, text)
				}
			}

			// --- 1. Upgrade Wizards (ALAC -> FLAC, Faststart M4A, Legacy Wrapper) ---
			s := mode.DefaultSettings()
			s.Mode = mode.Standalone
			a, _ := newTestApp(s)
			a.Store.Upgrades.Loaded = true
			a.Store.Upgrades.Tools = []client.UpgradeTool{
				{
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
				},
				{
					ID:         client.UpgradeToolALACToFLAC,
					MinVersion: "2.5.0",
					State:      client.UpgradeStateIdle,
					Options: client.UpgradeOptions{
						Scope:                 client.UpgradeScopeDB,
						PreserveModTime:       client.UpgradeBoolPtr(true),
						CompressionLevel:      client.UpgradeIntPtr(5),
						RefetchOversizedCover: client.UpgradeBoolPtr(true),
					},
					Probe: &client.UpgradeProbeSummary{
						Scanned:         1420,
						Actionable:      588,
						Compliant:       412,
						Unsupported:     420,
						OversizedCovers: 11,
						EstimatedBytes:  342 * (1 << 30) / 10,
						Scope:           client.UpgradeScopeDB,
					},
				},
			}

			tt := stillTester(a.View, stdW, 800)
			t.Cleanup(func() {
				tt.SetLocale("")
				tt.Close()
			})
			tt.SetLocale(loc)

			// 1a. ALAC -> FLAC wizard: Steps 1, 2, 3, Running, Done.
			a.OpenUpgradeToolGuide(client.UpgradeToolALACToFLAC, false)
			tt.Frame()
			assertOneLine(tt, "flac-step1-sub", locales.UpgradeFLACSubtitle(), 13.5, 1.55)
			assertOneLine(tt, "flac-step1-new-cap", locales.UpgradeFLACCompareNewCaption(), 12, 1.45)

			a.su.upgradeStep = 1
			a.Sync()
			tt.Frame()
			for _, f := range alacToFLACEffectFacts() {
				assertOneLine(tt, "flac-step2-fact:"+f.Title, f.Body, 13, 1.55)
			}

			a.su.upgradeStep = 2
			a.Sync()
			tt.Frame()
			assertOneLine(tt, "flac-step3-sub", locales.UpgradeFLACConfirmSub(), 13.5, 1.55)
			assertOneLine(tt, "flac-step3-scope-db", locales.UpgradeScopeDBDesc(), 12.5, 1.45)
			assertOneLine(tt, "flac-step3-mtime", locales.UpgradePreserveMtimeDesc(), 12.5, 1.45)
			assertOneLine(tt, "flac-step3-refetch", locales.UpgradeFLACRefetchCoverDesc(), 12.5, 1.45)

			a.su.upgradeScopeSig.Set(1)
			tt.Frame()
			assertOneLine(tt, "flac-step3-scope-dir", locales.UpgradeScopeDirDesc(), 12.5, 1.45)
			a.su.upgradeScopeSig.Set(0)

			a.Store.Upgrades.Tools[1].State = client.UpgradeStateRunning
			a.Store.Upgrades.Tools[1].Progress = &client.UpgradeProgress{Phase: "running", Processed: 10, Total: 588, CurrentItem: "01. Track.m4a"}
			a.Sync()
			tt.Frame()
			assertOneLine(tt, "flac-running-sub", locales.UpgradeFLACRunningSubtitle(), 13.5, 1.55)

			a.Store.Upgrades.Tools[1].State = client.UpgradeStateDone
			a.Store.Upgrades.Tools[1].LastRun = &client.UpgradeRunSummary{Migrated: 588, DurationMS: 12000}
			a.Sync()
			tt.Frame()
			assertOneLine(tt, "flac-done-sub", locales.UpgradeFLACDoneSubtitle(), 13.5, 1.55)

			// 1b. Faststart M4A wizard: Steps 1, 2, 3, Scanning, Running, Done.
			a.OpenUpgradeGuide(true)
			tt.Frame()
			assertOneLine(tt, "faststart-step1-sub", locales.UpgradeGuideSubtitle(), 13.5, 1.55)
			assertOneLine(tt, "faststart-step1-old-cap", locales.UpgradeFaststartCompareOldCaption(), 12, 1.45)
			assertOneLine(tt, "faststart-step1-new-cap", locales.UpgradeFaststartCompareNewCaption(), 12, 1.45)

			a.Store.Upgrades.Tools[0].State = client.UpgradeStateScanning
			a.Sync()
			tt.Frame()
			assertOneLine(tt, "faststart-scanning-sub", locales.UpgradeGuideScanningSubtitle(), 13.5, 1.55)
			a.Store.Upgrades.Tools[0].State = client.UpgradeStateIdle

			a.su.upgradeStep = 1
			a.Sync()
			tt.Frame()
			assertOneLine(tt, "faststart-step2-sub", locales.UpgradeStepEffectsSub(), 13.5, 1.55)
			for _, f := range faststartEffectFacts() {
				assertOneLine(tt, "faststart-step2-fact:"+f.Title, f.Body, 13, 1.55)
			}

			a.su.upgradeStep = 2
			a.Sync()
			tt.Frame()
			assertOneLine(tt, "faststart-step3-sub", locales.UpgradeStepConfirmSub(), 13.5, 1.55)
			assertOneLine(tt, "faststart-step3-mtime", locales.UpgradePreserveMtimeDesc(), 12.5, 1.45)

			a.Store.Upgrades.Tools[0].State = client.UpgradeStateRunning
			a.Store.Upgrades.Tools[0].Progress = &client.UpgradeProgress{Phase: "running", Processed: 10, Total: 312, CurrentItem: "01. Track.m4a"}
			a.Sync()
			tt.Frame()
			assertOneLine(tt, "faststart-running-sub", locales.UpgradeGuideRunningSubtitle(), 13.5, 1.55)

			a.Store.Upgrades.Tools[0].State = client.UpgradeStateDone
			a.Store.Upgrades.Tools[0].LastRun = &client.UpgradeRunSummary{Migrated: 312, DurationMS: 12000}
			a.Sync()
			tt.Frame()
			assertOneLine(tt, "faststart-done-sub", locales.UpgradeGuideDoneSubtitle(), 13.5, 1.55)

			// 1c. Legacy Wrapper upgrade wizard: Steps 1, 2.
			legacy := &mode.LegacyWrapper{
				WrapperAddress: "http://127.0.0.1:20020",
				HasWrapperDir:  true,
				Accounts:       []mode.LegacyAccount{{ID: "1", Name: "demo@example.com"}},
			}
			a.OpenUpgrade(legacy)
			tt.Frame()
			assertOneLine(tt, "legacy-step1-sub", locales.SetupUpgradeStepOverviewSub(), 13.5, 1.55)
			for _, f := range legacyOverviewFacts() {
				assertOneLine(tt, "legacy-step1-fact:"+f.Title, f.Body, 13, 1.55)
			}

			a.su.upgradeStep = 1
			a.Sync()
			tt.Frame()
			assertOneLine(tt, "legacy-step2-sub", locales.SetupUpgradeStepConfirmSub(), 13.5, 1.55)
			assertOneLine(tt, "legacy-step2-dir", locales.SetupUpgradeWrapperDirSub(), 13, 1.55)

			// --- 2. Settings screens (Quality + FLAC/PNG warning + Migrations + all configField helps) ---
			sa, _ := newTestApp(remoteSettings())
			sa.Store.Server.Read = time.Now()
			sa.Store.Server.Wrapper = &client.WrapperStatus{}
			sa.Store.Upgrades.Loaded = true
			sa.Store.Upgrades.Tools = a.Store.Upgrades.Tools
			sa.Store.Config.Values = map[string]any{
				"catalog": map[string]any{
					"language": "",
				},
				"download": map[string]any{
					"quality_priority":       []any{"alac", "aac"},
					"lossless_format":        "flac",
					"flac_compression_level": 5.0,
					"check_integrity":        true,
					"alac_escape_repair":     "end_only",
					"cover_format":           "png",
					"embed_cover":            true,
					"motion_cover_files":     []any{"square"},
					"embed_lyrics":           true,
					"downloads_dir":          "/music",
					"temp_dir":               "/music/.tmp",
					"library_path_format":    "library/{AlbumName}/{SongNumber}",
					"playlist_path_format":   "playlists/{PlaylistName}",
					"station_path_format":    "stations/{StationName}",
				},
				"library_sync": map[string]any{
					"enabled": true,
				},
			}
			sa.GoSettings("quality")
			stt := stillTester(sa.View, stdW, 5600)
			t.Cleanup(func() {
				stt.SetLocale("")
				stt.Close()
			})
			stt.SetLocale(loc)
			stt.Frame()

			assertOneLine(stt, "settings-migrations-sub", locales.SettingsMigrationsSub(), 12.5, 1.45)
			assertOneLine(stt, "settings-flac-png-warning", locales.FieldFLACPNGWarning(), 12, 1.45)
			for i := range configFields {
				f := &configFields[i]
				if sa.fieldHidden(f) {
					continue
				}
				if help := f.Help(); help != "" {
					assertOneLine(stt, "settings-field-help:"+f.key, help, 11.5, 1.45)
				}
				if f.helpValFn != nil {
					if f.key == "download.alac_escape_repair" {
						dl := sa.Store.Config.Values["download"].(map[string]any)
						for _, modeVal := range []string{"none", "end_only", "conceal"} {
							dl["alac_escape_repair"] = modeVal
							sa.Sync()
							stt.Frame()
							if help := f.helpValFn(modeVal); help != "" {
								assertOneLine(stt, "settings-field-valhelp:"+f.key+"="+modeVal, help, 11.5, 1.45)
							}
						}
					} else if help := f.helpValFn(sa.configVal(f.key)); help != "" {
						assertOneLine(stt, "settings-field-valhelp:"+f.key, help, 11.5, 1.45)
					}
				}
			}
		})
	}
}
