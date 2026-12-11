package app

import (
	"strings"
	"time"

	"amdl/apps/desktop/internal/mode"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func demoLegacyWrapperFixture() *mode.LegacyWrapper {
	return &mode.LegacyWrapper{
		WrapperAddress:  "http://127.0.0.1:20020",
		HasWrapperToken: true,
		HasWrapperDir:   true,
		Accounts: []mode.LegacyAccount{
			{ID: "legacy-1", Name: "demo@example.com", Region: "jp"},
			{ID: "legacy-2", Name: "us@example.com", Region: "us"},
		},
		PrefillEmail: "demo@example.com",
	}
}

func normalizeDemoScenario(raw string) string {
	switch raw {
	case "welcome", "v2.5", "whats-new":
		return "welcome"
	case "welcome-only", "welcome-clean":
		return "welcome-only"
	case "welcome-legacy":
		return "welcome-legacy"
	case "from-2.3", "legacy":
		return "legacy"
	case "from-2.4", "ready":
		return "ready"
	case "large-library", "scanning":
		return "scanning"
	case "disk-full", "error":
		return "error"
	case "clean-library":
		return "clean-library"
	case "running", "done", "compliant", "home",
		"flac-ready", "flac-scanning", "flac-running", "flac-done", "flac-error", "flac-compliant":
		return raw
	default:
		return raw
	}
}

func demoFLACSubScenario(sc string) (string, bool) {
	if sub, ok := strings.CutPrefix(sc, "flac-"); ok && sub != "" {
		return sub, true
	}
	return "", false
}

func (a *App) applyInitialDemoScenario(sc string) {
	if sub, ok := demoFLACSubScenario(sc); ok {
		a.demo.SetUpgradeScenarioFor(client.UpgradeToolALACToFLAC, sub)
		a.view.DemoActiveScenario = sc
		a.view.OpenUpgradeToolGuide(client.UpgradeToolALACToFLAC, true)
		return
	}
	switch sc {
	case "welcome":
		a.demo.SetUpgradeScenario("ready")
		a.demo.SetUpgradeScenarioFor(client.UpgradeToolALACToFLAC, "ready")
		a.view.DemoActiveScenario = "welcome"
		a.view.OpenReleaseWelcome(true, true)
	case "welcome-only":
		a.demo.SetUpgradeScenario("compliant")
		a.demo.SetUpgradeScenarioFor(client.UpgradeToolALACToFLAC, "ready")
		a.view.DemoActiveScenario = "welcome-only"
		a.view.OpenReleaseWelcome(false, true)
	case "welcome-legacy":
		a.demo.SetUpgradeScenario("ready")
		a.demo.SetUpgradeScenarioFor(client.UpgradeToolALACToFLAC, "ready")
		a.view.DemoActiveScenario = "welcome-legacy"
		a.view.OpenReleaseUpgrade(true, demoLegacyWrapperFixture(), true, true)
	case "home":
		a.view.DemoActiveScenario = "home"
		a.view.Go(appui.ScreenQueue)
	case "clean-library":
		// Simulates a fresh install or already-golden library: zero upgrade
		// interruption on launch, while Settings -> Migrations reports All compliant.
		a.demo.SetUpgradeScenario("compliant")
		a.view.DemoActiveScenario = "compliant"
		a.view.Go(appui.ScreenQueue)
	case "legacy":
		a.demo.SetUpgradeScenario("ready")
		a.view.DemoActiveScenario = "legacy"
		a.view.OpenUpgradePipeline(demoLegacyWrapperFixture(), true, true)
	default:
		a.demo.SetUpgradeScenario(sc)
		a.view.DemoActiveScenario = sc
		a.view.OpenUpgradeGuide(true)
	}
}

// applyDemoScenario drives the interactive WASM / -demo upgrade guide switcher.
func (a *App) applyDemoScenario(name string) {
	if a.demo == nil || a.view == nil {
		return
	}
	switch name {
	case "toggle-theme":
		if a.view.Theme == "light" {
			a.view.Theme = "dark"
		} else {
			a.view.Theme = "light"
		}
		a.syncAppearance()
		a.view.Sync()
		return
	case "toggle-lang":
		if locales.Current() == "zh-Hans" {
			a.SetLocale("en")
		} else {
			a.SetLocale("zh-Hans")
		}
		a.view.ClearTextCache()
		a.view.Sync()
		return
	case "welcome":
		a.demo.SetUpgradeScenario("ready")
		a.demo.SetUpgradeScenarioFor(client.UpgradeToolALACToFLAC, "ready")
		a.view.DemoActiveScenario = "welcome"
		a.view.OpenReleaseWelcome(true, true)
		a.store.LoadUpgrades(nil)
		return
	case "welcome-only":
		a.demo.SetUpgradeScenario("compliant")
		a.demo.SetUpgradeScenarioFor(client.UpgradeToolALACToFLAC, "ready")
		a.view.DemoActiveScenario = "welcome-only"
		a.view.OpenReleaseWelcome(false, true)
		a.store.LoadUpgrades(nil)
		return
	case "welcome-legacy":
		a.demo.SetUpgradeScenario("ready")
		a.demo.SetUpgradeScenarioFor(client.UpgradeToolALACToFLAC, "ready")
		a.view.DemoActiveScenario = "welcome-legacy"
		a.view.OpenReleaseUpgrade(true, demoLegacyWrapperFixture(), true, true)
		a.store.LoadUpgrades(nil)
		return
	case "home":
		a.view.DemoActiveScenario = "home"
		a.view.Go(appui.ScreenQueue)
		return
	case "legacy":
		a.demo.SetUpgradeScenario("ready")
		a.view.DemoActiveScenario = "legacy"
		a.view.OpenUpgradePipeline(demoLegacyWrapperFixture(), true, true)
		return
	default:
		if sub, ok := demoFLACSubScenario(name); ok {
			a.demo.SetUpgradeScenarioFor(client.UpgradeToolALACToFLAC, sub)
			a.view.DemoActiveScenario = name
			a.view.OpenUpgradeToolGuide(client.UpgradeToolALACToFLAC, true)
			a.store.LoadUpgrades(nil)
			return
		}
		a.demo.SetUpgradeScenario(name)
		a.view.DemoActiveScenario = name
		a.view.OpenUpgradeGuide(true)
		a.store.LoadUpgrades(nil)
	}
}

// preloadUpgradeTools waits quietly for the backend connection while the user
// reads the frame-1 release welcome guide, then loads upgrade state and kicks
// off a silent header-only Faststart probe so any actionable library migration
// is already ready when the user advances past the highlights — without ever
// hijacking ScreenHome if the user skipped the guide.
func (a *App) preloadUpgradeTools() {
	stop := a.stopCh()
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case <-stop:
				return
			default:
			}
			ready := false
			done := false
			a.runOnMain(func() {
				if a.quitting || a.store == nil || a.view == nil {
					done = true
					return
				}
				if a.store.Client() != nil {
					ready = true
				}
			})
			if done {
				return
			}
			if ready {
				a.post(func() {
					if a.quitting || a.store == nil || a.store.Client() == nil || a.view == nil {
						return
					}
					a.store.LoadUpgrades(func() {
						if a.quitting || a.store == nil || a.view == nil {
							return
						}
						if a.store.Upgrades.HasActive() {
							return
						}
						t := a.store.Upgrades.Tool(client.UpgradeToolFaststartM4A)
						if t == nil || t.Dismissed || a.settings.UpgradeDismissed(t.ID) {
							return
						}
						if t.Probe == nil && t.State == client.UpgradeStateIdle {
							a.store.ScanUpgrade(t.ID, t.Options)
						}
					})
				})
				return
			}
			timer := time.NewTimer(80 * time.Millisecond)
			select {
			case <-stop:
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}

// schedulePostBackendUpgradeCheck performs a non-blocking, data-driven check
// for optional post-backend migration tools once the backend connects. Fresh
// installs (0 actionable files) or dismissed tools never interrupt the user.
func (a *App) schedulePostBackendUpgradeCheck() {
	go func() {
		// Wait briefly for standalone backend startup / connection.
		time.Sleep(600 * time.Millisecond)
		a.post(func() {
			if a.quitting || a.store == nil || a.store.Client() == nil || a.view == nil {
				return
			}
			a.store.LoadUpgrades(func() {
				if a.quitting || a.view == nil {
					return
				}
				t := a.store.Upgrades.Tool(client.UpgradeToolFaststartM4A)
				if t == nil || t.Dismissed || a.settings.UpgradeDismissed(t.ID) {
					return
				}
				// If already probed and actionable, show standalone guide immediately.
				if t.Probe != nil {
					if t.Probe.Actionable > 0 && a.view.Screen == appui.ScreenHome {
						a.view.OpenUpgradeGuide(true)
					}
					return
				}
				// Never probed yet: kick off a fast header-only scan silently;
				// if actionable > 0 after <= 1.8s (or still scanning a huge library),
				// open the upgrade guide cleanly without blocking startup.
				a.store.ScanUpgrade(t.ID, t.Options)
				go func() {
					deadline := time.Now().Add(1800 * time.Millisecond)
					for time.Now().Before(deadline) {
						time.Sleep(180 * time.Millisecond)
						done := false
						a.post(func() {
							if a.quitting || a.store == nil || a.view == nil {
								done = true
								return
							}
							cur := a.store.Upgrades.Tool(client.UpgradeToolFaststartM4A)
							if cur == nil || cur.Dismissed || a.settings.UpgradeDismissed(cur.ID) {
								done = true
								return
							}
							if cur.State != client.UpgradeStateScanning {
								done = true
								if cur.Probe != nil && cur.Probe.Actionable > 0 && a.view.Screen == appui.ScreenHome {
									a.view.OpenUpgradeGuide(true)
								}
							}
						})
						if done {
							return
						}
					}
					// Still scanning a large library after 1.8s: surface the guide
					// in scanning state so the user sees transparent progress or skips.
					a.post(func() {
						if a.quitting || a.store == nil || a.view == nil {
							return
						}
						cur := a.store.Upgrades.Tool(client.UpgradeToolFaststartM4A)
						if cur != nil && cur.State == client.UpgradeStateScanning && !cur.Dismissed && !a.settings.UpgradeDismissed(cur.ID) && a.view.Screen == appui.ScreenHome {
							a.view.OpenUpgradeGuide(true)
						}
					})
				}()
			})
		})
	}()
}
