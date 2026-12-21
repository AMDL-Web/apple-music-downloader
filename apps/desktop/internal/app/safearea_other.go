//go:build !js

package app

func (a *App) watchWebSafeArea() func() { return nil }
