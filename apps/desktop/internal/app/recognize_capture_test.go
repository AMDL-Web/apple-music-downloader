package app

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/mode"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestRecognizeQuitReleasesCapture(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := mode.DefaultSettings()
	s.Mode = mode.Remote
	a := newInitialScreenTestApp(t, s, "2.5.0")
	a.view.Art = artwork.New(func(fn func()) { fn() })
	a.view.Screen, a.view.Theme, a.store.Conn.Phase = appui.ScreenRecognize, "dark", client.Live
	closes := 0
	a.view.StartAudioCapture = func(_ appui.AudioCaptureSource, _ func([]int16, float32), _ func(string)) (func(), error) {
		return func() { closes++ }, nil
	}
	tt := ui.NewTesterWith(a.view.View, 1280, 800, ui.TesterOptions{ReduceMotion: true})
	defer tt.Close()
	tt.Frame()
	if err := tt.Click(locales.RecognizeListen()); err != nil {
		t.Fatal(err)
	}
	if !a.store.Recognize.Listening {
		t.Fatal("expected active capture")
	}
	a.quit()
	a.quit()
	if closes != 1 || a.store.Recognize.Listening {
		t.Fatalf("quit: closes=%d, listening=%t", closes, a.store.Recognize.Listening)
	}
}
