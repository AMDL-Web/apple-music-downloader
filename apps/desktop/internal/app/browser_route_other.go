//go:build !js

package app

func (a *App) initBrowserRouter() {}

func (a *App) startBrowserRouter() func() { return nil }
