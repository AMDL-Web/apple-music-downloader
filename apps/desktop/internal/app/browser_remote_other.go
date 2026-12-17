//go:build !js

package app

func browserRemoteURL() string              { return "" }
func loadBrowserTheme() string              { return "" }
func saveBrowserTheme(string)               {}
func loadBrowserNotify() (bool, bool)       { return false, false }
func saveBrowserNotify(bool)                {}
func loadBrowserWASMWelcomeVersion() string { return "" }
func saveBrowserWASMWelcomeVersion(string)  {}
func loadBrowserPlayerPrefs() string        { return "" }
func saveBrowserPlayerPrefs(string)         {}
func loadBrowserReleaseDateYearOnly() bool  { return false }
func saveBrowserReleaseDateYearOnly(bool)   {}
func switchToClassicConsole()               {}
func (a *App) playerVolume() float64        { return a.player.volume }
func (a *App) setInitialPlayerVolume(float64) {
}
