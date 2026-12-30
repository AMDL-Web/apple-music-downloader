package app

import (
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/convert"
)

func findMenuItemByLabel(items []*mygo.MenuItem, label string) *mygo.MenuItem {
	for _, it := range items {
		if it == nil {
			continue
		}
		if it.Label == label {
			return it
		}
		if found := findMenuItemByLabel(it.Submenu, label); found != nil {
			return found
		}
	}
	return nil
}

func findMenuItemByRole(items []*mygo.MenuItem, role mygo.MenuRole) *mygo.MenuItem {
	for _, it := range items {
		if it == nil {
			continue
		}
		if it.Role == role {
			return it
		}
		if found := findMenuItemByRole(it.Submenu, role); found != nil {
			return found
		}
	}
	return nil
}

func TestBuildMenuItemsReflectsSetupContainment(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	assertStandardRolesEnabled := func(t *testing.T, items []*mygo.MenuItem) {
		t.Helper()
		for _, role := range []mygo.MenuRole{mygo.RoleAbout, mygo.RoleHide, mygo.RoleQuit} {
			it := findMenuItemByRole(items, role)
			if it == nil {
				t.Fatalf("missing menu item with role %v", role)
			}
			if it.Disabled {
				t.Fatalf("role %v should stay enabled during setup", role)
			}
		}
	}

	drain := func(a *App) {
		for {
			select {
			case task := <-a.headless.queue:
				if task.fn != nil {
					task.fn()
				}
			default:
				return
			}
		}
	}

	t.Run("first-run setup disables navigation and sidebar items", func(t *testing.T) {
		a := newInitialScreenTestApp(t, mode.DefaultSettings(), "2.7.0")
		a.headless = newHeadlessLoop(1280, 800, 1)
		a.view.OpenSetup(mode.Standalone)

		items := a.buildMenuItems(a.view.SidebarShown(), a.cliBusy, a.view.SetupBlocksNavigation(), a.view.Screen == appui.ScreenSetup)
		assertStandardRolesEnabled(t, items)

		settingsItem := findMenuItemByLabel(items, locales.MenuSettings())
		updatesItem := findMenuItemByLabel(items, locales.MenuCheckForUpdates())
		sidebarItem := findMenuItemByLabel(items, locales.SidebarMenuShow())
		if sidebarItem == nil {
			sidebarItem = findMenuItemByLabel(items, locales.SidebarMenuHide())
		}
		if settingsItem == nil || !settingsItem.Disabled {
			t.Fatalf("Settings menu item should be disabled during first-run setup: %+v", settingsItem)
		}
		if updatesItem == nil || !updatesItem.Disabled {
			t.Fatalf("Check for Updates menu item should be disabled during first-run setup: %+v", updatesItem)
		}
		if sidebarItem == nil || !sidebarItem.Disabled {
			t.Fatalf("Sidebar menu item should be disabled during first-run setup: %+v", sidebarItem)
		}

		// Even if invoked directly, callbacks cannot leave ScreenSetup.
		settingsItem.Click(settingsItem, nil)
		updatesItem.Click(updatesItem, nil)
		sidebarItem.Click(sidebarItem, nil)
		drain(a)
		if a.view.Screen != appui.ScreenSetup {
			t.Fatalf("menu callbacks escaped first-run setup to %v", a.view.Screen)
		}
	})

	t.Run("re-opened unlocked setup disables sidebar item while keeping standard roles enabled", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		a := newInitialScreenTestApp(t, s, "2.7.0")
		a.headless = newHeadlessLoop(1280, 800, 1)
		a.view.Screen = appui.ScreenSettings
		a.view.OpenSetup(mode.Standalone)

		items := a.buildMenuItems(a.view.SidebarShown(), a.cliBusy, a.view.SetupBlocksNavigation(), a.view.Screen == appui.ScreenSetup)
		assertStandardRolesEnabled(t, items)

		if it := findMenuItemByLabel(items, locales.MenuSettings()); it == nil || it.Disabled {
			t.Fatalf("Settings should stay enabled on unlocked re-opened setup")
		}
		if it := findMenuItemByLabel(items, locales.MenuCheckForUpdates()); it == nil || it.Disabled {
			t.Fatalf("Check for Updates should stay enabled on unlocked re-opened setup")
		}
		sidebarItem := findMenuItemByLabel(items, locales.SidebarMenuShow())
		if sidebarItem == nil {
			sidebarItem = findMenuItemByLabel(items, locales.SidebarMenuHide())
		}
		if sidebarItem == nil || !sidebarItem.Disabled {
			t.Fatalf("Sidebar should be disabled whenever ScreenSetup is active")
		}
	})

	t.Run("locked upgrade wizard disables navigation and sidebar items", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		a := newInitialScreenTestApp(t, s, "2.7.0")
		a.store.Upgrades.Loaded = true
		a.store.Upgrades.Tools = []client.UpgradeTool{{
			ID:    client.UpgradeToolFaststartM4A,
			State: client.UpgradeStateRunning,
		}}
		a.view.OpenUpgradeToolGuide(client.UpgradeToolFaststartM4A, false)

		items := a.buildMenuItems(a.view.SidebarShown(), a.cliBusy, a.view.SetupBlocksNavigation(), a.view.Screen == appui.ScreenSetup)
		assertStandardRolesEnabled(t, items)

		if it := findMenuItemByLabel(items, locales.MenuSettings()); it == nil || !it.Disabled {
			t.Fatalf("Settings should be disabled during locked upgrade wizard")
		}
		if it := findMenuItemByLabel(items, locales.MenuCheckForUpdates()); it == nil || !it.Disabled {
			t.Fatalf("Check for Updates should be disabled during locked upgrade wizard")
		}
		sidebarItem := findMenuItemByLabel(items, locales.SidebarMenuShow())
		if sidebarItem == nil {
			sidebarItem = findMenuItemByLabel(items, locales.SidebarMenuHide())
		}
		if sidebarItem == nil || !sidebarItem.Disabled {
			t.Fatalf("Sidebar should be disabled during locked upgrade wizard")
		}
	})

	t.Run("normal screen enables navigation and sidebar items", func(t *testing.T) {
		s := mode.DefaultSettings()
		s.Mode = mode.Standalone
		a := newInitialScreenTestApp(t, s, "2.7.0")
		a.view.Screen = appui.ScreenHome

		items := a.buildMenuItems(a.view.SidebarShown(), a.cliBusy, a.view.SetupBlocksNavigation(), a.view.Screen == appui.ScreenSetup)
		assertStandardRolesEnabled(t, items)

		if it := findMenuItemByLabel(items, locales.MenuSettings()); it == nil || it.Disabled {
			t.Fatalf("Settings should be enabled on ScreenHome")
		}
		if it := findMenuItemByLabel(items, locales.MenuCheckForUpdates()); it == nil || it.Disabled {
			t.Fatalf("Check for Updates should be enabled on ScreenHome")
		}
		sidebarItem := findMenuItemByLabel(items, locales.SidebarMenuShow())
		if sidebarItem == nil {
			sidebarItem = findMenuItemByLabel(items, locales.SidebarMenuHide())
		}
		if sidebarItem == nil || sidebarItem.Disabled {
			t.Fatalf("Sidebar should be enabled on ScreenHome")
		}
	})
}

func TestMenuOpensConvert(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := newInitialScreenTestApp(t, mode.DefaultSettings(), "2.7.0")
	a.headless = newHeadlessLoop(1280, 800, 1)

	a.view.Convert = nil
	if findMenuItemByLabel(a.buildMenuItems(true, false, false, false), locales.MenuConvert()) != nil {
		t.Fatal("Convert is offered without an encoder")
	}
	a.view.Convert = &appui.ConvertHost{Formats: []convert.Format{convert.AAC}}
	if it := findMenuItemByLabel(a.buildMenuItems(true, false, true, true), locales.MenuConvert()); it == nil || !it.Disabled {
		t.Fatalf("during setup the item is %+v, want it disabled", it)
	}
	it := findMenuItemByLabel(a.buildMenuItems(true, false, false, false), locales.MenuConvert())
	if it == nil || it.Disabled || it.Click == nil {
		t.Fatalf("item = %+v", it)
	}
}
