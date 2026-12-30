package app

import (
	"runtime"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/cliinstall"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
)

// syncMenu installs the macOS menu bar whenever the sidebar's state, setup
// containment, UI language, or CLI install state changes: the application menu
// (About, Check for Updates, Settings, Command-Line Tool, Convert Library, Services, Hide/Quit),
// Edit, View (Hide/Show Sidebar under Control-Command-S above Enter Full
// Screen), and Window. Elsewhere the window draws no menu bar and the view's
// own shortcuts handle Settings and toggling the sidebar.
func (a *App) syncMenu() {
	if runtime.GOOS != "darwin" {
		return
	}
	shown := a.view.SidebarShown()
	loc := locales.Current()
	cliState := a.cliStatus.State
	cliBusy := a.cliBusy
	setupBlocked := a.view.SetupBlocksNavigation()
	inSetup := a.view.Screen == appui.ScreenSetup
	if a.menuSet &&
		shown == a.menuSidebar &&
		loc == a.menuLocale &&
		cliState == a.menuCLIState &&
		cliBusy == a.menuCLIBusy &&
		setupBlocked == a.menuSetupBlocked &&
		inSetup == a.menuInSetup {
		return
	}
	a.menuSet = true
	a.menuSidebar = shown
	a.menuLocale = loc
	a.menuCLIState = cliState
	a.menuCLIBusy = cliBusy
	a.menuSetupBlocked = setupBlocked
	a.menuInSetup = inSetup

	mygo.App.SetMenu(mygo.NewMenu(a.buildMenuItems(shown, cliBusy, setupBlocked, inSetup)))
}

func (a *App) buildMenuItems(shown, cliBusy, setupBlocked, inSetup bool) []*mygo.MenuItem {
	sidebarLabel := locales.SidebarMenuShow()
	if shown {
		sidebarLabel = locales.SidebarMenuHide()
	}
	cliLabel := locales.MenuInstallCLI()
	if a.cliStatus.Installed() {
		cliLabel = locales.MenuUninstallCLI()
	}

	openSettings := func(*mygo.MenuItem, *mygo.Window) {
		a.post(func() {
			if a.view.SetupBlocksNavigation() {
				return
			}
			a.ShowWindow()
			a.view.Go(appui.ScreenSettings)
		})
	}
	checkUpdates := func(*mygo.MenuItem, *mygo.Window) {
		a.post(func() {
			if a.view.SetupBlocksNavigation() {
				return
			}
			a.ShowWindow()
			a.view.GoSettings("updates")
			if a.updater != nil && a.updater.CanCheck() {
				a.updater.CheckNow()
			}
		})
	}
	toggleCLI := func(*mygo.MenuItem, *mygo.Window) {
		a.post(func() {
			if a.cliBusy {
				return
			}
			st := a.cliStatus
			switch st.State {
			case cliinstall.StateNotInstalled:
				a.InstallCLI(false, func(next cliinstall.Status, errMsg string) {
					if errMsg != "" || next.State != cliinstall.StateInstalled {
						a.ShowWindow()
						a.view.GoSettings("appearance")
					}
				})
			case cliinstall.StateInstalled, cliinstall.StateNeedsPath, cliinstall.StateShadowed:
				a.UninstallCLI(func(_ cliinstall.Status, errMsg string) {
					if errMsg != "" {
						a.ShowWindow()
						a.view.GoSettings("appearance")
					}
				})
			default:
				// Conflict or App Translocation: open Settings so the user sees
				// the exact path/reason before deciding.
				a.ShowWindow()
				a.view.GoSettings("appearance")
			}
		})
	}
	toggleSidebar := func(*mygo.MenuItem, *mygo.Window) { a.post(a.view.ToggleSidebar) }

	appItems := []*mygo.MenuItem{
		{Role: mygo.RoleAbout},
		{Label: locales.MenuCheckForUpdates(), Disabled: setupBlocked, Click: checkUpdates},
		mygo.Separator(),
		{Label: locales.MenuSettings(), Accelerator: "Cmd+,", Disabled: setupBlocked, Click: openSettings},
	}
	if a.demo == nil && !a.opts.BrowserConsole {
		appItems = append(appItems, &mygo.MenuItem{
			Label:    cliLabel,
			Disabled: cliBusy,
			Click:    toggleCLI,
		})
	}
	if a.view.CanConvert() {
		appItems = append(appItems, &mygo.MenuItem{
			Label:    locales.MenuConvert(),
			Disabled: setupBlocked,
			Click: func(*mygo.MenuItem, *mygo.Window) {
				a.post(func() {
					if a.view.SetupBlocksNavigation() {
						return
					}
					a.ShowWindow()
					a.view.Go(appui.ScreenConvert)
				})
			},
		})
	}
	appItems = append(appItems,
		mygo.Separator(),
		&mygo.MenuItem{Role: mygo.RoleServices},
		mygo.Separator(),
		&mygo.MenuItem{Role: mygo.RoleHide},
		&mygo.MenuItem{Role: mygo.RoleHideOthers},
		&mygo.MenuItem{Role: mygo.RoleUnhide},
		mygo.Separator(),
		&mygo.MenuItem{Role: mygo.RoleQuit},
	)

	return []*mygo.MenuItem{
		{Label: "AMDL", Submenu: appItems},
		{Role: mygo.RoleEditMenu},
		{Label: locales.SidebarMenuView(), Submenu: []*mygo.MenuItem{
			{Label: sidebarLabel, Accelerator: "Ctrl+Cmd+S", Disabled: inSetup, Click: toggleSidebar},
			mygo.Separator(),
			{Role: mygo.RoleToggleFullScreen},
		}},
		{Role: mygo.RoleWindowMenu},
	}
}
