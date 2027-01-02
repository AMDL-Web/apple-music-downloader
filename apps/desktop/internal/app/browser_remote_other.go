//go:build !js

package app

import appui "amdl/apps/desktop/internal/ui"

func browserDemoSettings(func()) *appui.BrowserDemo { return nil }
func browserFileSettings() *appui.BrowserFiles      { return nil }

func browserRemoteURL() string              { return "" }
func browserDemoRequested() bool            { return false }
func loadBrowserTheme() string              { return "" }
func saveBrowserTheme(string)               {}
func loadBrowserNotify() (bool, bool)       { return false, false }
func saveBrowserNotify(bool)                {}
func loadBrowserWASMWelcomeVersion() string { return "" }
func saveBrowserWASMWelcomeVersion(string)  {}
func loadBrowserSetupDone() bool            { return false }
func saveBrowserSetupDone()                 {}
func loadBrowserPlayerPrefs() string        { return "" }
func saveBrowserPlayerPrefs(string)         {}
func loadBrowserReleaseDateFull() bool      { return false }
func saveBrowserReleaseDateFull(bool)       {}
func loadBrowserRecognizeAutoPlay() bool    { return false }
func saveBrowserRecognizeAutoPlay(bool)     {}
func loadBrowserHideHomeLogo() bool         { return false }
func saveBrowserHideHomeLogo(bool)          {}
func loadBrowserHomeLogoStyle() int         { return 0 }
func saveBrowserHomeLogoStyle(int)          {}
func loadBrowserFont() string               { return "" }
func saveBrowserFont(string)                {}
func loadBrowserPlexFonts(func(string))     {}
func resetBrowserPlexFonts()                {}
func switchToClassicConsole()               {}
func (a *App) watchBrowserConnectivity()    {}
