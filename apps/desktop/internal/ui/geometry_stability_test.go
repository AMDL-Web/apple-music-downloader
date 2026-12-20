package ui

import (
	"math"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestButtonRoomsSymmetricAcrossLocales(t *testing.T) {
	// Not t.Parallel(): setTestLocale mutates process-wide MYGO_LOCALE.
	ui.TakeTurn(t)

	for _, lang := range locales.Supported {
		t.Run(lang, func(t *testing.T) {
			setTestLocale(t, lang)
			// Sync MyGo's process-wide locale before reading locales.* so an
			// earlier subtest's SetLocale override cannot leak into this case.
			syncTT := stillTester(func() {}, 10, 10)
			syncTT.SetLocale(lang)
			syncTT.Close()
			t.Cleanup(func() {
				rst := stillTester(func() {}, 10, 10)
				rst.SetLocale("")
				rst.Close()
			})

			pairs := []struct {
				name   string
				labels []string
			}{
				{"sync", []string{locales.LibrarySyncNow(), locales.LibrarySyncing()}},
				{"disk-speed", []string{locales.StorageActionTestSpeed(), locales.StorageActionRetestSpeed(), locales.StorageActionTesting()}},
				{"reload", []string{locales.ActionReload(), locales.ActionReloading()}},
				{"verify", []string{locales.ActionVerify(), locales.ActionVerifying()}},
				{"start-over", []string{locales.ActionStartOver(), locales.ActionCancel()}},
				{"unbind", []string{locales.AccountDeviceUnbind(), locales.AccountDeviceUnbinding()}},
				{"download-again", []string{locales.ActionDownload(), locales.ActionDownloadAgain()}},
				{"check-updates", []string{locales.UpdatesCheckNow(), locales.UpdatesCheckingShort()}},
				{"wrapper-actions", wrapperActionLabels()},
				{"flac-migrate-guide", []string{locales.FieldFLACMigrateOpenGuide(), locales.SettingsMigrationsViewProgress()}},
				{"copy-path", []string{locales.ActionCopyPath(), locales.ActionCopied()}},
				{"export-logs", []string{locales.ActionExportLogs(), locales.ActionExporting()}},
				{"cdn-opt-trigger", []string{locales.CdnOptTrigger(), locales.ActionCancel(), locales.CdnOptClose()}},
				{"cdn-opt-apply", []string{locales.CdnOptApply(), locales.CdnOptApplied()}},
				{"cli-install", []string{locales.SettingsCLIInstall(), locales.SettingsCLIInstalling(), locales.SettingsCLIUninstall(), locales.SettingsCLIUninstalling(), locales.SettingsCLIReplace()}},
				{"cli-copy-path", []string{locales.SettingsCLICopyPath(), locales.ActionCopied()}},
				{"font-pack-download", []string{locales.ActionDownload(), locales.SettingsFontDownloading(), locales.ActionRetry()}},
				{"export-config", []string{locales.ActionExportConfig(), locales.ActionExportingConfig()}},
				{"import-config", []string{locales.ActionImportConfig(), locales.ActionImportingConfig()}},
			}

			for _, p := range pairs {
				idx := ui.NewSignal(0)
				widths := make([]float32, len(p.labels))
				tt := stillTester(func() {
					ui.Row().Children(func() {
						ui.DynamicOn(idx.Get, func(i int) {
							el := buttonRooms(buttonPlain, p.labels[i], nil, false, p.labels...)
							ui.Effect(func() {
								if w := el.Size().Get().Width; w > 0 {
									widths[i] = w
								}
							})
						})
					})
				}, 500, 100)
				tt.SetLocale(lang)
				for i := range p.labels {
					idx.Set(i)
					tt.Frame()
				}
				tt.Close()

				base := widths[0]
				if base <= 0 {
					t.Fatalf("%s/%s: width not measured (%v)", lang, p.name, widths)
				}
				for i := 1; i < len(widths); i++ {
					if math.Abs(float64(widths[i]-base)) > 0.5 {
						t.Errorf("%s/%s: button width shifted across states %q (%v)", lang, p.name, p.labels, widths)
					}
				}
			}
		})
	}
}

func TestSetupLocalCTAHeightStable(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(mode.Settings{})
	kindSig := ui.NewSignal(setupAccountUnchecked)
	heights := map[setupAccountKind]float32{}
	tt := stillTester(func() {
		ui.Column().Style(style.Width(420)).Children(func() {
			ui.DynamicOn(kindSig.Get, func(k setupAccountKind) {
				box := ui.Column().Style(style.Width(style.Fill)).Children(func() {
					a.setupLocalCTA(k)
				})
				ui.Effect(func() {
					if h := box.Size().Get().Height; h > 0 {
						heights[k] = h
					}
				})
			})
		})
	}, 500, 120)

	for _, k := range []setupAccountKind{setupAccountUnchecked, setupAccountReady, setupAccountStarting} {
		kindSig.Set(k)
		tt.Frame()
	}
	tt.Close()

	base := heights[setupAccountUnchecked]
	if math.Abs(float64(base-42)) > 0.5 {
		t.Fatalf("setupLocalCTA unchecked height = %.1f, want 42", base)
	}
	for _, k := range []setupAccountKind{setupAccountReady, setupAccountStarting} {
		if math.Abs(float64(heights[k]-base)) > 0.5 {
			t.Errorf("setupLocalCTA kind %d height = %.1f, want %.1f", k, heights[k], base)
		}
	}
}

func TestSettingsStateTransitionHeightStability(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	t.Run("folderState reserves fixed height before system arrives", func(t *testing.T) {
		a, _ := newTestApp(mode.Settings{})
		a.ensureSignals()
		var lastH float32
		tt := stillTester(func() {
			box := ui.Column().Style(style.Width(520)).Children(func() {
				a.folderState("download.downloads_dir")
			})
			ui.Effect(func() {
				if h := box.Size().Get().Height; h > 0 {
					lastH = h
				}
			})
		}, 600, 100)
		tt.Frame()
		hBefore := lastH

		a.Store.Server.System = &client.SystemInfo{
			Storage: []client.Storage{
				{Name: "downloads_dir", Path: "/music", FreeBytes: 100 << 30, TotalBytes: 500 << 30},
			},
		}
		a.sig.revServer.Set(a.sig.revServer.Peek() + 1)
		tt.Frame()
		hAfter := lastH
		hasFree := len(tt.Texts()) > 0
		tt.Close()

		if !hasFree {
			t.Fatalf("folderState did not render storage info after /system update")
		}
		if hBefore <= 0 || hAfter <= 0 {
			t.Fatalf("folderState height not measured: before=%.1f after=%.1f", hBefore, hAfter)
		}
		if math.Abs(float64(hAfter-hBefore)) > 0.5 {
			t.Errorf("folderState height shifted on /system load: before=%.1f after=%.1f", hBefore, hAfter)
		}
	})

	t.Run("hooks-on-row height stays locked when Add hook mounts", func(t *testing.T) {
		a, _ := newTestApp(mode.Settings{})
		a.ensureSignals()
		a.Store.Server.HookPresets = []client.HookPreset{{ID: "notify", Name: "Notify"}}
		a.Store.Server.Hooks = &client.Hooks{Enabled: true}

		tt := stillTester(func() {
			ui.Column().Style(style.Width(680)).Children(func() {
				a.hookList()
			})
		}, 760, 480)
		tt.Frame()
		before, ok := tt.Find(locales.HookRunHooks())
		if !ok {
			t.Fatalf("%q not found before entries in %q", locales.HookRunHooks(), tt.Texts())
		}
		if tt.HasText(locales.HookAddHook()) {
			t.Fatalf("expected Add hook button absent with 0 entries")
		}

		a.Store.Server.Hooks = &client.Hooks{
			Enabled: true,
			Entries: []client.HookEntry{{Name: "notify", Enabled: true}},
		}
		a.sig.revHooks.Set(a.sig.revHooks.Peek() + 1)
		tt.Frame()
		after, ok := tt.Find(locales.HookRunHooks())
		if !ok {
			t.Fatalf("%q not found after entries", locales.HookRunHooks())
		}
		hasAdd := tt.HasText(locales.HookAddHook())
		tt.Close()

		if !hasAdd {
			t.Fatalf("expected Add hook button to mount when entries=1")
		}
		if math.Abs(float64(after.Y-before.Y)) > 0.5 {
			t.Errorf("hooks-on-row shifted vertically when entries changed 0->1: beforeY=%.1f afterY=%.1f", before.Y, after.Y)
		}
	})

	t.Run("network probe badge keeps field row height locked", func(t *testing.T) {
		a, _ := newTestApp(mode.Settings{})
		a.ensureSignals()
		a.Store.Config.Values = map[string]any{
			"catalog": map[string]any{"proxy": "socks5://127.0.0.1:40000"},
		}
		var field *configField
		for i := range configFields {
			if configFields[i].key == "catalog.proxy" {
				field = &configFields[i]
				break
			}
		}
		if field == nil {
			t.Fatalf("catalog.proxy field not found")
		}
		var lastH float32
		tt := stillTester(func() {
			box := ui.Column().Style(style.Width(680)).Children(func() {
				a.fieldRow(field)
			})
			ui.Effect(func() {
				if h := box.Size().Get().Height; h > 0 {
					lastH = h
				}
			})
		}, 760, 240)
		tt.Frame()
		hBefore := lastH

		a.Store.Config.Probes = map[string]store.NetworkProbe{
			"catalog.proxy": {
				Done:      true,
				Succeeded: true,
				LatencyMS: 42,
				Detail:    "Apple catalog reachable",
				Value:     "socks5://127.0.0.1:40000",
			},
		}
		a.sig.revConfig.Set(a.sig.revConfig.Peek() + 1)
		tt.Frame()
		hAfter := lastH
		hasProbe := tt.HasText("42 ms")
		tt.Close()

		if !hasProbe {
			t.Fatalf("network probe badge did not render in %q", tt.Texts())
		}
		if hBefore <= 0 || hAfter <= 0 {
			t.Fatalf("catalog.proxy row height not measured: before=%.1f after=%.1f", hBefore, hAfter)
		}
		if math.Abs(float64(hAfter-hBefore)) > 0.5 {
			t.Errorf("catalog.proxy row height shifted after probe: before=%.1f after=%.1f", hBefore, hAfter)
		}
	})

	t.Run("appleAdd keeps 30px height when transitioning from Add to pill", func(t *testing.T) {
		a, _ := newTestApp(mode.Settings{})
		a.ensureSignals()
		it := domain.AppleLibraryItem{ID: "s1", Name: "Song", URL: "https://music.apple.com/us/song/1"}
		a.Store.Library.Added = map[string]domain.SubmitStatus{}
		var lastH float32
		tt := stillTester(func() {
			box := ui.Row().Children(func() {
				ui.Dynamic(func() {
					_ = a.sig.revLibrary.Get()
					a.appleAdd(it)
				})
			})
			ui.Effect(func() {
				if h := box.Size().Get().Height; h > 0 {
					lastH = h
				}
			})
		}, 400, 100)
		tt.Frame()
		hBefore := lastH

		a.Store.Library.Added[it.URL] = domain.SubmitAccepted
		a.sig.revLibrary.Set(a.sig.revLibrary.Peek() + 1)
		tt.Frame()
		hAfter := lastH
		hasPill := tt.HasText(locales.TileInQueue())
		tt.Close()

		if !hasPill {
			t.Fatalf("appleAdd did not transition to In queue pill")
		}
		if hBefore <= 0 || hAfter <= 0 {
			t.Fatalf("appleAdd height not measured: before=%.1f after=%.1f", hBefore, hAfter)
		}
		if math.Abs(float64(hAfter-hBefore)) > 0.5 {
			t.Errorf("appleAdd height shifted on button->pill transition: before=%.1f after=%.1f", hBefore, hAfter)
		}
	})

	t.Run("portableConfigRow keeps constant height across idle, busy, success, and error states", func(t *testing.T) {
		a, _ := newTestApp(mode.Settings{})
		a.ensureSignals()
		var lastH float32
		tt := stillTester(func() {
			box := ui.Column().Style(style.Width(680)).Children(func() {
				a.portableConfigRow()
			})
			ui.Effect(func() {
				if h := box.Size().Get().Height; h > 0 {
					lastH = h
				}
			})
		}, 720, 160)
		tt.Frame()
		hIdle := lastH

		a.set.cfgFeedback = locales.SettingsConfigExported("amdl-config.json")
		a.set.cfgFeedbackTone = cfgToneOK
		a.sig.revSettingsForm.Set(a.sig.revSettingsForm.Peek() + 1)
		tt.Frame()
		hExported := lastH

		a.set.cfgFeedback = locales.SettingsConfigImportedSkipped(6, 2)
		a.set.cfgFeedbackTone = cfgToneWarn
		a.sig.revSettingsForm.Set(a.sig.revSettingsForm.Peek() + 1)
		tt.Frame()
		hImported := lastH

		a.set.cfgFeedback = "non-portable or unknown config keys: wrapper.token, download.downloads_dir"
		a.set.cfgFeedbackTone = cfgToneBad
		a.sig.revSettingsForm.Set(a.sig.revSettingsForm.Peek() + 1)
		tt.Frame()
		hErr := lastH
		tt.Close()

		if hIdle <= 0 {
			t.Fatalf("portableConfigRow height not measured: %.1f", hIdle)
		}
		for name, h := range map[string]float32{
			"exported": hExported,
			"imported": hImported,
			"error":    hErr,
		} {
			if math.Abs(float64(h-hIdle)) > 0.5 {
				t.Errorf("portableConfigRow %s height = %.1f, want %.1f (idle)", name, h, hIdle)
			}
		}
	})
}
