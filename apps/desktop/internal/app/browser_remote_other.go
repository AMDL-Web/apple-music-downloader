//go:build !js

package app

func browserRemoteURL() string              { return "" }
func loadBrowserTheme() string              { return "" }
func saveBrowserTheme(string)               {}
func loadBrowserNotify() (bool, bool)       { return false, false }
func saveBrowserNotify(bool)                {}
func loadBrowserWASMWelcomeVersion() string { return "" }
func saveBrowserWASMWelcomeVersion(string)  {}
func switchToClassicConsole()               {}
