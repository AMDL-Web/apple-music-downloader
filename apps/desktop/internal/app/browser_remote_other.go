//go:build !js

package app

func browserRemoteURL() string { return "" }
func loadBrowserTheme() string { return "" }
func saveBrowserTheme(string)  {}
func switchToClassicConsole()  {}
