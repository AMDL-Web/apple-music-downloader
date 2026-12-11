//go:build !js

package app

func (a *App) wireCapture() {
	a.view.Capture = func() ([]byte, error) { return a.win.CapturePage() }
}

func initialTuneOpen() bool { return false }
