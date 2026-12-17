//go:build !js

package app

func browserRemoteURL() string              { return "" }
func browserDemoRequested() bool            { return false }
func browserWispURL() string                { return "" }
func loadBrowserTheme() string              { return "" }
func saveBrowserTheme(string)               {}
func loadBrowserNotify() (bool, bool)       { return false, false }
func saveBrowserNotify(bool)                {}
func loadBrowserWASMWelcomeVersion() string { return "" }
func saveBrowserWASMWelcomeVersion(string)  {}
func loadBrowserPlayerPrefs() string        { return "" }
func saveBrowserPlayerPrefs(string)         {}
func loadBrowserReleaseDateFull() bool      { return false }
func saveBrowserReleaseDateFull(bool)       {}
func loadBrowserFont() string               { return "" }
func saveBrowserFont(string)                {}
func loadBrowserPlexFonts(func(string))     {}
func resetBrowserPlexFonts()                {}
func switchToClassicConsole()               {}
func (a *App) playerVolume() float64        { return a.player.volume }
func (a *App) setInitialPlayerVolume(float64) {
}
