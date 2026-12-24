//go:build !js

package app

func (a *App) watchBrowserDeepLinks() func() { return nil }
